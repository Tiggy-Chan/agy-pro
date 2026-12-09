package webagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	GeminiAppURL     = "https://gemini.google.com/app"
	GeminiDevModeURL = "https://gemini.google.com/devmode"
)

// DelegateRequest defines a task dispatched from agy / Antigravity Desktop / CLI to Gemini Web.
type DelegateRequest struct {
	Prompt          string   `json:"prompt"`
	Workspace       string   `json:"workspace,omitempty"`
	Account         string   `json:"account,omitempty"`     // Optional email substring or "u:1"; empty auto-picks best available Pro account
	Mode            string   `json:"mode,omitempty"`        // "auto" | "devmode" | "chat" | "bridge"
	Model           string   `json:"model,omitempty"`       // "pro" | "thinking" | "fast" | ""
	ReadOnly        bool     `json:"read_only,omitempty"`
	ToolBridge      *bool    `json:"tool_bridge,omitempty"` // default true when running on standard gemini.google.com/app
	MaxBridgeRounds int      `json:"max_bridge_rounds,omitempty"`
	AttachFiles     []string `json:"attach_files,omitempty"`
	CDPURL          string   `json:"cdp_url,omitempty"`
	Wait            bool     `json:"wait,omitempty"`
	TimeoutSec      int      `json:"timeout_sec,omitempty"`
}

// Orchestrator coordinates zero-token-wait background and synchronous task delegation
// between agy / Antigravity Desktop and Gemini Web over local Chrome CDP (headless or visible),
// with automatic multi-account selection and rate-limit failover.
type Orchestrator struct {
	store *Store

	mu      sync.Mutex
	running map[string]context.CancelFunc
}

func NewOrchestrator(store *Store) *Orchestrator {
	if store == nil {
		store = NewStore("")
	}
	return &Orchestrator{
		store:   store,
		running: map[string]context.CancelFunc{},
	}
}

// Start creates a task record, selects the best available Gemini Web account (or explicit one),
// launches execution (synchronously when req.Wait is true, or asynchronously in background), and returns the task.
func (o *Orchestrator) Start(ctx context.Context, req DelegateRequest) (*DelegateTask, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("prompt is required")
	}

	wsDir := strings.TrimSpace(req.Workspace)
	if wsDir == "" {
		wsDir, _ = os.Getwd()
	}
	ws, err := NewWorkspace(wsDir)
	if err != nil {
		return nil, err
	}

	liveGW, _ := o.store.LoadLiveGateway()
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case "", "auto":
		if liveGW != nil && liveGW.PublicMCPURL != "" {
			mode = "devmode"
		} else {
			mode = "bridge"
		}
	case "devmode", "chat", "bridge":
	default:
		return nil, fmt.Errorf("invalid mode %q (expected auto, devmode, bridge, or chat)", req.Mode)
	}

	toolBridge := mode == "bridge"
	if req.ToolBridge != nil {
		toolBridge = *req.ToolBridge
	}
	if mode == "devmode" {
		toolBridge = false
	}
	maxRounds := req.MaxBridgeRounds
	if maxRounds <= 0 {
		maxRounds = 10
	}
	if maxRounds > 20 {
		maxRounds = 20
	}

	timeout := DefaultDelegateTimeout
	if req.TimeoutSec > 0 {
		if req.TimeoutSec > 1800 {
			req.TimeoutSec = 1800
		}
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}

	now := nowUnix()
	st := o.store.LoadState()
	chosenEmail, chosenSlot := resolveRequestedWebAccount(st, req.Account, now)

	taskID := "web-" + uuid.NewString()[:8]
	task := &DelegateTask{
		ID:         taskID,
		Account:    chosenEmail,
		AuthUser:   chosenSlot,
		Mode:       mode,
		Model:      normalizeModelAlias(req.Model),
		Prompt:     truncateStr(req.Prompt, 1200),
		Workspace:  ws.Root(),
		ReadOnly:   req.ReadOnly,
		ToolBridge: toolBridge,
		Status:     TaskRunning,
		StartedAt:  now,
		UpdatedAt:  now,
	}
	_ = o.store.UpsertTask(task)

	runCtx, cancel := context.WithTimeout(context.Background(), timeout)
	o.mu.Lock()
	o.running[taskID] = cancel
	o.mu.Unlock()

	execFn := func() *DelegateTask {
		defer func() {
			cancel()
			o.mu.Lock()
			delete(o.running, taskID)
			o.mu.Unlock()
		}()
		return o.executeTaskWithFailover(runCtx, task, req, ws, liveGW, maxRounds)
	}

	if req.Wait {
		stopLink := context.AfterFunc(ctx, cancel)
		defer stopLink()
		return execFn(), nil
	}

	go execFn()
	return task, nil
}

// Cancel stops an in-flight background delegated task.
func (o *Orchestrator) Cancel(taskID string) bool {
	o.mu.Lock()
	cancel, ok := o.running[taskID]
	o.mu.Unlock()
	if !ok {
		return false
	}
	cancel()
	if t := o.store.FindTask(taskID); t != nil && (t.Status == TaskRunning || t.Status == TaskQueued) {
		t.Status = TaskCancelled
		t.FinishedAt = nowUnix()
		t.UpdatedAt = t.FinishedAt
		_ = o.store.UpsertTask(t)
	}
	return true
}

func resolveRequestedWebAccount(st *WebState, reqAccount string, now float64) (email string, slot int) {
	if st == nil {
		return "", 0
	}
	q := strings.ToLower(strings.TrimSpace(reqAccount))
	if q != "" {
		if strings.HasPrefix(q, "u:") {
			if n, err := strconv.Atoi(strings.TrimPrefix(q, "u:")); err == nil && n >= 0 {
				for _, a := range st.Accounts {
					if a != nil && a.AuthUser == n {
						return a.Account, a.AuthUser
					}
				}
				return "", n
			}
		}
		for _, a := range st.Accounts {
			if a != nil && (strings.EqualFold(a.Account, q) || strings.Contains(strings.ToLower(a.Account), q)) {
				return a.Account, a.AuthUser
			}
		}
	}
	if best := PickBestAccountFrom(st.Accounts, st.ActiveAccount, st.Strategy, now); best != nil {
		return best.Account, best.AuthUser
	}
	if len(st.Accounts) > 0 && st.Accounts[0] != nil {
		return st.Accounts[0].Account, st.Accounts[0].AuthUser
	}
	return "", 0
}

func (o *Orchestrator) executeTaskWithFailover(
	ctx context.Context,
	task *DelegateTask,
	req DelegateRequest,
	ws *Workspace,
	liveGW *GatewayInfo,
	maxRounds int,
) *DelegateTask {
	// Ensure CDP silently (reuses open browser or launches detached --headless=new using saved profile).
	cdpURL, _, err := EnsureCDP(ctx, o.store, req.CDPURL)
	if err != nil {
		reason := err.Error()
		if errors.Is(err, ErrWebLoginRequired) {
			reason = "Not signed into Gemini Web yet. Run `agy-pro web login` once to sign in, after which agy-pro runs silently in the background."
		}
		task.Status = TaskNeedsHuman
		task.Error = err.Error()
		task.NeedsHumanReason = reason
		task.FinishedAt = nowUnix()
		task.UpdatedAt = task.FinishedAt
		_ = o.store.UpsertTask(task)
		return task
	}

	// Attempt execution on chosen account; if a rate-limit banner is hit before any local file write,
	// automatically mark cooldown and fail over once to the next available Gemini Web Pro account.
	maxAttempts := 2
	if strings.TrimSpace(req.Account) != "" {
		maxAttempts = 1 // honor explicit account pinning
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		limited, mutated := o.executeOnce(ctx, task, req, ws, liveGW, cdpURL, maxRounds)
		if !limited || mutated || attempt+1 >= maxAttempts {
			return task
		}
		st := o.store.LoadState()
		fallback := PickNextFallbackAccount(st.Accounts, task.Account, task.AuthUser, nowUnix())
		if fallback == nil {
			return task
		}
		prevLabel := task.Account
		if prevLabel == "" {
			prevLabel = fmt.Sprintf("u:%d", task.AuthUser)
		}
		task.FailoverFrom = prevLabel
		task.Account = fallback.Account
		task.AuthUser = fallback.AuthUser
		task.Status = TaskRunning
		task.Error = ""
		task.QuotaNote = fmt.Sprintf("Switched from %s (rate-limited) -> %s", prevLabel, fallback.Account)
		task.UpdatedAt = nowUnix()
		_ = o.store.UpsertTask(task)
	}
	return task
}

func (o *Orchestrator) executeOnce(
	ctx context.Context,
	task *DelegateTask,
	req DelegateRequest,
	ws *Workspace,
	liveGW *GatewayInfo,
	cdpURL string,
	maxRounds int,
) (rateLimited bool, mutatedWorkspace bool) {
	fail := func(status TaskStatus, errMsg, humanReason string) {
		task.Status = status
		task.Error = errMsg
		task.NeedsHumanReason = humanReason
		task.FinishedAt = nowUnix()
		task.UpdatedAt = task.FinishedAt
		_ = o.store.UpsertTask(task)
	}

	targetURL := GeminiAppURLFor(task.AuthUser)
	urlMatch := func(u string) bool {
		lu := strings.ToLower(u)
		if !strings.Contains(lu, "gemini.google.com") || strings.Contains(lu, "/usage") || strings.Contains(lu, "/devmode") {
			return false
		}
		if task.AuthUser > 0 {
			return strings.Contains(lu, fmt.Sprintf("/u/%d/", task.AuthUser))
		}
		return !strings.Contains(lu, "/u/") || strings.Contains(lu, "/u/0/")
	}
	if task.Mode == "devmode" {
		targetURL = GeminiDevModeURLFor(task.AuthUser)
		urlMatch = func(u string) bool {
			lu := strings.ToLower(u)
			if !strings.Contains(lu, "gemini.google.com") || !strings.Contains(lu, "/devmode") {
				return false
			}
			if task.AuthUser > 0 {
				return strings.Contains(lu, fmt.Sprintf("/u/%d/", task.AuthUser))
			}
			return !strings.Contains(lu, "/u/") || strings.Contains(lu, "/u/0/")
		}
		if liveGW != nil {
			if liveGW.Workspace != ws.Root() {
				_, _ = RequestWorkspaceSwitch(ctx, o.store, ws.Root())
			}
			_ = RegisterRemoteGatewayTask(ctx, liveGW, task.ID)
		}
	}

	target, created, err := FindOrOpenTarget(ctx, cdpURL, urlMatch, targetURL)
	if err != nil {
		fail(TaskFailed, err.Error(), "")
		return false, false
	}
	ActivateCDPTarget(ctx, cdpURL, target.ID)

	sess, err := DialCDP(ctx, target.WebSocketDebuggerURL)
	if err != nil {
		fail(TaskFailed, err.Error(), "")
		return false, false
	}
	defer sess.Close()
	_, _ = sess.Call(ctx, "Page.enable", nil)
	if !created && task.AuthUser > 0 && !strings.Contains(strings.ToLower(target.URL), fmt.Sprintf("/u/%d/", task.AuthUser)) {
		_ = sess.Navigate(ctx, targetURL)
	}

	readyState, err := waitForGeminiReady(ctx, sess, 20*time.Second)
	if err != nil {
		fail(TaskFailed, err.Error(), "")
		return false, false
	}
	if readyState.NeedsHuman {
		fail(TaskNeedsHuman, "human action required on Gemini Web", readyState.Reason)
		return false, false
	}

	if task.Model != "" {
		_ = selectGeminiWebModel(ctx, sess, task.Model)
	}

	var tk *Toolkit
	if task.ToolBridge {
		tk = NewToolkit(ws, o.store, ToolExecOptions{
			ReadOnly:    task.ReadOnly,
			SourceLabel: "bridge",
		})
	}
	initialPrompt := buildDelegatedPrompt(task, req, ws, tk)

	prevCount := readGeminiResponseCount(ctx, sess)
	if err := submitGeminiPrompt(ctx, sess, initialPrompt); err != nil {
		fail(TaskNeedsHuman, err.Error(),
			"Could not locate or submit the Gemini Web prompt input box. Run `agy-pro web login` to verify the Gemini Web session.")
		return false, false
	}

	if task.Mode == "devmode" {
		reply, report, banner, waitErr := waitForDevModeCompletion(ctx, sess, liveGW, task.ID, prevCount)
		o.recordPassiveBanner(banner, task)
		if banner != "" && report == nil && strings.TrimSpace(reply) == "" {
			return true, false
		}
		if waitErr != nil {
			if errors.Is(waitErr, context.Canceled) {
				fail(TaskCancelled, "cancelled", "")
			} else {
				fail(TaskFailed, waitErr.Error(), "")
			}
			return banner != "", false
		}
		if report == nil {
			report = ParseFinalReport(reply, task.ID)
		}
		task.Report = report
		task.FilesChanged = report.FilesChanged
		task.ReplyExcerpt = truncateStr(reply, MaxReportBytes)
		task.Status = TaskCompleted
		if strings.EqualFold(report.Status, "needs_human") {
			task.Status = TaskNeedsHuman
			task.NeedsHumanReason = report.Summary
		}
		task.FinishedAt = nowUnix()
		task.UpdatedAt = task.FinishedAt
		_ = o.store.UpsertTask(task)
		return false, len(task.FilesChanged) > 0
	}

	var lastReply string
	changedSet := map[string]bool{}
	for round := 1; round <= maxRounds; round++ {
		task.BridgeRounds = round
		task.UpdatedAt = nowUnix()
		_ = o.store.UpsertTask(task)

		reply, banner, waitErr := waitForGeminiReply(ctx, sess, prevCount)
		o.recordPassiveBanner(banner, task)
		if banner != "" && round == 1 && len(changedSet) == 0 && (waitErr != nil || looksLikeEmptyLimitReply(reply)) {
			return true, false
		}
		if waitErr != nil {
			if errors.Is(waitErr, context.Canceled) {
				fail(TaskCancelled, "cancelled", "")
			} else {
				fail(TaskFailed, waitErr.Error(), "")
			}
			return banner != "", len(changedSet) > 0
		}
		lastReply = reply

		if !task.ToolBridge || tk == nil {
			break
		}

		if finalRep, ok := extractExplicitFinalReport(reply, task.ID); ok {
			task.Report = finalRep
			task.FilesChanged = mergeUniqueStrings(mapKeys(changedSet), finalRep.FilesChanged)
			task.ReplyExcerpt = truncateStr(reply, MaxReportBytes)
			task.Status = TaskCompleted
			task.FinishedAt = nowUnix()
			task.UpdatedAt = task.FinishedAt
			_ = o.store.UpsertTask(task)
			return false, len(changedSet) > 0
		}

		calls := ParseBridgeToolCalls(reply)
		if len(calls) == 0 {
			break
		}

		var resultBuf strings.Builder
		fmt.Fprintf(&resultBuf, "[agy-pro local tool results — round %d/%d]\n", round, maxRounds)
		for idx, c := range calls {
			res, unknown := tk.Call(ctx, c.Tool, c.Args)
			task.ToolCalls++
			if unknown {
				res = mkToolErr("unknown tool: " + c.Tool)
			}
			if c.Tool == "safe_patch" && !res.IsError {
				if pr, ok := res.StructuredContent.(*PatchResult); ok {
					for _, f := range pr.FilesChanged {
						changedSet[f] = true
					}
				}
			}
			outTxt := ""
			if len(res.Content) > 0 {
				outTxt = res.Content[0].Text
			}
			fmt.Fprintf(&resultBuf, "\n### Call %d: %s (error=%v)\n%s\n", idx+1, c.Tool, res.IsError, truncateStr(outTxt, 12000))
		}
		if round == maxRounds-1 {
			resultBuf.WriteString("\n[Notice: final round reached. Please finish now and emit your ```agy-final JSON summary block.]\n")
		} else {
			resultBuf.WriteString("\nContinue working using ```agy-tool blocks, or emit ```agy-final JSON when finished.")
		}

		prevCount = readGeminiResponseCount(ctx, sess)
		if err := submitGeminiPrompt(ctx, sess, resultBuf.String()); err != nil {
			fail(TaskFailed, "failed to send tool results back to Gemini Web: "+err.Error(), "")
			return false, len(changedSet) > 0
		}
	}

	rep := ParseFinalReport(lastReply, task.ID)
	task.Report = rep
	task.FilesChanged = mergeUniqueStrings(mapKeys(changedSet), rep.FilesChanged)
	task.ReplyExcerpt = truncateStr(lastReply, MaxReportBytes)
	task.Status = TaskCompleted
	task.FinishedAt = nowUnix()
	task.UpdatedAt = task.FinishedAt
	_ = o.store.UpsertTask(task)
	return false, len(changedSet) > 0
}

func looksLikeEmptyLimitReply(reply string) bool {
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return true
	}
	return len(trimmed) < 180 && ParseLimitBanner(trimmed) != ""
}

func (o *Orchestrator) recordPassiveBanner(banner string, task *DelegateTask) {
	if banner == "" {
		return
	}
	task.QuotaNote = banner
	_, resetAt := extractResetInfo(banner, nowUnix())
	cooldown := DefaultWebCooldownSec
	if resetAt > nowUnix()+60 {
		cooldown = resetAt - nowUnix()
	}
	_ = o.store.MarkAccountLimited(task.Account, task.AuthUser, banner, cooldown)
}

// BridgeToolCall represents one structured local tool call emitted by Gemini Web in bridge mode.
type BridgeToolCall struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args"`
}

var (
	agyToolFenceRe  = regexp.MustCompile("(?s)```agy-tool\\s*\\n(.*?)\\n```")
	agyFinalFenceRe = regexp.MustCompile("(?s)```agy-final\\s*\\n(.*?)\\n```")
)

// ParseBridgeToolCalls extracts ```agy-tool JSON blocks from a Gemini Web response.
func ParseBridgeToolCalls(reply string) []BridgeToolCall {
	matches := agyToolFenceRe.FindAllStringSubmatch(reply, -1)
	if len(matches) == 0 {
		return nil
	}
	var out []BridgeToolCall
	for _, m := range matches {
		body := strings.TrimSpace(m[1])
		if body == "" {
			continue
		}
		if strings.HasPrefix(body, "[") {
			var arr []BridgeToolCall
			if json.Unmarshal([]byte(body), &arr) == nil {
				for _, c := range arr {
					if strings.TrimSpace(c.Tool) != "" {
						if len(c.Args) == 0 {
							c.Args = json.RawMessage("{}")
						}
						out = append(out, c)
					}
				}
			}
			continue
		}
		var single BridgeToolCall
		if json.Unmarshal([]byte(body), &single) == nil && strings.TrimSpace(single.Tool) != "" {
			if len(single.Args) == 0 {
				single.Args = json.RawMessage("{}")
			}
			out = append(out, single)
		}
	}
	return out
}

func extractExplicitFinalReport(reply, taskID string) (*TaskReport, bool) {
	m := agyFinalFenceRe.FindStringSubmatch(reply)
	if len(m) < 2 {
		return nil, false
	}
	var rep TaskReport
	if err := json.Unmarshal([]byte(strings.TrimSpace(m[1])), &rep); err != nil {
		return nil, false
	}
	if rep.TaskID == "" {
		rep.TaskID = taskID
	}
	if rep.Status == "" {
		rep.Status = "completed"
	}
	if strings.TrimSpace(rep.Summary) == "" {
		rep.Summary = truncateStr(reply, 2500)
	}
	return &rep, true
}

// ParseFinalReport builds a compact TaskReport from either an explicit ```agy-final block or raw prose.
func ParseFinalReport(reply, taskID string) *TaskReport {
	if rep, ok := extractExplicitFinalReport(reply, taskID); ok {
		return rep
	}
	return &TaskReport{
		TaskID:  taskID,
		Status:  "completed",
		Summary: truncateStr(strings.TrimSpace(reply), 2800),
	}
}

func buildDelegatedPrompt(task *DelegateTask, req DelegateRequest, ws *Workspace, tk *Toolkit) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[agy-pro Delegated Task · id=%s]\n", task.ID)
	fmt.Fprintf(&sb, "Workspace: %s\n", ws.Root())
	if task.ReadOnly {
		sb.WriteString("Constraint: READ-ONLY reconnaissance/analysis only. Do NOT modify files.\n")
	}

	if task.Mode == "devmode" {
		sb.WriteString("Use the connected agy-pro MCP workspace tools (workspace_snapshot, code_outline, code_search, batch_read, git_diff, safe_patch, scoped_exec, rollback_last) to inspect and complete the task.\n")
		fmt.Fprintf(&sb, "When finished, call `report_task_result` with task_id=%q and a concise summary (files_changed, verification, next_steps).\n", task.ID)
	} else if task.ToolBridge && tk != nil {
		sb.WriteString("You have access to the user's local workspace via agy-pro Tool-Bridge.\n")
		sb.WriteString("To call one or more local tools, reply ONLY with ```agy-tool fenced JSON blocks like:\n")
		sb.WriteString("```agy-tool\n{\"tool\":\"code_search\",\"args\":{\"query\":\"foo\"}}\n```\n")
		var names []string
		for _, d := range tk.Definitions() {
			if n, ok := d["name"].(string); ok {
				names = append(names, n)
			}
		}
		fmt.Fprintf(&sb, "Available tools: %s\n", strings.Join(names, ", "))
		sb.WriteString("When you have completed the task, respond with:\n```agy-final\n{\"status\":\"completed\",\"summary\":\"...\",\"files_changed\":[],\"verification\":\"...\"}\n```\n")
	}

	if files, trunc, err := ws.WalkFiles(".", 3, 80); err == nil && len(files) > 0 {
		fmt.Fprintf(&sb, "\nWorkspace files (%d%s): %s\n", len(files), ternaryStr(trunc, "+", ""), strings.Join(files, ", "))
	}
	for _, f := range req.AttachFiles {
		abs, rel, err := ws.ResolvePath(f, false)
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(abs)
		if err != nil || isLikelyBinary(raw) {
			continue
		}
		fmt.Fprintf(&sb, "\n--- Attached file: %s ---\n%s\n", rel, truncateStr(string(raw), 16000))
	}

	sb.WriteString("\n--- Task Request ---\n")
	sb.WriteString(strings.TrimSpace(req.Prompt))
	sb.WriteString("\n")
	return sb.String()
}

type geminiPageCheck struct {
	URL        string `json:"url"`
	HasEditor  bool   `json:"has_editor"`
	NeedsHuman bool   `json:"needs_human"`
	Reason     string `json:"reason"`
}

func waitForGeminiReady(ctx context.Context, sess *CDPSession, timeout time.Duration) (geminiPageCheck, error) {
	deadline := time.Now().Add(timeout)
	const jsCheck = `(function() {
		const url = (location.href || "").toLowerCase();
		const body = (document.body ? document.body.innerText : "");
		const editor = document.querySelector('rich-textarea [contenteditable="true"], div.ql-editor[contenteditable="true"], textarea[aria-label], div[role="textbox"][contenteditable="true"]');
		return {
			url,
			has_editor: !!editor,
			body_sample: body.slice(0, 1200)
		};
	})()`

	for time.Now().Before(deadline) {
		var raw struct {
			URL        string `json:"url"`
			HasEditor  bool   `json:"has_editor"`
			BodySample string `json:"body_sample"`
		}
		if err := sess.EvalJSON(ctx, jsCheck, &raw); err == nil {
			if isHumanGateURL(raw.URL) || isHumanGateText(raw.BodySample) {
				return geminiPageCheck{
					URL:        raw.URL,
					NeedsHuman: true,
					Reason:     "Gemini Web requires sign-in or verification (`agy-pro web login`).",
				}, nil
			}
			if raw.HasEditor {
				return geminiPageCheck{URL: raw.URL, HasEditor: true}, nil
			}
		}
		select {
		case <-ctx.Done():
			return geminiPageCheck{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return geminiPageCheck{
		NeedsHuman: true,
		Reason:     "Timed out waiting for Gemini Web prompt editor. Run `agy-pro web login` to verify your Google session.",
	}, nil
}

func selectGeminiWebModel(ctx context.Context, sess *CDPSession, modelAlias string) error {
	var keywords []string
	switch modelAlias {
	case "pro":
		keywords = []string{"pro", "2.5 pro", "3 pro", "advanced"}
	case "thinking":
		keywords = []string{"thinking", "deep think", "reasoning"}
	case "fast":
		keywords = []string{"fast", "flash"}
	default:
		return nil
	}
	kwJSON, _ := json.Marshal(keywords)
	js := fmt.Sprintf(`(async function() {
		const kws = %s;
		const picker = document.querySelector('button[data-test-id*="model"], button[aria-label*="model" i], button[aria-label*="模式"], bard-mode-switcher button');
		if (!picker) return false;
		const curText = (picker.innerText || picker.getAttribute("aria-label") || "").toLowerCase();
		if (kws.some(k => curText.includes(k))) return true;
		picker.click();
		await new Promise(r => setTimeout(r, 400));
		const items = Array.from(document.querySelectorAll('[role="menuitem"], [role="option"], button.mat-mdc-menu-item'));
		for (const item of items) {
			const txt = (item.innerText || "").toLowerCase();
			if (kws.some(k => txt.includes(k))) {
				item.click();
				await new Promise(r => setTimeout(r, 300));
				return true;
			}
		}
		document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
		return false;
	})()`, string(kwJSON))
	var ok bool
	return sess.EvalJSON(ctx, js, &ok)
}

func submitGeminiPrompt(ctx context.Context, sess *CDPSession, prompt string) error {
	const jsFocus = `(function() {
		const el = document.querySelector('rich-textarea [contenteditable="true"], div.ql-editor[contenteditable="true"], div[role="textbox"][contenteditable="true"], textarea');
		if (!el) return false;
		el.focus();
		if (el.tagName === "TEXTAREA") {
			el.value = "";
		} else {
			try {
				const sel = window.getSelection();
				const range = document.createRange();
				range.selectNodeContents(el);
				sel.removeAllRanges();
				sel.addRange(range);
				document.execCommand("delete", false, null);
			} catch (_) {}
			if ((el.textContent || "").trim() !== "") {
				el.textContent = "";
			}
		}
		return true;
	})()`
	var focused bool
	if err := sess.EvalJSON(ctx, jsFocus, &focused); err != nil {
		return fmt.Errorf("focus prompt editor: %w", err)
	}
	if !focused {
		return errors.New("prompt editor element not found")
	}
	if err := sess.InsertText(ctx, prompt); err != nil {
		return fmt.Errorf("insert prompt text: %w", err)
	}
	time.Sleep(250 * time.Millisecond)

	const jsClickSend = `(function() {
		const btns = Array.from(document.querySelectorAll('button[aria-label*="Send" i], button[aria-label*="发送"], button.send-button, button[mattooltip*="Send" i]'));
		for (const b of btns) {
			if (!b.disabled && b.offsetParent !== null) {
				b.click();
				return true;
			}
		}
		return false;
	})()`
	var clicked bool
	if err := sess.EvalJSON(ctx, jsClickSend, &clicked); err == nil && clicked {
		return nil
	}
	return sess.DispatchEnter(ctx)
}

type geminiReplyState struct {
	Count      int    `json:"count"`
	LastText   string `json:"last_text"`
	Generating bool   `json:"generating"`
	BodySample string `json:"body_sample"`
}

const jsReadGeminiReplies = `(function() {
	const nodes = document.querySelectorAll('model-response, message-content, .model-response-text, [data-response-id], .response-container-content');
	let lastText = "";
	if (nodes.length > 0) {
		lastText = (nodes[nodes.length - 1].innerText || "").trim();
	}
	const stopBtn = document.querySelector('button[aria-label*="Stop" i], button[aria-label*="停止"], .stop-icon');
	const generating = !!(stopBtn && stopBtn.offsetParent !== null);
	const body_sample = (document.body ? document.body.innerText : "").slice(-2000);
	return { count: nodes.length, last_text: lastText, generating, body_sample };
})()`

func readGeminiResponseCount(ctx context.Context, sess *CDPSession) int {
	var st geminiReplyState
	if err := sess.EvalJSON(ctx, jsReadGeminiReplies, &st); err != nil {
		return 0
	}
	return st.Count
}

func waitForGeminiReply(ctx context.Context, sess *CDPSession, prevCount int) (reply string, banner string, err error) {
	var lastSeen string
	stableTicks := 0
	startedReply := false

	ticker := time.NewTicker(900 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return lastSeen, banner, ctx.Err()
		case <-ticker.C:
			var st geminiReplyState
			if e := sess.EvalJSON(ctx, jsReadGeminiReplies, &st); e != nil {
				continue
			}
			if b := ParseLimitBanner(st.BodySample); b != "" {
				banner = b
			}
			if st.Count > prevCount || (st.LastText != "" && st.LastText != lastSeen) {
				startedReply = true
			}
			if !startedReply {
				continue
			}
			if st.Generating {
				lastSeen = st.LastText
				stableTicks = 0
				continue
			}
			if st.LastText != "" && st.LastText == lastSeen {
				stableTicks++
				if stableTicks >= 3 {
					return st.LastText, banner, nil
				}
			} else {
				lastSeen = st.LastText
				stableTicks = 0
			}
		}
	}
}

func waitForDevModeCompletion(ctx context.Context, sess *CDPSession, liveGW *GatewayInfo, taskID string, prevCount int) (reply string, rep *TaskReport, banner string, err error) {
	var lastSeen string
	stableTicks := 0
	startedReply := false

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return lastSeen, nil, banner, ctx.Err()
		case <-ticker.C:
			if liveGW != nil {
				if r, ready := PollRemoteGatewayTask(ctx, liveGW, taskID); ready {
					return r.Summary, r, banner, nil
				}
			}
			var st geminiReplyState
			if e := sess.EvalJSON(ctx, jsReadGeminiReplies, &st); e != nil {
				continue
			}
			if b := ParseLimitBanner(st.BodySample); b != "" {
				banner = b
			}
			if st.Count > prevCount || (st.LastText != "" && st.LastText != lastSeen) {
				startedReply = true
			}
			if !startedReply {
				continue
			}
			if st.Generating {
				lastSeen = st.LastText
				stableTicks = 0
				continue
			}
			if st.LastText != "" && st.LastText == lastSeen {
				stableTicks++
				if stableTicks >= 4 {
					if liveGW != nil {
						if r, ready := PollRemoteGatewayTask(ctx, liveGW, taskID); ready {
							return r.Summary, r, banner, nil
						}
					}
					return st.LastText, nil, banner, nil
				}
			} else {
				lastSeen = st.LastText
				stableTicks = 0
			}
		}
	}
}

func normalizeModelAlias(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "pro", "2.5-pro", "3-pro", "gemini-pro", "advanced":
		return "pro"
	case "thinking", "think", "deep-think", "reasoning":
		return "thinking"
	case "fast", "flash", "lite":
		return "fast"
	default:
		return strings.ToLower(strings.TrimSpace(s))
	}
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func mergeUniqueStrings(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			s = strings.TrimSpace(s)
			if s == "" || seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
