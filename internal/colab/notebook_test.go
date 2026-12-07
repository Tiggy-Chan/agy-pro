package colab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExecuteNotebookWritesOutputsAndStopsOnError(t *testing.T) {
	input := `{
  "nbformat": 4,
  "nbformat_minor": 5,
  "metadata": {"kernelspec": {"name": "python3"}},
  "cells": [
    {"cell_type": "markdown", "metadata": {}, "source": ["# Title"]},
    {"cell_type": "code", "metadata": {}, "execution_count": null, "outputs": [], "source": ["print('hi')\n", "1 + 1"]},
    {"cell_type": "code", "metadata": {}, "execution_count": null, "outputs": [], "source": ["raise ValueError('boom')"]},
    {"cell_type": "code", "metadata": {}, "execution_count": null, "outputs": [], "source": ["print('should not run')"]}
  ]
}`
	count, err := ValidateNotebookJSON([]byte(input))
	if err != nil || count != 3 {
		t.Fatalf("ValidateNotebookJSON got count=%d err=%v", count, err)
	}

	c := NewClient()
	var ran []string
	res, err := c.ExecuteNotebook(context.Background(), &SessionRecord{}, []byte(input), NotebookOptions{
		ExecuteFn: func(ctx context.Context, code string) (*ExecResult, error) {
			ran = append(ran, code)
			if strings.Contains(code, "print('hi')") {
				return &ExecResult{
					Stdout: "hi\n",
					Result: "2",
					Images: map[string][]byte{"image/png": []byte("iVBORw0KGgo=")},
				}, nil
			}
			return &ExecResult{
				ExitCode: 1,
				Error:    &ExecError{Name: "ValueError", Value: "boom", Traceback: []string{"tb"}},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("ExecuteNotebook returned transport err: %v", err)
	}
	if res.TotalCodeCells != 3 || res.ExecutedCells != 2 || res.FailedCells != 1 || res.ExitCode != 1 {
		t.Fatalf("unexpected NotebookResult: %+v", res)
	}
	if len(ran) != 2 {
		t.Fatalf("expected execution to halt after cell error (ran=%d)", len(ran))
	}

	var outDoc struct {
		Cells []struct {
			CellType       string           `json:"cell_type"`
			ExecutionCount *int             `json:"execution_count"`
			Outputs        []map[string]any `json:"outputs"`
		} `json:"cells"`
	}
	if err := json.Unmarshal(res.OutputJSON, &outDoc); err != nil {
		t.Fatalf("unmarshal OutputJSON: %v", err)
	}
	if len(outDoc.Cells) != 4 || outDoc.Cells[0].CellType != "markdown" {
		t.Fatalf("markdown cell not preserved: %+v", outDoc.Cells)
	}
	if outDoc.Cells[1].ExecutionCount == nil || *outDoc.Cells[1].ExecutionCount != 1 || len(outDoc.Cells[1].Outputs) != 3 {
		t.Fatalf("expected cell 1 exec=1 with 3 outputs (stream+display+result), got %+v", outDoc.Cells[1])
	}
	if outDoc.Cells[2].Outputs[0]["output_type"] != "error" || outDoc.Cells[2].Outputs[0]["ename"] != "ValueError" {
		t.Fatalf("expected cell 2 error output, got %+v", outDoc.Cells[2].Outputs)
	}
	if outDoc.Cells[3].ExecutionCount != nil {
		t.Fatalf("cell 3 should remain unexecuted")
	}
}

func TestInspectKernelIdleBusyVsIdle(t *testing.T) {
	now := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	state := "busy"
	lastAct := now.Add(-25 * time.Minute).Format(time.RFC3339)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/kernels" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`[{"id":"k1","execution_state":"` + state + `","last_activity":"` + lastAct + `"}]`))
	}))
	defer srv.Close()

	c := NewClient()
	sess := &SessionRecord{URL: srv.URL, Token: "ptok", CreatedAt: now.Add(-30 * time.Minute)}

	// 1. Busy kernel MUST NOT be treated as idle
	repBusy, err := c.InspectKernelIdle(context.Background(), sess, now)
	if err != nil || !repBusy.Busy || repBusy.Idle || repBusy.IdleFor != 0 {
		t.Fatalf("expected busy report, got %+v err=%v", repBusy, err)
	}

	// 2. Idle kernel reports exact IdleFor (25m)
	state = "idle"
	repIdle, err := c.InspectKernelIdle(context.Background(), sess, now)
	if err != nil || repIdle.Busy || !repIdle.Idle || repIdle.IdleFor != 25*time.Minute {
		t.Fatalf("expected 25m idle report, got %+v err=%v", repIdle, err)
	}
}
