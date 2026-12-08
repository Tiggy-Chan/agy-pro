package colab

import (
	"bytes"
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

func marshalNotebookJSON(doc map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildCellOutputs(cellRes *ExecResult, execCount int) []any {
	if cellRes == nil {
		return []any{}
	}
	// Prefer ordered rich Jupyter outputs captured directly from the WebSocket (preserves multiple
	// plots, HTML/SVG/LaTeX MIME bundles, and avoids duplicate error tracebacks in stderr).
	if len(cellRes.Outputs) > 0 {
		out := make([]any, 0, len(cellRes.Outputs)+1)
		hasErrOut := false
		for _, item := range cellRes.Outputs {
			cp := make(map[string]any, len(item))
			for k, v := range item {
				cp[k] = v
			}
			if ot, _ := cp["output_type"].(string); ot == "execute_result" {
				cp["execution_count"] = execCount
			} else if ot == "error" {
				hasErrOut = true
			}
			out = append(out, cp)
		}
		// Ensure kernel-death / execute_reply errors without an iopub error frame are never dropped.
		if cellRes.Error != nil && !hasErrOut {
			tb := cellRes.Error.Traceback
			if tb == nil {
				tb = []string{}
			}
			out = append(out, map[string]any{
				"output_type": "error",
				"ename":       cellRes.Error.Name,
				"evalue":      cellRes.Error.Value,
				"traceback":   tb,
			})
		}
		return out
	}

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
	return outputs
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

	runCtx := ctx
	var cancelRun context.CancelFunc
	if opts.ExecTimeout > 0 {
		runCtx, cancelRun = context.WithTimeout(ctx, opts.ExecTimeout)
		defer cancelRun()
	}

	execFn := opts.ExecuteFn
	if execFn == nil {
		execFn = func(eCtx context.Context, code string) (*ExecResult, error) {
			var cellTimeout time.Duration
			if dl, ok := eCtx.Deadline(); ok {
				if rem := time.Until(dl); rem > 0 {
					cellTimeout = rem
				}
			}
			return c.Execute(eCtx, sess, code, ExecOptions{
				Timeout:   cellTimeout,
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

		cellRes, err := execFn(runCtx, src)
		if err != nil {
			res.ExitCode = 1
			res.FailedCells++
			// Interrupt runaway remote kernel on timeout/cancellation when running against a real VM.
			if opts.ExecuteFn == nil && sess != nil && runCtx.Err() != nil {
				iCtx, iCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = c.InterruptKernel(iCtx, sess)
				iCancel()
			}
			// Preserve partial outputs captured before transport error/timeout.
			if cellRes != nil {
				if partial := buildCellOutputs(cellRes, execCount+1); len(partial) > 0 {
					execCount++
					res.ExecutedCells++
					cm["execution_count"] = execCount
					cm["outputs"] = partial
				}
			}
			// Only emit OutputJSON if at least one cell executed/produced output so cell-1 transport
			// errors never clobber an --in-place source notebook.
			if res.ExecutedCells > 0 {
				if outBytes, mErr := marshalNotebookJSON(doc); mErr == nil {
					res.OutputJSON = outBytes
				}
			}
			return res, fmt.Errorf("cell %d/%d failed: %w", codeIdx, totalCode, err)
		}

		execCount++
		res.ExecutedCells++
		cm["execution_count"] = execCount
		cm["outputs"] = buildCellOutputs(cellRes, execCount)

		cellFailed := cellRes != nil && (cellRes.Error != nil || cellRes.ExitCode != 0)
		if cellFailed {
			res.FailedCells++
			if cellRes.ExitCode != 0 {
				res.ExitCode = cellRes.ExitCode
			} else {
				res.ExitCode = 1
			}
			if !opts.AllowErrors {
				break
			}
		}
	}

	outBytes, err := marshalNotebookJSON(doc)
	if err != nil {
		return nil, fmt.Errorf("encode output .ipynb: %w", err)
	}
	res.OutputJSON = outBytes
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

// InspectKernelIdle queries GET /api/kernels (and /api/terminals) on the runtime proxy to check
// whether all kernels are idle and how long since the most recent kernel activity.
// Fails closed (Idle=false) when zero kernels exist (e.g. active `colab ssh` VM), when any kernel
// state is not strictly "idle", when any terminal is active, or when timestamps cannot be parsed.
func (c *Client) InspectKernelIdle(ctx context.Context, sess *SessionRecord, now time.Time) (*KernelIdleReport, error) {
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

	// Prefer server HTTP Date header when caller did not supply an explicit clock (eliminates local clock skew).
	if now.IsZero() {
		if dh := strings.TrimSpace(resp.Header.Get("Date")); dh != "" {
			if srvTime, dErr := http.ParseTime(dh); dErr == nil {
				now = srvTime.UTC()
			}
		}
		if now.IsZero() {
			now = time.Now().UTC()
		}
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
	// Zero kernels may indicate a live `colab ssh` / shell training VM with no Jupyter kernel.
	// Fail closed rather than assuming idle from VM creation time.
	if len(kernels) == 0 {
		rep.Idle = false
		return rep, nil
	}

	var latest time.Time
	allParsed := true
	for _, k := range kernels {
		st := strings.ToLower(strings.TrimSpace(k.ExecutionState))
		// Fail closed: ONLY strictly "idle" counts as idle (busy/starting/restarting/unknown -> Busy).
		if st != "idle" {
			rep.Busy = true
		}
		parsed := false
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, pErr := time.Parse(layout, strings.TrimSpace(k.LastActivity)); pErr == nil {
				parsed = true
				if t.After(latest) {
					latest = t
				}
				break
			}
		}
		if !parsed {
			allParsed = false
		}
	}
	if rep.Busy {
		rep.Idle = false
		rep.LastActivity = now
		rep.IdleFor = 0
		return rep, nil
	}

	// If any kernel lacked a valid last_activity timestamp, fail closed instead of guessing.
	if !allParsed || latest.IsZero() {
		rep.Idle = false
		return rep, nil
	}

	// Also fail closed if any Jupyter web terminal is open on the runtime.
	if tResp, tErr := c.runtimeHTTPRequest(reqCtx, sess, http.MethodGet, "/api/terminals", nil, nil); tErr == nil {
		tRaw, _ := io.ReadAll(io.LimitReader(tResp.Body, 256<<10))
		_ = tResp.Body.Close()
		if tResp.StatusCode == http.StatusOK {
			var terms []map[string]any
			if json.Unmarshal(tRaw, &terms) == nil && len(terms) > 0 {
				rep.Busy = true
				rep.Idle = false
				rep.LastActivity = now
				return rep, nil
			}
		}
	}

	rep.Idle = true
	rep.LastActivity = latest
	if d := now.Sub(latest); d > 0 {
		rep.IdleFor = d
	}
	return rep, nil
}
