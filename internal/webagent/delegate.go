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
	"testing"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/runner"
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

// StartNative executes a native Gemini Web capability request either synchronously (when wait=true)
// or asynchronously in the background (when wait=false) so long-running tasks like Deep Research,
// Veo video, Lyria music, or large video analysis can be polled via `web_agent_status` and
// cancelled via `web_agent_cancel` without hitting MCP client per-call timeouts.
func (o *Orchestrator) StartNative(ctx context.Context, req NativeRequest) (*NativeResult, *DelegateTask, error) {
	wait := true
	if req.Wait != nil {
		wait = *req.Wait
	}
	if wait {
		res, err := RunNative(ctx, o.store, req)
		var task *DelegateTask
		if res != nil {
			task = o.store.FindTask(res.TaskID)
		}
		return res, task, err
	}

	// Pre-validate synchronous inputs (prompt, files, sensitive path guard, Gem URL, continue_task) before spawning background goroutine.
	if err := validateNativeRequest(o.store, req); err != nil {
		return nil, nil, err
	}

	taskID := newNativeTaskID()
	req.TaskID = taskID
	tool := NormalizeNativeTool(string(req.Tool))
	mode := "native"
	if tool != "" {
		mode = "native:" + string(tool)
	}
	st := o.store.LoadState()
	now := nowUnix()
	acctEmail, authUser := resolveNativeAccount(o.store, st, req, now)

	task := &DelegateTask{
		ID:        taskID,
		Account:   acctEmail,
		AuthUser:  authUser,
		Mode:      mode,
		Model:     normalizeModelAlias(req.Model),
		Prompt:    truncateStr(strings.TrimSpace(req.Prompt), 1200),
		Status:    TaskRunning,
		StartedAt: now,
		UpdatedAt: now,
	}
	_ = o.store.UpsertTask(task)

	timeout := defaultNativeTimeout(tool, req.Timeout)
	runCtx, cancel := context.WithTimeout(context.Background(), timeout)
	o.mu.Lock()
	o.running[taskID] = cancel
	o.mu.Unlock()

	go func() {
		defer func() {
			cancel()
			o.mu.Lock()
			delete(o.running, taskID)
			o.mu.Unlock()
		}()
		res, err := RunNative(runCtx, o.store, req)
		if res == nil && err != nil {
			// RunNative returned early before recordNativeTask (e.g. ErrWebLoginRequired or CDP failure).
			// Never leave the pre-created async task stuck in TaskRunning forever.
			if cur := o.store.FindTask(taskID); cur != nil && cur.Status == TaskCancelled {
				return
			}
			nowDone := nowUnix()
			updated := *task
			updated.Error = err.Error()
			updated.FinishedAt = nowDone
			updated.UpdatedAt = nowDone
			switch {
			case errors.Is(err, ErrWebLoginRequired):
				updated.Status = TaskNeedsHuman
				updated.NeedsHumanReason = "Not signed into Gemini Web yet. Run `agy-pro web login` once to sign in, after which agy-pro runs silently in the background."
			case errors.Is(err, context.Canceled):
				updated.Status = TaskCancelled
			default:
				updated.Status = TaskFailed
			}
			_ = o.store.UpsertTask(&updated)
			notifyAsyncWebTask(&updated)
			return
		}
		if finalTask := o.store.FindTask(taskID); finalTask != nil && finalTask.Status != TaskCancelled {
			notifyAsyncWebTask(finalTask)
		}
	}()

	return nil, task, nil
}

// FormatTaskArtifactBadges returns a compact summary of generated artifacts (videos, audio, images,
// canvas, saved files, sources, or tool-bridge calls) for CLI and TUI task tables.
func FormatTaskArtifactBadges(t *DelegateTask) string {
	if t == nil {
		return "-"
	}
	var parts []string
	if len(t.SavedVideos) > 0 {
		parts = append(parts, fmt.Sprintf("vid:%d", len(t.SavedVideos)))
	}
	if len(t.SavedAudio) > 0 {
		parts = append(parts, fmt.Sprintf("aud:%d", len(t.SavedAudio)))
	}
	if len(t.SavedImages) > 0 {
		parts = append(parts, fmt.Sprintf("img:%d", len(t.SavedImages)))
	}
	if t.CanvasTitle != "" {
		parts = append(parts, "canvas")
	}
	if len(t.Sources) > 0 {
		parts = append(parts, fmt.Sprintf("src:%d", len(t.Sources)))
	}
	if t.SavedTo != "" {
		parts = append(parts, "saved")
	}
	if len(parts) > 0 {
		return strings.Join(parts, " ")
	}
	if t.ToolCalls > 0 {
		return fmt.Sprintf("tools:%d", t.ToolCalls)
	}
	if strings.HasPrefix(t.Mode, "native:") {
		return strings.TrimPrefix(t.Mode, "native:")
	}
	if t.Mode != "" {
		return t.Mode
	}
	return "-"
}

func notifyAsyncWebTask(t *DelegateTask) {
	if t == nil || testing.Testing() || os.Getenv("AGY_PRO_NO_NOTIFY") == "1" {
		return
	}
	n := runner.NewNotifier(true, 0)
	label := t.Mode
	if label == "" {
		label = "web"
	}
	switch t.Status {
	case TaskCompleted:
		detail := FormatTaskArtifactBadges(t)
		if t.CanvasTitle != "" {
			detail = t.CanvasTitle
		} else if t.SavedTo != "" {
			detail = t.SavedTo
		}
		n.NotifyInfo(i18n.T("notify.web_done_title"), fmt.Sprintf("✦ %s [%s] · %s", t.ID, label, detail))
	case TaskNeedsHuman:
		n.NotifyInfo(i18n.T("notify.web_human_title"), fmt.Sprintf("⏸ %s [%s] · %s", t.ID, label, truncateStr(t.NeedsHumanReason, 100)))
	case TaskFailed:
		n.NotifyInfo(i18n.T("notify.web_fail_title"), fmt.Sprintf("✗ %s [%s] · %s", t.ID, label, truncateStr(t.Error, 100)))
	}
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

	// Open an isolated ephemeral tab so delegated tasks never hijack running background native tabs
	// (e.g. Deep Research / Veo / Lyria) and close cleanly when finished.
	var target *CDPTarget
	ephemeralTab := false
	created := false
	if task.Mode != "devmode" {
		if opened, oErr := OpenCDPTarget(ctx, cdpURL, targetURL); oErr == nil && opened != nil && opened.WebSocketDebuggerURL != "" {
			target = opened
			ephemeralTab = true
			created = true
		}
	}
	if target == nil {
		var fErr error
		target, created, fErr = FindOrOpenTarget(ctx, cdpURL, urlMatch, targetURL)
		if fErr != nil {
			fail(TaskFailed, fErr.Error(), "")
			return false, false
		}
	}
	if ephemeralTab {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			CloseCDPTarget(closeCtx, cdpURL, target.ID)
		}()
	}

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

	if ephemeralTab {
		ActivateCDPTarget(ctx, cdpURL, target.ID)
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

	releaseSubmit, lockErr := acquireCDPSubmitLock(ctx, cdpURL)
	if lockErr != nil {
		fail(TaskFailed, lockErr.Error(), "")
		return false, false
	}
	defer releaseSubmit()
	ActivateCDPTarget(ctx, cdpURL, target.ID)

	if task.Mode != "devmode" {
		clearStickyGeminiTools(ctx, sess, NativeToolNone)
	}
	if selModel, selErr := selectGeminiWebModel(ctx, sess, task.Model); selErr == nil && selModel != "" {
		task.ServedModel = selModel
		if task.Model == "" {
			task.Model = selModel
		}
	} else if selErr != nil && normalizeModelAlias(task.Model) != "fast" {
		fail(TaskFailed, selErr.Error(), "")
		return true, false
	}

	var tk *Toolkit
	if task.ToolBridge {
		tk = NewToolkit(ws, o.store, ToolExecOptions{
			ReadOnly:    task.ReadOnly,
			SourceLabel: "bridge",
		})
	}
	initialPrompt := buildDelegatedPrompt(task, req, ws, tk)

	prevSnap := readGeminiReplyState(ctx, sess)
	if err := submitGeminiPrompt(ctx, sess, initialPrompt); err != nil {
		fail(TaskNeedsHuman, err.Error(),
			"Could not locate or submit the Gemini Web prompt input box. Run `agy-pro web login` to verify the Gemini Web session.")
		return false, false
	}
	releaseSubmit()

	if task.Mode == "devmode" {
		reply, report, banner, waitErr := waitForDevModeCompletion(ctx, sess, liveGW, task.ID, prevSnap)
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

		reply, banner, waitErr := waitForGeminiReply(ctx, sess, prevSnap)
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

		prevSnap = readGeminiReplyState(ctx, sess)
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
// Also supports DOM-rendered code blocks where Gemini Web's innerText strips triple-backtick
// fences (e.g. "代码段\n{\"tool\":...}" or "Code snippet\n{\"tool\":...}").
func ParseBridgeToolCalls(reply string) []BridgeToolCall {
	var out []BridgeToolCall
	parseCandidate := func(body string) {
		body = strings.TrimSpace(body)
		if body == "" {
			return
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
			return
		}
		var single BridgeToolCall
		if json.Unmarshal([]byte(body), &single) == nil && strings.TrimSpace(single.Tool) != "" {
			if len(single.Args) == 0 {
				single.Args = json.RawMessage("{}")
			}
			out = append(out, single)
		}
	}

	matches := agyToolFenceRe.FindAllStringSubmatch(reply, -1)
	for _, m := range matches {
		parseCandidate(m[1])
	}
	if len(out) > 0 {
		return out
	}

	// Fallback: scan balanced top-level JSON objects/arrays in innerText (Gemini Web strips ``` fences).
	for _, raw := range extractTopLevelJSONBlocks(reply) {
		parseCandidate(raw)
	}
	return out
}

// extractTopLevelJSONBlocks scans a text blob for balanced top-level JSON objects ({...})
// or arrays ([...]), respecting JSON string quotes and escapes.
func extractTopLevelJSONBlocks(s string) []string {
	var blocks []string
	n := len(s)
	for i := 0; i < n; i++ {
		openCh := s[i]
		if openCh != '{' && openCh != '[' {
			continue
		}
		closeCh := byte('}')
		if openCh == '[' {
			closeCh = ']'
		}
		depth := 0
		inStr := false
		escaped := false
		for j := i; j < n; j++ {
			c := s[j]
			if inStr {
				if escaped {
					escaped = false
				} else if c == '\\' {
					escaped = true
				} else if c == '"' {
					inStr = false
				}
				continue
			}
			switch c {
			case '"':
				inStr = true
			case openCh:
				depth++
			case closeCh:
				depth--
				if depth == 0 {
					cand := s[i : j+1]
					if json.Valid([]byte(cand)) {
						blocks = append(blocks, cand)
					}
					i = j
					goto nextBlock
				}
			}
		}
	nextBlock:
	}
	return blocks
}

func extractExplicitFinalReport(reply, taskID string) (*TaskReport, bool) {
	tryParse := func(raw string) (*TaskReport, bool) {
		var rep TaskReport
		if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &rep); err != nil {
			return nil, false
		}
		if strings.TrimSpace(rep.Summary) == "" && strings.TrimSpace(rep.Status) == "" {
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

	if m := agyFinalFenceRe.FindStringSubmatch(reply); len(m) >= 2 {
		if rep, ok := tryParse(m[1]); ok {
			return rep, true
		}
	}
	// Fallback for DOM innerText where ```agy-final fences are stripped.
	for _, raw := range extractTopLevelJSONBlocks(reply) {
		if !strings.HasPrefix(raw, "{") {
			continue
		}
		// Skip tool-call payloads.
		var probe map[string]json.RawMessage
		if json.Unmarshal([]byte(raw), &probe) != nil {
			continue
		}
		if _, hasTool := probe["tool"]; hasTool {
			continue
		}
		if _, hasSummary := probe["summary"]; !hasSummary {
			continue
		}
		if rep, ok := tryParse(raw); ok {
			return rep, true
		}
	}
	return nil, false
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

// selectGeminiWebModel locks Gemini Web's mode switcher onto the requested tier.
// Unless modelAlias is explicitly "fast", it NEVER clicks Ultra upsell entries and ALWAYS selects
// the highest unlocked flagship model on the account (unlocked Carbon/Pro > Neon/Thinking) while
// preferring High thinking level when exposed in the switcher menu.
func selectGeminiWebModel(ctx context.Context, sess *CDPSession, modelAlias string) (string, error) {
	norm := normalizeModelAlias(modelAlias)
	wantFast := norm == "fast"
	js := fmt.Sprintf(`(async function(wantFast) {
		const pickerSelectors = [
			'bard-mode-switcher button',
			'button[data-test-id*="model"]',
			'button[aria-label*="模式选择器"]',
			'button[aria-label*="mode picker" i]',
			'button[aria-label*="model" i]'
		];
		const isVisible = (el) => {
			if (!el) return false;
			const r = el.getBoundingClientRect();
			return r.width > 0 && r.height > 0;
		};
		const isUpsellOrDisabled = (el, txt) => {
			if (!el) return true;
			if (el.disabled || el.getAttribute('aria-disabled') === 'true') return true;
			const tid = (el.getAttribute('data-test-id') || '').toLowerCase();
			if (tid.includes('upsell')) return true;
			const low = (txt || '').toLowerCase();
			if (low.includes('upgrade') || low.includes('get ultra') || low.includes('升级') || low.includes('解锁')) return true;
			return false;
		};
		const tierRank = (txt) => {
			const low = (txt || '').toLowerCase();
			if (low.includes('carbon') || low.includes('代码和复杂工作') || low.includes('deep think')) return 40;
			if (low.includes('3 pro') || low.includes('2.5 pro') || /\bpro\b/.test(low) || low.includes('advanced')) return 35;
			if (low.includes('neon') || low.includes('更深入的分析') || low.includes('thinking') || low.includes('思考')) return 30;
			if (low.includes('自动') || /\bauto\b/.test(low)) return 10;
			if (low.includes('hydrogen') || low.includes('flash') || low.includes('fast') || low.includes('日常帮助') || low.includes('快速')) return 5;
			return 15;
		};

		let picker = null;
		for (let attempt = 0; attempt < 10 && !picker; attempt++) {
			for (const sel of pickerSelectors) {
				const cand = document.querySelector(sel);
				if (isVisible(cand)) { picker = cand; break; }
			}
			if (!picker) await new Promise(r => setTimeout(r, 350));
		}
		if (!picker) return { ok: false, selected: '', reason: 'mode picker not found' };

		picker.click();
		await new Promise(r => setTimeout(r, 550));
		const menuItems = Array.from(document.querySelectorAll('[role="menuitemradio"], [role="menuitem"], [role="option"], button.mat-mdc-menu-item')).filter(isVisible);

		let bestEl = null;
		let bestRank = -1;
		let bestText = '';
		for (const item of menuItems) {
			const txt = (item.innerText || '').trim();
			if (!txt || /思考等级|thinking level/i.test(txt)) continue;
			if (isUpsellOrDisabled(item, txt)) continue;
			const r = tierRank(txt);
			if (wantFast) {
				if (r <= 5 && bestEl === null) { bestEl = item; bestRank = r; bestText = txt; }
			} else {
				if (r >= 30 && r > bestRank) { bestEl = item; bestRank = r; bestText = txt; }
			}
		}

		if (bestEl) {
			const alreadyChecked = bestEl.getAttribute('aria-checked') === 'true';
			if (!alreadyChecked) {
				bestEl.click();
				await new Promise(r => setTimeout(r, 450));
			}
		} else {
			document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
			const cur = (picker.innerText || '').trim();
			if (!wantFast && tierRank(cur) < 30) {
				return { ok: false, selected: cur, reason: 'no unlocked high-tier model available (picker=' + cur + ')' };
			}
			return { ok: true, selected: cur, reason: '' };
		}

		// When aiming for smartest model, ensure thinking level is at least Medium/High if exposed.
		if (!wantFast) {
			try {
				let thinkTrigger = Array.from(document.querySelectorAll('[role="menuitemradio"], [role="menuitem"], button.mat-mdc-menu-item')).find(el => isVisible(el) && /思考等级|thinking level/i.test(el.innerText || ''));
				if (!thinkTrigger) {
					picker.click();
					await new Promise(r => setTimeout(r, 450));
					thinkTrigger = Array.from(document.querySelectorAll('[role="menuitemradio"], [role="menuitem"], button.mat-mdc-menu-item')).find(el => isVisible(el) && /思考等级|thinking level/i.test(el.innerText || ''));
				}
				if (thinkTrigger) {
					thinkTrigger.click();
					await new Promise(r => setTimeout(r, 400));
					const opts = Array.from(document.querySelectorAll('[role="menuitemradio"], [role="menuitem"], [role="option"], button.mat-mdc-menu-item')).filter(isVisible);
					const hi = opts.find(el => /^(高\b|high\b|高\n)/i.test((el.innerText || '').trim()) && !isUpsellOrDisabled(el, el.innerText));
					if (hi && hi.getAttribute('aria-checked') !== 'true') {
						hi.click();
						await new Promise(r => setTimeout(r, 300));
					}
				}
			} catch (_) {}
		}

		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		await new Promise(r => setTimeout(r, 150));
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));

		const afterText = (document.querySelector('bard-mode-switcher button')?.innerText || bestText || '').trim();
		if (!wantFast && tierRank(afterText) < 30) {
			return { ok: false, selected: afterText, reason: 'picker remained on low-tier model: ' + afterText };
		}
		return { ok: true, selected: afterText, reason: '' };
	})(%v)`, wantFast)

	var raw json.RawMessage
	if err := sess.EvalJSON(ctx, js, &raw); err != nil {
		return "", err
	}
	var legacyBool bool
	if json.Unmarshal(raw, &legacyBool) == nil {
		if legacyBool {
			return "", nil
		}
		return "", errors.New("failed to lock Gemini Web flagship model")
	}
	var out struct {
		OK       bool   `json:"ok"`
		Selected string `json:"selected"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if !out.OK {
		if out.Reason == "" {
			out.Reason = "failed to lock Gemini Web flagship model"
		}
		return out.Selected, errors.New(out.Reason)
	}
	return out.Selected, nil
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
			if (!b.disabled && b.getAttribute("aria-disabled") !== "true" && b.offsetParent !== null) {
				b.click();
				return true;
			}
		}
		return false;
	})()`
	// Poll briefly so Send can become enabled after text insertion or media upload finishes processing.
	sendDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(sendDeadline) {
		var clicked bool
		if err := sess.EvalJSON(ctx, jsClickSend, &clicked); err == nil && clicked {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return sess.DispatchEnter(ctx)
}

type geminiReplyState struct {
	Count      int    `json:"count"`
	MRCount    int    `json:"mr_count"`
	LastText   string `json:"last_text"`
	Generating bool   `json:"generating"`
	BodySample string `json:"body_sample"`
}

const jsReadGeminiReplies = `(function() {
	const nodes = document.querySelectorAll('model-response, message-content, .model-response-text, [data-response-id], .response-container-content');
	const mrNodes = document.querySelectorAll('model-response');
	let lastText = "";
	if (nodes.length > 0) {
		lastText = (nodes[nodes.length - 1].innerText || "").trim();
	}
	const stopBtn = document.querySelector('button[aria-label*="Stop" i], button[aria-label*="停止"], .stop-icon');
	const generating = !!(stopBtn && stopBtn.offsetParent !== null);
	const body_sample = (document.body ? document.body.innerText : "").slice(-2000);
	return { count: nodes.length, mr_count: mrNodes.length, last_text: lastText, generating, body_sample };
})()`

func readGeminiReplyState(ctx context.Context, sess *CDPSession) geminiReplyState {
	var st geminiReplyState
	_ = sess.EvalJSON(ctx, jsReadGeminiReplies, &st)
	return st
}

func readGeminiResponseCount(ctx context.Context, sess *CDPSession) int {
	return readGeminiReplyState(ctx, sess).Count
}

func hasNewReplyStarted(cur, prev geminiReplyState, curText string) bool {
	if cur.MRCount > prev.MRCount || cur.Count > prev.Count {
		return true
	}
	if curText != "" && curText != prev.LastText {
		return true
	}
	return false
}

func waitForGeminiReply(ctx context.Context, sess *CDPSession, prev geminiReplyState) (reply string, banner string, err error) {
	lastSeen := prev.LastText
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
			if hasNewReplyStarted(st, prev, st.LastText) {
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

func waitForDevModeCompletion(ctx context.Context, sess *CDPSession, liveGW *GatewayInfo, taskID string, prev geminiReplyState) (reply string, rep *TaskReport, banner string, err error) {
	lastSeen := prev.LastText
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
			if hasNewReplyStarted(st, prev, st.LastText) {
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
	case "pro", "2.5-pro", "3-pro", "gemini-pro", "advanced", "carbon", "neon":
		return "pro"
	case "thinking", "think", "deep-think", "deep_think", "reasoning", "思考", "深度思考":
		return "thinking"
	case "fast", "flash", "lite", "hydrogen", "快速":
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
