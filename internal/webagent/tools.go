package webagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// ToolExecOptions configures the sandboxed coding toolset exposed to Gemini Web.
type ToolExecOptions struct {
	ReadOnly       bool
	EnableShell    bool
	EnableCallback bool // Registers report_task_result for delegated subagent completion
	SourceLabel    string
	OnTaskReport   func(TaskReport)
}

// ToolResult mirrors MCP CallToolResult.
type ToolResult struct {
	Content           []ToolTextContent `json:"content"`
	StructuredContent any               `json:"structuredContent,omitempty"`
	IsError           bool              `json:"isError,omitempty"`
}

// ToolTextContent is a single text content item in MCP tool responses.
type ToolTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Toolkit executes sandboxed workspace operations on behalf of Gemini Web (either over
// Streamable HTTP MCP in DevMode or via the local Tool-Bridge loop on standard Gemini Web).
type Toolkit struct {
	ws     *Workspace
	store  *Store
	patch  *PatchEngine
	opts   ToolExecOptions

	auditMu sync.Mutex
	audit   []AuditEntry
}

func NewToolkit(ws *Workspace, store *Store, opts ToolExecOptions) *Toolkit {
	if opts.SourceLabel == "" {
		opts.SourceLabel = "devmode"
	}
	return &Toolkit{
		ws:    ws,
		store: store,
		patch: NewPatchEngine(store),
		opts:  opts,
	}
}

// Workspace returns the locked workspace controller.
func (t *Toolkit) Workspace() *Workspace { return t.ws }

// PatchEngine returns the atomic patch & rollback engine.
func (t *Toolkit) PatchEngine() *PatchEngine { return t.patch }

// RecentAudit returns up to n most recent tool executions recorded in memory.
func (t *Toolkit) RecentAudit(n int) []AuditEntry {
	t.auditMu.Lock()
	defer t.auditMu.Unlock()
	if n <= 0 || n > len(t.audit) {
		n = len(t.audit)
	}
	out := make([]AuditEntry, n)
	copy(out, t.audit[len(t.audit)-n:])
	return out
}

func (t *Toolkit) recordAudit(entry AuditEntry) {
	t.auditMu.Lock()
	t.audit = append(t.audit, entry)
	if len(t.audit) > MaxAuditEntries {
		t.audit = t.audit[len(t.audit)-MaxAuditEntries:]
	}
	t.auditMu.Unlock()
	if t.store != nil {
		t.store.AppendAudit(entry)
	}
}

// Definitions returns the JSON-Schema tool definitions exposed to MCP clients and Tool-Bridge prompts.
func (t *Toolkit) Definitions() []map[string]any {
	tools := []map[string]any{
		{
			"name":        "workspace_snapshot",
			"title":       "Workspace Snapshot",
			"description": "Inspect the locked workspace directory tree, detected project/build stacks, and git status summary.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string", "description": "Optional relative subdirectory (default '.')."},
					"max_depth": map[string]any{"type": "integer", "description": "Max directory depth (default 4, max 10)."},
					"max_files": map[string]any{"type": "integer", "description": "Max files listed (default 300, max 1000)."},
				},
			},
		},
		{
			"name":        "code_outline",
			"title":       "Code Outline",
			"description": "Extract structural symbols (functions, methods, types, classes, headings) and line ranges from one or more workspace files.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"paths":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Relative file paths inside the workspace (max 25)."},
					"max_symbols": map[string]any{"type": "integer", "description": "Max symbols per file (default 120)."},
				},
				"required": []string{"paths"},
			},
		},
		{
			"name":        "code_search",
			"title":       "Code Search",
			"description": "Search literal text or regex patterns across the locked workspace (uses ripgrep when available, with pure-Go fallback).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":          map[string]any{"type": "string", "description": "Search query string or regular expression."},
					"regex":          map[string]any{"type": "boolean", "description": "Treat query as a regex (default false = literal)."},
					"case_sensitive": map[string]any{"type": "boolean", "description": "Case-sensitive search (default true)."},
					"path":           map[string]any{"type": "string", "description": "Optional relative subdirectory or file to scope search."},
					"glob":           map[string]any{"type": "string", "description": "Optional filename glob filter (e.g. '*.go', '*.ts')."},
					"max_results":    map[string]any{"type": "integer", "description": "Maximum matching lines (default 60, max 200)."},
				},
				"required": []string{"query"},
			},
		},
		{
			"name":        "batch_read",
			"title":       "Batch File Read",
			"description": "Read specific line ranges from one or more workspace files in a single call with line numbers.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"files": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path":       map[string]any{"type": "string", "description": "Relative file path."},
								"start_line": map[string]any{"type": "integer", "description": "1-based start line (default 1)."},
								"end_line":   map[string]any{"type": "integer", "description": "1-based inclusive end line (default start+199)."},
							},
							"required": []string{"path"},
						},
						"description": "List of file slices to read (max 20).",
					},
				},
				"required": []string{"files"},
			},
		},
		{
			"name":        "git_diff",
			"title":       "Git Diff & Status",
			"description": "Return git branch, short status, and unified diff (unstaged or staged) inside the workspace.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"staged":    map[string]any{"type": "boolean", "description": "Inspect staged changes (--cached)."},
					"stat_only": map[string]any{"type": "boolean", "description": "Return --stat summary instead of full hunks."},
					"paths":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional path filters."},
				},
			},
		},
	}

	if !t.opts.ReadOnly {
		tools = append(tools,
			map[string]any{
				"name":        "safe_patch",
				"title":       "Atomic Safe Patch",
				"description": "Two-stage atomic multi-file patcher with automatic rollback snapshot and optional post-write verification command. Either every hunk validates and applies, or zero files change.",
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"edits": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"path":      map[string]any{"type": "string"},
									"create":    map[string]any{"type": "boolean"},
									"overwrite": map[string]any{"type": "boolean"},
									"content":   map[string]any{"type": "string"},
									"hunks": map[string]any{
										"type": "array",
										"items": map[string]any{
											"type": "object",
											"properties": map[string]any{
												"target":      map[string]any{"type": "string"},
												"replacement": map[string]any{"type": "string"},
												"replace_all": map[string]any{"type": "boolean"},
											},
											"required": []string{"target", "replacement"},
										},
									},
								},
								"required": []string{"path"},
							},
						},
						"verify_cmd":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional allowlisted verify argv (e.g. ['go','test','./...'])."},
						"rollback_on_verify_err": map[string]any{"type": "boolean", "description": "Automatically roll back the patch if verify_cmd fails."},
					},
					"required": []string{"edits"},
				},
			},
			map[string]any{
				"name":        "scoped_exec",
				"title":       "Allowlisted Scoped Exec",
				"description": "Run an allowlisted development tool (go, git, cargo, npm, pnpm, yarn, npx, pytest, python3, make, tsc, vitest, jest, swift, mvn, gradle, rg) directly inside the workspace with no shell interpretation.",
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command":     map[string]any{"type": "string", "description": "Allowlisted binary name (e.g. 'go', 'cargo', 'npm', 'pytest', 'git')."},
						"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Command arguments passed directly without a shell."},
						"subdir":      map[string]any{"type": "string", "description": "Optional relative subdirectory inside workspace."},
						"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 45, max 120)."},
					},
					"required": []string{"command"},
				},
			},
			map[string]any{
				"name":        "rollback_last",
				"title":       "Rollback Last Patch",
				"description": "Atomically undo the most recent safe_patch operation in the current workspace, restoring modified files and removing newly created files.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			},
		)
	}

	if t.opts.EnableShell && !t.opts.ReadOnly {
		tools = append(tools, map[string]any{
			"name":        "shell_exec",
			"title":       "Unrestricted Workspace Shell (Opt-In)",
			"description": "Execute a shell command inside the workspace root. Explicitly unlocked by the user; bypasses allowlist and automatic patch snapshots.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"script":      map[string]any{"type": "string", "description": "Shell command line to run."},
					"subdir":      map[string]any{"type": "string", "description": "Optional relative subdirectory inside workspace."},
					"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 45, max 120)."},
				},
				"required": []string{"script"},
			},
		})
	}

	if t.opts.EnableCallback {
		tools = append(tools, map[string]any{
			"name":        "report_task_result",
			"title":       "Report Delegated Task Result",
			"description": "Submit the compact final JSON report for a task delegated from agy / Antigravity Desktop so the parent agent receives results immediately.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id":       map[string]any{"type": "string", "description": "Delegated task ID provided in the task brief."},
					"status":        map[string]any{"type": "string", "enum": []string{"completed", "blocked", "needs_human"}, "description": "Outcome status."},
					"summary":       map[string]any{"type": "string", "description": "Concise final summary (keep under 2500 chars)."},
					"files_changed": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"verification":  map[string]any{"type": "string", "description": "Checks/tests executed and their result."},
					"next_steps":    map[string]any{"type": "string", "description": "Optional recommended follow-ups."},
				},
				"required": []string{"summary"},
			},
		})
	}

	return tools
}

// Call executes a named sandboxed tool and logs an audit record.
func (t *Toolkit) Call(ctx context.Context, name string, rawArgs json.RawMessage) (ToolResult, bool) {
	start := time.Now()
	var res ToolResult
	var summary string
	mutated := false
	unknown := false

	switch name {
	case "workspace_snapshot":
		res, summary = t.toolWorkspaceSnapshot(ctx, rawArgs)
	case "code_outline":
		res, summary = t.toolCodeOutline(rawArgs)
	case "code_search":
		res, summary = t.toolCodeSearch(ctx, rawArgs)
	case "batch_read":
		res, summary = t.toolBatchRead(rawArgs)
	case "git_diff":
		res, summary = t.toolGitDiff(ctx, rawArgs)
	case "safe_patch":
		if t.opts.ReadOnly {
			res = mkToolErr("safe_patch is disabled in read-only mode")
			summary = "blocked (read-only)"
		} else {
			res, summary = t.toolSafePatch(ctx, rawArgs)
			mutated = !res.IsError
		}
	case "scoped_exec":
		if t.opts.ReadOnly {
			res = mkToolErr("scoped_exec is disabled in read-only mode")
			summary = "blocked (read-only)"
		} else {
			res, summary = t.toolScopedExec(ctx, rawArgs)
		}
	case "rollback_last":
		if t.opts.ReadOnly {
			res = mkToolErr("rollback_last is disabled in read-only mode")
			summary = "blocked (read-only)"
		} else {
			res, summary = t.toolRollbackLast()
			mutated = !res.IsError
		}
	case "shell_exec":
		if !t.opts.EnableShell || t.opts.ReadOnly {
			res = mkToolErr("shell_exec is disabled (start gateway with --enable-shell to unlock)")
			summary = "blocked (disabled)"
		} else {
			res, summary = t.toolShellExec(ctx, rawArgs)
			mutated = !res.IsError
		}
	case "report_task_result":
		if !t.opts.EnableCallback {
			unknown = true
		} else {
			res, summary = t.toolReportTaskResult(rawArgs)
		}
	default:
		unknown = true
	}

	if !unknown {
		t.recordAudit(AuditEntry{
			At:         nowUnix(),
			Tool:       name,
			Summary:    truncateStr(summary, 160),
			DurationMs: time.Since(start).Milliseconds(),
			Mutated:    mutated,
			IsError:    res.IsError,
			Source:     t.opts.SourceLabel,
		})
	}
	return res, unknown
}

func mkToolOK(text string, structured any) ToolResult {
	return ToolResult{
		Content:           []ToolTextContent{{Type: "text", Text: text}},
		StructuredContent: structured,
	}
}

func mkToolErr(msg string) ToolResult {
	return ToolResult{
		Content: []ToolTextContent{{Type: "text", Text: "Error: " + msg}},
		IsError: true,
	}
}

func (t *Toolkit) toolWorkspaceSnapshot(ctx context.Context, rawArgs json.RawMessage) (ToolResult, string) {
	var args struct {
		Path     string `json:"path"`
		MaxDepth int    `json:"max_depth"`
		MaxFiles int    `json:"max_files"`
	}
	args.Path = "."
	args.MaxDepth = 4
	args.MaxFiles = 300
	_ = json.Unmarshal(rawArgs, &args)
	if args.MaxDepth > 10 {
		args.MaxDepth = 10
	}
	if args.MaxFiles > 1000 {
		args.MaxFiles = 1000
	}

	files, truncated, err := t.ws.WalkFiles(args.Path, args.MaxDepth, args.MaxFiles)
	if err != nil {
		return mkToolErr(err.Error()), "error"
	}

	stacks := detectProjectStacks(t.ws.Root())
	branch, dirty := quickGitSummary(ctx, t.ws.Root())

	var sb strings.Builder
	fmt.Fprintf(&sb, "Workspace: %s\n", t.ws.Root())
	if branch != "" {
		fmt.Fprintf(&sb, "Git: branch=%s dirty=%d\n", branch, dirty)
	}
	if len(stacks) > 0 {
		fmt.Fprintf(&sb, "Stacks: %s\n", strings.Join(stacks, ", "))
	}
	fmt.Fprintf(&sb, "Files (%d%s):\n", len(files), ternaryStr(truncated, "+", ""))
	for _, f := range files {
		sb.WriteString("  " + f + "\n")
	}

	payload := map[string]any{
		"workspace": t.ws.Root(),
		"branch":    branch,
		"dirty":     dirty,
		"stacks":    stacks,
		"count":     len(files),
		"truncated": truncated,
		"files":     files,
	}
	return mkToolOK(sb.String(), payload), fmt.Sprintf("path=%s files=%d", args.Path, len(files))
}

func (t *Toolkit) toolCodeOutline(rawArgs json.RawMessage) (ToolResult, string) {
	var args struct {
		Paths      []string `json:"paths"`
		MaxSymbols int      `json:"max_symbols"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || len(args.Paths) == 0 {
		return mkToolErr("paths array is required"), "invalid args"
	}
	if len(args.Paths) > 25 {
		args.Paths = args.Paths[:25]
	}

	outlines := make([]FileOutline, 0, len(args.Paths))
	var sb strings.Builder
	for _, p := range args.Paths {
		abs, rel, err := t.ws.ResolvePath(p, false)
		if err != nil {
			outlines = append(outlines, FileOutline{Path: p, Error: err.Error()})
			fmt.Fprintf(&sb, "## %s\n  error: %s\n", p, err.Error())
			continue
		}
		ol := ExtractOutline(abs, rel, args.MaxSymbols)
		outlines = append(outlines, ol)
		fmt.Fprintf(&sb, "## %s (%s, %d lines)\n", ol.Path, ol.Language, ol.LineCount)
		if ol.Error != "" {
			fmt.Fprintf(&sb, "  error: %s\n", ol.Error)
			continue
		}
		for _, sym := range ol.Symbols {
			if sym.EndLine > sym.StartLine {
				fmt.Fprintf(&sb, "  L%d-L%d  %-9s %s\n", sym.StartLine, sym.EndLine, sym.Kind, sym.Name)
			} else {
				fmt.Fprintf(&sb, "  L%d  %-9s %s\n", sym.StartLine, sym.Kind, sym.Name)
			}
		}
	}
	return mkToolOK(sb.String(), map[string]any{"outlines": outlines}), fmt.Sprintf("%d file(s)", len(args.Paths))
}

type searchHit struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

func (t *Toolkit) toolCodeSearch(ctx context.Context, rawArgs json.RawMessage) (ToolResult, string) {
	var args struct {
		Query         string `json:"query"`
		Regex         bool   `json:"regex"`
		CaseSensitive *bool  `json:"case_sensitive"`
		Path          string `json:"path"`
		Glob          string `json:"glob"`
		MaxResults    int    `json:"max_results"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Query) == "" {
		return mkToolErr("query is required"), "invalid args"
	}
	caseSens := true
	if args.CaseSensitive != nil {
		caseSens = *args.CaseSensitive
	}
	if args.MaxResults <= 0 {
		args.MaxResults = 60
	}
	if args.MaxResults > 200 {
		args.MaxResults = 200
	}

	targetAbs, targetRel, err := t.ws.ResolvePath(args.Path, false)
	if err != nil {
		return mkToolErr(err.Error()), "path error"
	}

	hits, truncated, engine, err := runWorkspaceSearch(ctx, t.ws.Root(), targetAbs, args.Query, args.Regex, caseSens, args.Glob, args.MaxResults)
	if err != nil {
		return mkToolErr(err.Error()), "search error"
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Search %q in %s (%s): %d match(es)%s\n", args.Query, targetRel, engine, len(hits), ternaryStr(truncated, " [truncated]", ""))
	for _, h := range hits {
		fmt.Fprintf(&sb, "%s:%d: %s\n", h.Path, h.Line, h.Text)
	}
	return mkToolOK(sb.String(), map[string]any{
		"query":     args.Query,
		"engine":    engine,
		"count":     len(hits),
		"truncated": truncated,
		"matches":   hits,
	}), fmt.Sprintf("q=%q hits=%d (%s)", truncateStr(args.Query, 32), len(hits), engine)
}

func (t *Toolkit) toolBatchRead(rawArgs json.RawMessage) (ToolResult, string) {
	type fileSpec struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	var rawObj struct {
		Files []json.RawMessage `json:"files"`
		Paths []json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(rawArgs, &rawObj); err != nil {
		return mkToolErr("files array is required"), "invalid args"
	}
	items := rawObj.Files
	if len(items) == 0 {
		items = rawObj.Paths
	}
	files := make([]fileSpec, 0, len(items))
	for _, it := range items {
		var sp fileSpec
		if json.Unmarshal(it, &sp) == nil && strings.TrimSpace(sp.Path) != "" {
			files = append(files, sp)
			continue
		}
		var plain string
		if json.Unmarshal(it, &plain) == nil && strings.TrimSpace(plain) != "" {
			files = append(files, fileSpec{Path: plain})
		}
	}
	if len(files) == 0 {
		return mkToolErr("files array is required"), "invalid args"
	}
	if len(files) > 20 {
		files = files[:20]
	}

	type readSliceOut struct {
		Path       string `json:"path"`
		StartLine  int    `json:"start_line"`
		EndLine    int    `json:"end_line"`
		TotalLines int    `json:"total_lines"`
		Content    string `json:"content,omitempty"`
		Error      string `json:"error,omitempty"`
	}

	results := make([]readSliceOut, 0, len(files))
	var sb strings.Builder
	totalBytes := 0
	truncatedBudget := false

	for _, f := range files {
		abs, rel, err := t.ws.ResolvePath(f.Path, false)
		if err != nil {
			results = append(results, readSliceOut{Path: f.Path, Error: err.Error()})
			fmt.Fprintf(&sb, "=== %s ===\nError: %s\n\n", f.Path, err.Error())
			continue
		}
		raw, err := os.ReadFile(abs)
		if err != nil {
			results = append(results, readSliceOut{Path: rel, Error: err.Error()})
			fmt.Fprintf(&sb, "=== %s ===\nError: %s\n\n", rel, err.Error())
			continue
		}
		if isLikelyBinary(raw) {
			results = append(results, readSliceOut{Path: rel, Error: "binary file skipped"})
			fmt.Fprintf(&sb, "=== %s ===\nError: binary file skipped\n\n", rel)
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		start := f.StartLine
		if start < 1 {
			start = 1
		}
		end := f.EndLine
		if end <= 0 {
			end = start + 199
		}
		if end > len(lines) {
			end = len(lines)
		}
		if start > len(lines) {
			start = len(lines)
		}
		var chunk strings.Builder
		actualEnd := start - 1
		for ln := start; ln <= end; ln++ {
			formatted := fmt.Sprintf("%d: %s\n", ln, lines[ln-1])
			if totalBytes+len(formatted) > MaxReadTotalBytes {
				truncatedBudget = true
				break
			}
			chunk.WriteString(formatted)
			totalBytes += len(formatted)
			actualEnd = ln
		}
		results = append(results, readSliceOut{
			Path:       rel,
			StartLine:  start,
			EndLine:    actualEnd,
			TotalLines: len(lines),
			Content:    chunk.String(),
		})
		fmt.Fprintf(&sb, "=== %s (L%d-L%d / %d) ===\n%s\n", rel, start, actualEnd, len(lines), chunk.String())
		if truncatedBudget {
			sb.WriteString("[output truncated: 256 KiB batch_read limit reached]\n")
			break
		}
	}

	return mkToolOK(sb.String(), map[string]any{
		"files":     results,
		"truncated": truncatedBudget,
	}), fmt.Sprintf("%d slice(s), %dB", len(files), totalBytes)
}

func (t *Toolkit) toolGitDiff(ctx context.Context, rawArgs json.RawMessage) (ToolResult, string) {
	var args struct {
		Staged   bool     `json:"staged"`
		StatOnly bool     `json:"stat_only"`
		Paths    []string `json:"paths"`
	}
	_ = json.Unmarshal(rawArgs, &args)

	statusOut, err := runDirectCommand(ctx, t.ws.Root(), 15*time.Second, "git", "status", "--short", "--branch")
	if err != nil {
		return mkToolErr("git status failed: " + err.Error()), "git error"
	}

	diffArgs := []string{"diff"}
	if args.Staged {
		diffArgs = append(diffArgs, "--cached")
	}
	if args.StatOnly {
		diffArgs = append(diffArgs, "--stat")
	}
	if len(args.Paths) > 0 {
		diffArgs = append(diffArgs, "--")
		for _, p := range args.Paths {
			_, rel, rErr := t.ws.ResolvePath(p, true)
			if rErr != nil {
				return mkToolErr(rErr.Error()), "path error"
			}
			diffArgs = append(diffArgs, rel)
		}
	}
	diffOut, err := runDirectCommand(ctx, t.ws.Root(), 20*time.Second, "git", diffArgs...)
	if err != nil {
		return mkToolErr("git diff failed: " + err.Error()), "git diff error"
	}
	truncated := false
	if len(diffOut) > MaxExecOutputBytes {
		diffOut = diffOut[:MaxExecOutputBytes] + "\n...[diff truncated]"
		truncated = true
	}

	combined := "=== git status ===\n" + strings.TrimSpace(statusOut) + "\n\n=== git diff ===\n" + strings.TrimSpace(diffOut)
	return mkToolOK(combined, map[string]any{
		"status":    strings.TrimSpace(statusOut),
		"diff":      diffOut,
		"truncated": truncated,
	}), fmt.Sprintf("staged=%v stat=%v", args.Staged, args.StatOnly)
}

func (t *Toolkit) toolSafePatch(ctx context.Context, rawArgs json.RawMessage) (ToolResult, string) {
	var args struct {
		Edits               []FilePatchOp `json:"edits"`
		VerifyCmd           []string      `json:"verify_cmd"`
		RollbackOnVerifyErr bool          `json:"rollback_on_verify_err"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mkToolErr("invalid safe_patch arguments: " + err.Error()), "invalid args"
	}

	res, err := t.patch.Apply(t.ws, args.Edits)
	if err != nil {
		return mkToolErr(err.Error()), "patch rejected"
	}

	if len(args.VerifyCmd) > 0 {
		cmdName := args.VerifyCmd[0]
		cmdArgs := args.VerifyCmd[1:]
		res.VerifyCommand = strings.Join(args.VerifyCmd, " ")
		if err := validateAllowlistedCommand(cmdName, cmdArgs); err != nil {
			return mkToolErr("patch applied (snapshot " + res.SnapshotID + "), but verify_cmd rejected: " + err.Error()), "verify rejected"
		}
		out, vErr := runDirectCommand(ctx, t.ws.Root(), DefaultExecTimeout, cmdName, cmdArgs...)
		res.VerifyOutput = truncateStr(out, 6000)
		if vErr != nil {
			res.Verified = false
			if args.RollbackOnVerifyErr {
				if _, rbErr := t.patch.RollbackByID(res.SnapshotID); rbErr == nil {
					res.RolledBackAuto = true
				}
			}
			msg := fmt.Sprintf("Verification failed (%s): %v\n%s", res.VerifyCommand, vErr, res.VerifyOutput)
			if res.RolledBackAuto {
				msg = "Auto-rolled back snapshot " + res.SnapshotID + " because " + msg
			}
			return ToolResult{
				Content:           []ToolTextContent{{Type: "text", Text: msg}},
				StructuredContent: res,
				IsError:           true,
			}, fmt.Sprintf("%d file(s), verify failed", len(res.FilesChanged))
		}
		res.Verified = true
	}

	summary := fmt.Sprintf("Patched %d file(s) (%d hunk(s), snapshot=%s): %s",
		len(res.FilesChanged), res.HunksApplied, res.SnapshotID, strings.Join(res.FilesChanged, ", "))
	if res.VerifyCommand != "" {
		summary += "\nVerify OK (" + res.VerifyCommand + ")"
	}
	return mkToolOK(summary, res), fmt.Sprintf("%d file(s), %d hunk(s)", len(res.FilesChanged), res.HunksApplied)
}

func (t *Toolkit) toolScopedExec(ctx context.Context, rawArgs json.RawMessage) (ToolResult, string) {
	var args struct {
		Command    string   `json:"command"`
		Args       []string `json:"args"`
		Subdir     string   `json:"subdir"`
		TimeoutSec int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Command) == "" {
		return mkToolErr("command is required"), "invalid args"
	}
	if err := validateAllowlistedCommand(args.Command, args.Args); err != nil {
		return mkToolErr(err.Error()), "blocked command"
	}
	workDir := t.ws.Root()
	if strings.TrimSpace(args.Subdir) != "" {
		abs, _, err := t.ws.ResolvePath(args.Subdir, false)
		if err != nil {
			return mkToolErr(err.Error()), "bad subdir"
		}
		workDir = abs
	}
	timeout := DefaultExecTimeout
	if args.TimeoutSec > 0 {
		if args.TimeoutSec > 120 {
			args.TimeoutSec = 120
		}
		timeout = time.Duration(args.TimeoutSec) * time.Second
	}

	out, err := runDirectCommand(ctx, workDir, timeout, args.Command, args.Args...)
	truncated := false
	if len(out) > MaxExecOutputBytes {
		out = out[:MaxExecOutputBytes] + "\n...[output truncated]"
		truncated = true
	}
	exitCode := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	payload := map[string]any{
		"command":   args.Command,
		"args":      args.Args,
		"exit_code": exitCode,
		"truncated": truncated,
		"output":    out,
	}
	text := fmt.Sprintf("$ %s %s (exit=%d)\n%s", args.Command, strings.Join(args.Args, " "), exitCode, out)
	if err != nil {
		return ToolResult{
			Content:           []ToolTextContent{{Type: "text", Text: text}},
			StructuredContent: payload,
			IsError:           true,
		}, fmt.Sprintf("%s (exit=%d)", args.Command, exitCode)
	}
	return mkToolOK(text, payload), fmt.Sprintf("%s ok", args.Command)
}

func (t *Toolkit) toolRollbackLast() (ToolResult, string) {
	res, err := t.patch.RollbackLast(t.ws.Root())
	if err != nil {
		return mkToolErr(err.Error()), "rollback error"
	}
	msg := fmt.Sprintf("Rolled back snapshot %s (restored=%d, deleted=%d)",
		res.SnapshotID, len(res.Restored), len(res.Deleted))
	return mkToolOK(msg, res), fmt.Sprintf("snapshot=%s", res.SnapshotID)
}

func (t *Toolkit) toolShellExec(ctx context.Context, rawArgs json.RawMessage) (ToolResult, string) {
	var args struct {
		Script     string `json:"script"`
		Subdir     string `json:"subdir"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Script) == "" {
		return mkToolErr("script is required"), "invalid args"
	}
	workDir := t.ws.Root()
	if strings.TrimSpace(args.Subdir) != "" {
		abs, _, err := t.ws.ResolvePath(args.Subdir, false)
		if err != nil {
			return mkToolErr(err.Error()), "bad subdir"
		}
		workDir = abs
	}
	timeout := DefaultExecTimeout
	if args.TimeoutSec > 0 {
		if args.TimeoutSec > 120 {
			args.TimeoutSec = 120
		}
		timeout = time.Duration(args.TimeoutSec) * time.Second
	}
	var bin string
	var shellArgs []string
	if runtime.GOOS == "windows" {
		bin = "cmd.exe"
		shellArgs = []string{"/C", args.Script}
	} else {
		bin = "/bin/sh"
		shellArgs = []string{"-c", args.Script}
	}
	out, err := runDirectCommand(ctx, workDir, timeout, bin, shellArgs...)
	if len(out) > MaxExecOutputBytes {
		out = out[:MaxExecOutputBytes] + "\n...[output truncated]"
	}
	if err != nil {
		return ToolResult{
			Content: []ToolTextContent{{Type: "text", Text: fmt.Sprintf("shell error (%v):\n%s", err, out)}},
			IsError: true,
		}, "shell error"
	}
	return mkToolOK(out, map[string]any{"output": out}), truncateStr(args.Script, 48)
}

func (t *Toolkit) toolReportTaskResult(rawArgs json.RawMessage) (ToolResult, string) {
	var rep TaskReport
	if err := json.Unmarshal(rawArgs, &rep); err != nil || strings.TrimSpace(rep.Summary) == "" {
		return mkToolErr("summary is required"), "invalid report"
	}
	if rep.Status == "" {
		rep.Status = "completed"
	}
	rep.Summary = truncateStr(rep.Summary, 2500)
	rep.Verification = truncateStr(rep.Verification, 600)
	rep.NextSteps = truncateStr(rep.NextSteps, 600)
	if t.opts.OnTaskReport != nil {
		t.opts.OnTaskReport(rep)
	}
	return mkToolOK("Task report recorded for task "+rep.TaskID, rep), fmt.Sprintf("task=%s status=%s", rep.TaskID, rep.Status)
}

var allowlistedCommands = map[string]bool{
	"go":      true,
	"git":     true,
	"cargo":   true,
	"rustc":   true,
	"npm":     true,
	"npx":     true,
	"pnpm":    true,
	"yarn":    true,
	"node":    true,
	"tsc":     true,
	"eslint":  true,
	"vitest":  true,
	"jest":    true,
	"pytest":  true,
	"python":  true,
	"python3": true,
	"uv":      true,
	"ruff":    true,
	"mypy":    true,
	"make":    true,
	"rg":      true,
	"swift":   true,
	"mvn":     true,
	"gradle":  true,
	"dotnet":  true,
}

func validateAllowlistedCommand(cmd string, args []string) error {
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(cmd)), ".exe"))
	if strings.ContainsAny(cmd, `/\`) {
		return fmt.Errorf("command %q must be a bare executable name (no path separators)", cmd)
	}
	if !allowlistedCommands[base] {
		return fmt.Errorf("command %q is not in the scoped_exec allowlist", cmd)
	}
	// Block high-risk destructive git subcommands inside scoped_exec.
	if base == "git" && len(args) > 0 {
		sub := strings.ToLower(strings.TrimSpace(args[0]))
		switch sub {
		case "push", "reset", "clean", "checkout", "rebase", "filter-branch", "gc":
			return fmt.Errorf("git subcommand %q is blocked in scoped_exec", sub)
		}
	}
	// Block arbitrary inline interpreter execution flags in scoped_exec.
	if (base == "python" || base == "python3" || base == "node") && len(args) > 0 {
		for _, a := range args {
			if a == "-c" || a == "-e" || a == "--eval" {
				return fmt.Errorf("inline eval flag %q is blocked in scoped_exec (use scripts/tests or enable shell)", a)
			}
		}
	}
	return nil
}

func runDirectCommand(ctx context.Context, dir string, timeout time.Duration, bin string, args ...string) (string, error) {
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cCtx, bin, args...)
	cmd.Dir = dir
	cmd.Stdin = nil
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}

func quickGitSummary(ctx context.Context, root string) (branch string, dirty int) {
	out, err := runDirectCommand(ctx, root, 5*time.Second, "git", "status", "--short", "--branch")
	if err != nil {
		return "", 0
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i, ln := range lines {
		if i == 0 && strings.HasPrefix(ln, "## ") {
			b := strings.TrimPrefix(ln, "## ")
			if idx := strings.Index(b, "..."); idx >= 0 {
				b = b[:idx]
			}
			branch = strings.TrimSpace(b)
			continue
		}
		if strings.TrimSpace(ln) != "" {
			dirty++
		}
	}
	return branch, dirty
}

func detectProjectStacks(root string) []string {
	checks := []struct {
		file  string
		label string
	}{
		{"go.mod", "Go"},
		{"Cargo.toml", "Rust"},
		{"package.json", "Node/TS"},
		{"pyproject.toml", "Python"},
		{"requirements.txt", "Python"},
		{"Makefile", "Make"},
		{"pom.xml", "Maven/Java"},
		{"build.gradle", "Gradle"},
		{"Package.swift", "Swift"},
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range checks {
		if _, err := os.Stat(filepath.Join(root, c.file)); err == nil && !seen[c.label] {
			seen[c.label] = true
			out = append(out, c.label)
		}
	}
	return out
}

func runWorkspaceSearch(ctx context.Context, root, targetAbs, query string, isRegex, caseSensitive bool, glob string, maxResults int) ([]searchHit, bool, string, error) {
	if rgBin, err := exec.LookPath("rg"); err == nil {
		hits, trunc, rErr := searchWithRipgrep(ctx, rgBin, root, targetAbs, query, isRegex, caseSensitive, glob, maxResults)
		if rErr == nil {
			return hits, trunc, "rg", nil
		}
	}
	hits, trunc, err := searchPureGo(ctx, root, targetAbs, query, isRegex, caseSensitive, glob, maxResults)
	return hits, trunc, "go", err
}

func searchWithRipgrep(ctx context.Context, rgBin, root, targetAbs, query string, isRegex, caseSensitive bool, glob string, maxResults int) ([]searchHit, bool, error) {
	rgArgs := []string{"--line-number", "--no-heading", "--color=never", "--max-filesize=2M"}
	if !isRegex {
		rgArgs = append(rgArgs, "--fixed-strings")
	}
	if !caseSensitive {
		rgArgs = append(rgArgs, "--ignore-case")
	}
	if strings.TrimSpace(glob) != "" {
		rgArgs = append(rgArgs, "--glob", glob)
	}
	rgArgs = append(rgArgs, "--", query, targetAbs)

	cCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, rgBin, rgArgs...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, false, nil // rg exit 1 = no matches
		}
		return nil, false, err
	}

	var hits []searchHit
	truncated := false
	totalBytes := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 32*1024), 2*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		// Parse "path:line:text" safely (including Windows drive letters like C:\foo:12:bar).
		p, ln, txt, ok := parseRGLine(root, targetAbs, line)
		if !ok {
			continue
		}
		if len(txt) > 300 {
			txt = txt[:300] + "…"
		}
		if len(hits) >= maxResults || totalBytes+len(txt) > MaxSearchResultBytes {
			truncated = true
			break
		}
		hits = append(hits, searchHit{Path: p, Line: ln, Text: txt})
		totalBytes += len(p) + len(txt) + 12
	}
	return hits, truncated, nil
}

func parseRGLine(root, targetAbs, line string) (string, int, string, bool) {
	// If rg searched a single file, output may omit filename prefix ("12:text").
	if info, err := os.Stat(targetAbs); err == nil && !info.IsDir() {
		if idx := strings.IndexByte(line, ':'); idx > 0 {
			if ln, ok := parsePositiveInt(line[:idx]); ok {
				rel, _ := relativeSlash(root, targetAbs)
				return rel, ln, line[idx+1:], true
			}
		}
	}
	// General case: find ":<digits>:" (skip drive letter colon at index 1).
	start := 0
	if len(line) >= 2 && line[1] == ':' {
		start = 2
	}
	for i := start; i < len(line); i++ {
		if line[i] != ':' {
			continue
		}
		rest := line[i+1:]
		nextColon := strings.IndexByte(rest, ':')
		if nextColon <= 0 {
			continue
		}
		if ln, ok := parsePositiveInt(rest[:nextColon]); ok {
			rawPath := line[:i]
			if filepath.IsAbs(rawPath) {
				if rel, rErr := relativeSlash(root, rawPath); rErr == nil {
					rawPath = rel
				}
			} else {
				rawPath = filepath.ToSlash(rawPath)
			}
			return rawPath, ln, rest[nextColon+1:], true
		}
	}
	return "", 0, "", false
}

func parsePositiveInt(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, n > 0
}

func searchPureGo(ctx context.Context, root, targetAbs, query string, isRegex, caseSensitive bool, glob string, maxResults int) ([]searchHit, bool, error) {
	var re *regexp.Regexp
	var needle string
	if isRegex {
		pat := query
		if !caseSensitive {
			pat = "(?i)" + pat
		}
		var err error
		re, err = regexp.Compile(pat)
		if err != nil {
			return nil, false, fmt.Errorf("invalid regex: %w", err)
		}
	} else {
		needle = query
		if !caseSensitive {
			needle = strings.ToLower(needle)
		}
	}

	var files []string
	info, err := os.Stat(targetAbs)
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		files = []string{targetAbs}
	} else {
		_ = filepath.WalkDir(targetAbs, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || ctx.Err() != nil {
				return nil
			}
			if d.IsDir() {
				if p != targetAbs && DefaultIgnoredDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if glob != "" {
				matched, _ := filepath.Match(glob, d.Name())
				if !matched {
					return nil
				}
			}
			files = append(files, p)
			return nil
		})
		sort.Strings(files)
	}

	var hits []searchHit
	truncated := false
	totalBytes := 0
	for _, f := range files {
		if ctx.Err() != nil {
			break
		}
		fi, sErr := os.Stat(f)
		if sErr != nil || fi.Size() > 2*1024*1024 {
			continue
		}
		raw, rErr := os.ReadFile(f)
		if rErr != nil || isLikelyBinary(raw) {
			continue
		}
		rel, rErr := relativeSlash(root, f)
		if rErr != nil {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		for idx, ln := range lines {
			matched := false
			if re != nil {
				matched = re.MatchString(ln)
			} else if caseSensitive {
				matched = strings.Contains(ln, needle)
			} else {
				matched = strings.Contains(strings.ToLower(ln), needle)
			}
			if !matched {
				continue
			}
			txt := ln
			if len(txt) > 300 {
				txt = txt[:300] + "…"
			}
			if len(hits) >= maxResults || totalBytes+len(txt) > MaxSearchResultBytes {
				truncated = true
				return hits, truncated, nil
			}
			hits = append(hits, searchHit{Path: rel, Line: idx + 1, Text: txt})
			totalBytes += len(rel) + len(txt) + 12
		}
	}
	return hits, truncated, nil
}

func truncateStr(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return s[:maxLen]
	}
	return s[:maxLen-1] + "…"
}

func ternaryStr(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}
