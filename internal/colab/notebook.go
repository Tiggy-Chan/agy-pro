package colab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// NotebookOptions configures cell-by-cell execution of a Jupyter .ipynb notebook on Colab.
type NotebookOptions struct {
	AllowErrors bool
	ExecTimeout time.Duration
	Store       *Store
	OnCellStart func(cellIdx, totalCode int)
	OnStdout    func(chunk string)
	OnStderr    func(chunk string)
	KeepAlive   func(ctx context.Context)
	// ExecuteFn optionally overrides cell execution (used in unit tests).
	ExecuteFn func(ctx context.Context, code string) (*ExecResult, error)
}

// NotebookResult summarizes an executed .ipynb run and holds the updated nbformat JSON.
type NotebookResult struct {
	TotalCodeCells int
	ExecutedCells  int
	FailedCells    int
	ExitCode       int
	OutputJSON     []byte
}

// ValidateNotebookJSON performs a quick structural check before allocating a billable GPU VM.
func ValidateNotebookJSON(raw []byte) (codeCellCount int, err error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return 0, fmt.Errorf("invalid .ipynb JSON: %w", err)
	}
	cellsRaw, ok := doc["cells"].([]any)
	if !ok {
		return 0, fmt.Errorf("invalid .ipynb: missing 'cells' array")
	}
	for _, c := range cellsRaw {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if ct, _ := cm["cell_type"].(string); ct == "code" {
			codeCellCount++
		}
	}
	return codeCellCount, nil
}

func extractCellSource(src any) string {
	switch v := src.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, item := range v {
			if s, ok := item.(string); ok {
				b.WriteString(s)
			}
		}
		return b.String()
	default:
		return ""
	}
}

func splitNotebookLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.SplitAfter(s, "\n")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// ExecuteNotebook executes every code cell in an nbformat v4 .ipynb document sequentially
// on a live Colab Jupyter kernel and returns the updated .ipynb JSON with captured outputs.
func (c *Client) ExecuteNotebook(ctx context.Context, sess *SessionRecord, raw []byte, opts NotebookOptions) (*NotebookResult, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse .ipynb: %w", err)
	}
	cellsRaw, ok := doc["cells"].([]any)
	if !ok {
		return nil, fmt.Errorf("invalid .ipynb: missing 'cells' array")
	}

	totalCode := 0
	for _, item := range cellsRaw {
		if cm, ok := item.(map[string]any); ok {
			if ct, _ := cm["cell_type"].(string); ct == "code" {
				totalCode++
			}
		}
	}

	execFn := opts.ExecuteFn
	if execFn == nil {
		execFn = func(eCtx context.Context, code string) (*ExecResult, error) {
			return c.Execute(eCtx, sess, code, ExecOptions{
				Timeout:   opts.ExecTimeout,
				Store:     opts.Store,
				OnStdout:  opts.OnStdout,
				OnStderr:  opts.OnStderr,
				KeepAlive: opts.KeepAlive,
			})
		}
	}

	res := &NotebookResult{TotalCodeCells: totalCode}
	execCount := 0
	codeIdx := 0

	for _, item := range cellsRaw {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if ct, _ := cm["cell_type"].(string); ct != "code" {
			continue
		}
		codeIdx++
		src := extractCellSource(cm["source"])
		if strings.TrimSpace(src) == "" {
			cm["execution_count"] = nil
			cm["outputs"] = []any{}
			continue
		}
		if opts.OnCellStart != nil {
			opts.OnCellStart(codeIdx, totalCode)
		}

		cellRes, err := execFn(ctx, src)
		if err != nil {
			res.ExitCode = 1
			res.FailedCells++
			outBytes, _ := json.MarshalIndent(doc, "", " ")
			res.OutputJSON = append(outBytes, '\n')
			return res, fmt.Errorf("cell %d/%d failed: %w", codeIdx, totalCode, err)
		}

		execCount++
		res.ExecutedCells++
		cm["execution_count"] = execCount

		outputs := make([]any, 0, 4)
		if cellRes.Stdout != "" {
			outputs = append(outputs, map[string]any{
				"output_type": "stream",
				"name":        "stdout",
				"text":        splitNotebookLines(cellRes.Stdout),
			})
		}
		if cellRes.Stderr != "" {
			outputs = append(outputs, map[string]any{
				"output_type": "stream",
				"name":        "stderr",
				"text":        splitNotebookLines(cellRes.Stderr),
			})
		}
		if len(cellRes.Images) > 0 {
			mimes := make([]string, 0, len(cellRes.Images))
			for m := range cellRes.Images {
				mimes = append(mimes, m)
			}
			sort.Strings(mimes)
			dataMap := make(map[string]any, len(mimes))
			for _, m := range mimes {
				dataMap[m] = string(cellRes.Images[m])
			}
			outputs = append(outputs, map[string]any{
				"output_type": "display_data",
				"data":        dataMap,
				"metadata":    map[string]any{},
			})
		}
		if cellRes.Result != "" {
			outputs = append(outputs, map[string]any{
				"output_type":     "execute_result",
				"execution_count": execCount,
				"data": map[string]any{
					"text/plain": splitNotebookLines(cellRes.Result),
				},
				"metadata": map[string]any{},
			})
		}
		if cellRes.Error != nil {
			res.FailedCells++
			res.ExitCode = 1
			tb := cellRes.Error.Traceback
			if tb == nil {
				tb = []string{}
			}
			outputs = append(outputs, map[string]any{
				"output_type": "error",
				"ename":       cellRes.Error.Name,
				"evalue":      cellRes.Error.Value,
				"traceback":   tb,
			})
		}
		cm["outputs"] = outputs

		if cellRes.Error != nil && !opts.AllowErrors {
			break
		}
	}

	outBytes, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return nil, fmt.Errorf("encode output .ipynb: %w", err)
	}
	res.OutputJSON = append(outBytes, '\n')
	return res, nil
}

// KernelIdleReport captures a Colab runtime's live Jupyter kernel execution state and idle duration.
type KernelIdleReport struct {
	KernelCount  int
	Busy         bool
	Idle         bool
	LastActivity time.Time
	IdleFor      time.Duration
}

// InspectKernelIdle queries GET /api/kernels on the runtime proxy to check whether all kernels
// are idle and how long since the most recent kernel activity (used by `colab watch --auto-stop-idle`).
func (c *Client) InspectKernelIdle(ctx context.Context, sess *SessionRecord, now time.Time) (*KernelIdleReport, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodGet, "/api/kernels", nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("inspect kernels HTTP %d", resp.StatusCode)
	}

	var kernels []struct {
		ID             string `json:"id"`
		ExecutionState string `json:"execution_state"`
		LastActivity   string `json:"last_activity"`
	}
	if err := json.Unmarshal(raw, &kernels); err != nil {
		return nil, err
	}

	rep := &KernelIdleReport{KernelCount: len(kernels)}
	var latest time.Time
	for _, k := range kernels {
		st := strings.ToLower(strings.TrimSpace(k.ExecutionState))
		if st == "busy" || st == "starting" {
			rep.Busy = true
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, pErr := time.Parse(layout, strings.TrimSpace(k.LastActivity)); pErr == nil {
				if t.After(latest) {
					latest = t
				}
				break
			}
		}
	}
	if rep.Busy {
		rep.Idle = false
		rep.LastActivity = now
		rep.IdleFor = 0
		return rep, nil
	}
	if latest.IsZero() && sess != nil && !sess.CreatedAt.IsZero() {
		latest = sess.CreatedAt
	}
	rep.Idle = true
	rep.LastActivity = latest
	if !latest.IsZero() {
		if d := now.Sub(latest); d > 0 {
			rep.IdleFor = d
		}
	}
	return rep, nil
}
