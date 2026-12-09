package webagent

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// NativeTool identifies a built-in native capability on Gemini Web (gemini.google.com/app).
type NativeTool string

const (
	NativeToolNone         NativeTool = ""
	NativeToolDeepResearch NativeTool = "deep_research"
	NativeToolImage        NativeTool = "image"
	NativeToolCanvas       NativeTool = "canvas"
	NativeToolSearch       NativeTool = "search"
)

// NativeRequest configures a single-shot native Gemini Web invocation (zero Tool-Bridge overhead).
type NativeRequest struct {
	Prompt     string
	Files      []string   // Local file paths (PDF, MP4, WAV, PNG, JPG, code, logs, ZIP) uploaded natively via CDP
	Tool       NativeTool // "", "deep_research", "image", "canvas", "search"
	Model      string     // "", "pro", "thinking", "fast", "neon"
	Account    string     // Optional email substring or "u:N"
	SaveTo     string     // Optional path to write Markdown text response
	OutputPath string     // Optional path (file or directory) for generated images
	NewChat    *bool      // Defaults to true for clean single-shot isolation
	Timeout    time.Duration
	CDPURL     string
}

// NativeResult holds the output of a native Gemini Web invocation.
type NativeResult struct {
	TaskID       string   `json:"task_id"`
	Status       string   `json:"status"` // "completed" | "needs_human" | "failed"
	Account      string   `json:"account,omitempty"`
	AuthUser     int      `json:"auth_user"`
	FailoverFrom string   `json:"failover_from,omitempty"`
	Tool         string   `json:"tool,omitempty"`
	Model        string   `json:"model,omitempty"`
	FilesSent    []string `json:"files_sent,omitempty"`
	Reply        string   `json:"reply,omitempty"`
	SavedTo      string   `json:"saved_to,omitempty"`
	SavedImages  []string `json:"saved_images,omitempty"`
	PageURL      string   `json:"page_url,omitempty"`
	QuotaNote    string   `json:"quota_note,omitempty"`
	Error        string   `json:"error,omitempty"`
	DurationMs   int64    `json:"duration_ms"`
}

// NormalizeNativeTool canonicalizes user-provided native tool aliases.
func NormalizeNativeTool(raw string) NativeTool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "ask", "chat", "none":
		return NativeToolNone
	case "deep_research", "deep-research", "deepresearch", "research", "深度研究":
		return NativeToolDeepResearch
	case "image", "img", "create_image", "imagen", "制作图片":
		return NativeToolImage
	case "canvas":
		return NativeToolCanvas
	case "search", "google_search", "google":
		return NativeToolSearch
	default:
		return NativeTool(strings.ToLower(strings.TrimSpace(raw)))
	}
}

// RunNative executes a clean single-shot native Gemini Web request using your Google AI Pro
// web subscription pool (native file uploads, Deep Research, image generation, Canvas, or Pro/Thinking Q&A).
func RunNative(ctx context.Context, store *Store, req NativeRequest) (*NativeResult, error) {
	started := time.Now()
	if store == nil {
		store = NewStore("")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, errors.New("prompt is required")
	}
	tool := NormalizeNativeTool(string(req.Tool))

	// Validate & resolve local files before touching Chrome.
	absFiles := make([]string, 0, len(req.Files))
	for _, f := range req.Files {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		abs, err := filepath.Abs(f)
		if err != nil {
			return nil, fmt.Errorf("resolve file %q: %w", f, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("file %q not accessible: %w", f, err)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("%q is a directory (pass individual files or a zip archive)", f)
		}
		absFiles = append(absFiles, abs)
	}

	timeout := req.Timeout
	if timeout <= 0 {
		if tool == NativeToolDeepResearch {
			timeout = 12 * time.Minute
		} else if tool == NativeToolImage {
			timeout = 4 * time.Minute
		} else {
			timeout = 5 * time.Minute
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	st := store.LoadState()
	rawCDP := strings.TrimSpace(req.CDPURL)
	if rawCDP == "" {
		rawCDP = st.CDPURL
	}
	cdpURL, _, err := EnsureCDP(runCtx, store, rawCDP)
	if err != nil {
		return nil, err
	}
	store.TouchBrowserActivity()
	defer store.TouchBrowserActivity()

	// Pick account from web pool (respects explicit account or balanced/drain strategy).
	now := nowUnix()
	acctEmail, authUser := resolveRequestedWebAccount(st, req.Account, now)

	newChat := true
	if req.NewChat != nil {
		newChat = *req.NewChat
	}

	var idBytes [4]byte
	_, _ = rand.Read(idBytes[:])
	taskID := "webn-" + hex.EncodeToString(idBytes[:])
	res := &NativeResult{
		TaskID:    taskID,
		Account:   acctEmail,
		AuthUser:  authUser,
		Tool:      string(tool),
		Model:     normalizeModelAlias(req.Model),
		FilesSent: absFiles,
	}

	maxAttempts := 1
	if strings.TrimSpace(req.Account) == "" {
		maxAttempts = 2
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		limited, err := runNativeOnce(runCtx, store, cdpURL, res, prompt, absFiles, tool, newChat, req.SaveTo, req.OutputPath)
		if err == nil {
			res.Status = string(TaskCompleted)
			res.DurationMs = time.Since(started).Milliseconds()
			recordNativeTask(store, res, prompt)
			return res, nil
		}
		lastErr = err
		if res.Status == string(TaskNeedsHuman) || !limited || attempt+1 >= maxAttempts {
			break
		}
		// Auto-failover to next available web account on passive rate limit.
		st2 := store.LoadState()
		fb := PickNextFallbackAccount(st2.Accounts, res.Account, res.AuthUser, nowUnix())
		if fb == nil {
			break
		}
		prev := res.Account
		if prev == "" {
			prev = fmt.Sprintf("u:%d", res.AuthUser)
		}
		res.FailoverFrom = prev
		res.Account = fb.Account
		res.AuthUser = fb.AuthUser
		res.QuotaNote = fmt.Sprintf("Auto-failed over from %s -> %s", prev, fb.Account)
		res.Error = ""
	}

	if res.Status == "" {
		res.Status = string(TaskFailed)
	}
	if lastErr != nil && res.Error == "" {
		res.Error = lastErr.Error()
	}
	res.DurationMs = time.Since(started).Milliseconds()
	recordNativeTask(store, res, prompt)
	return res, lastErr
}

func runNativeOnce(
	ctx context.Context,
	store *Store,
	cdpURL string,
	res *NativeResult,
	prompt string,
	absFiles []string,
	tool NativeTool,
	newChat bool,
	saveTo string,
	outputPath string,
) (rateLimited bool, err error) {
	targetURL := GeminiAppURLFor(res.AuthUser)
	urlMatch := func(u string) bool {
		lu := strings.ToLower(u)
		if !strings.Contains(lu, "gemini.google.com") || strings.Contains(lu, "/usage") || strings.Contains(lu, "/devmode") {
			return false
		}
		if res.AuthUser > 0 {
			return strings.Contains(lu, fmt.Sprintf("/u/%d/", res.AuthUser))
		}
		return !strings.Contains(lu, "/u/") || strings.Contains(lu, "/u/0/")
	}

	target, created, err := FindOrOpenTarget(ctx, cdpURL, urlMatch, targetURL)
	if err != nil {
		return false, err
	}
	ActivateCDPTarget(ctx, cdpURL, target.ID)

	sess, err := DialCDP(ctx, target.WebSocketDebuggerURL)
	if err != nil {
		return false, err
	}
	defer sess.Close()
	_, _ = sess.Call(ctx, "Page.enable", nil)

	// Start a clean chat when requested (or when reused tab is already inside an old conversation /app/<id>).
	needNav := false
	if !created {
		lu := strings.ToLower(target.URL)
		if newChat && (strings.Contains(lu, "/app/") || !strings.Contains(lu, "/app")) {
			needNav = true
		}
		if res.AuthUser > 0 && !strings.Contains(lu, fmt.Sprintf("/u/%d/", res.AuthUser)) {
			needNav = true
		}
	}
	if needNav {
		if err := sess.Navigate(ctx, targetURL); err != nil {
			return false, fmt.Errorf("navigate %s: %w", targetURL, err)
		}
		// Wait until navigation actually lands on the clean /app route and finishes loading
		// so we never type into a stale pre-navigation DOM right before it unloads.
		navDeadline := time.Now().Add(12 * time.Second)
		time.Sleep(600 * time.Millisecond)
		for time.Now().Before(navDeadline) {
			var navState struct {
				URL   string `json:"url"`
				State string `json:"state"`
			}
			if e := sess.EvalJSON(ctx, `({url: (location.href||"").toLowerCase(), state: document.readyState})`, &navState); e == nil {
				if navState.State == "complete" && !strings.Contains(navState.URL, "/app/") {
					break
				}
			}
			time.Sleep(300 * time.Millisecond)
		}
		time.Sleep(400 * time.Millisecond)
	}

	readyState, err := waitForGeminiReady(ctx, sess, 25*time.Second)
	if err != nil {
		return false, err
	}
	res.PageURL = readyState.URL
	if readyState.NeedsHuman {
		res.Status = string(TaskNeedsHuman)
		res.Error = readyState.Reason
		return false, errors.New(readyState.Reason)
	}

	if res.Model != "" {
		_ = selectGeminiWebModel(ctx, sess, res.Model)
		time.Sleep(300 * time.Millisecond)
	}

	if tool != NativeToolNone {
		if err := activateGeminiNativeTool(ctx, sess, tool); err != nil {
			// Surface tool activation warning in QuotaNote but continue only for non-critical tools.
			if tool == NativeToolDeepResearch || tool == NativeToolImage {
				return false, fmt.Errorf("activate Gemini Web tool %q: %w", tool, err)
			}
			res.QuotaNote = fmt.Sprintf("tool %s note: %v", tool, err)
		}
		time.Sleep(350 * time.Millisecond)
	}

	if len(absFiles) > 0 {
		if err := uploadNativeFiles(ctx, sess, absFiles); err != nil {
			return false, fmt.Errorf("upload files to Gemini Web: %w", err)
		}
	}

	prevCount := readGeminiResponseCount(ctx, sess)
	if err := submitGeminiPrompt(ctx, sess, prompt); err != nil {
		return false, err
	}

	var reply, banner string
	if tool == NativeToolDeepResearch {
		reply, banner, err = waitForDeepResearchReply(ctx, sess, prevCount)
	} else {
		reply, banner, err = waitForGeminiReply(ctx, sess, prevCount)
	}
	if banner != "" {
		res.QuotaNote = banner
		recordPassiveWebLimit(store, banner, res.Account, res.AuthUser)
		if err != nil || looksLikeEmptyLimitReply(reply) {
			return true, fmt.Errorf("Gemini Web rate-limited: %s", banner)
		}
	}
	if err != nil {
		return false, err
	}

	// Capture current conversation URL after response finishes.
	var curURL string
	if e := sess.EvalJSON(ctx, `location.href`, &curURL); e == nil && curURL != "" {
		res.PageURL = curURL
	}

	res.Reply = strings.TrimSpace(reply)

	// For image generation (or whenever outputPath is requested), download generated images from the latest response.
	if tool == NativeToolImage || strings.TrimSpace(outputPath) != "" {
		savedImgs, imgErr := downloadLatestResponseImages(ctx, sess, outputPath, res.TaskID)
		if imgErr == nil && len(savedImgs) > 0 {
			res.SavedImages = savedImgs
		} else if tool == NativeToolImage && len(savedImgs) == 0 {
			if imgErr != nil {
				res.QuotaNote = strings.TrimSpace(res.QuotaNote + " image download note: " + imgErr.Error())
			}
		}
	}

	if strings.TrimSpace(saveTo) != "" && res.Reply != "" {
		absOut, err := filepath.Abs(saveTo)
		if err == nil {
			if mkErr := os.MkdirAll(filepath.Dir(absOut), 0o755); mkErr == nil {
				if wErr := os.WriteFile(absOut, []byte(res.Reply+"\n"), 0o644); wErr == nil {
					res.SavedTo = absOut
				}
			}
		}
	}

	return false, nil
}

func isMediaFileExt(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".heic", ".mp4", ".mov", ".webm", ".mkv", ".avi":
		return true
	default:
		return false
	}
}

func uploadNativeFiles(ctx context.Context, sess *CDPSession, absFiles []string) error {
	var mediaFiles, docFiles []string
	for _, f := range absFiles {
		if isMediaFileExt(f) {
			mediaFiles = append(mediaFiles, f)
		} else {
			docFiles = append(docFiles, f)
		}
	}

	// Wait up to 8s for Angular to mount <input type="file">; if not mounted after 1.5s,
	// briefly toggle the "上传和工具" / "Tools" menu so lazy file inputs mount cleanly.
	waitDeadline := time.Now().Add(8 * time.Second)
	toggledMenu := false
	for time.Now().Before(waitDeadline) {
		var cnt int
		_ = sess.EvalJSON(ctx, `document.querySelectorAll('input[type="file"]').length`, &cnt)
		if cnt > 0 {
			break
		}
		if !toggledMenu && time.Until(waitDeadline) < 6500*time.Millisecond {
			toggledMenu = true
			_ = sess.EvalJSON(ctx, `(function(){
				const b = Array.from(document.querySelectorAll('button')).find(x => x.offsetParent !== null && ((x.getAttribute('aria-label')||'').includes('上传和工具') || (x.getAttribute('aria-label')||'').toLowerCase().includes('upload')));
				if (b) b.click();
			})()`, nil)
			time.Sleep(500 * time.Millisecond)
			_ = sess.EvalJSON(ctx, `document.dispatchEvent(new KeyboardEvent("keydown", {key:"Escape", bubbles:true}))`, nil)
		}
		time.Sleep(300 * time.Millisecond)
	}

	if len(mediaFiles) > 0 {
		if err := sess.SetFileInputFiles(ctx, `input[type="file"][accept*="image"]`, mediaFiles); err != nil {
			if err2 := sess.SetFileInputFiles(ctx, `input[type="file"]`, mediaFiles); err2 != nil {
				return fmt.Errorf("media upload failed: %v / %w", err, err2)
			}
		}
	}
	if len(docFiles) > 0 {
		if err := sess.SetFileInputFiles(ctx, `input[type="file"][accept*=".pdf"]`, docFiles); err != nil {
			if err2 := sess.SetFileInputFiles(ctx, `input[type="file"]`, docFiles); err2 != nil {
				return fmt.Errorf("file upload failed: %v / %w", err, err2)
			}
		}
	}

	// Wait up to 20s for uploaded file preview/chip to settle and progress spinners to finish.
	deadline := time.Now().Add(20 * time.Second)
	time.Sleep(700 * time.Millisecond)
	for time.Now().Before(deadline) {
		var ready bool
		_ = sess.EvalJSON(ctx, `(function(){
			const spinners = document.querySelectorAll('mat-progress-spinner, [role="progressbar"]');
			for (const s of spinners) {
				if (s.offsetParent !== null) return false;
			}
			return true;
		})()`, &ready)
		if ready {
			time.Sleep(600 * time.Millisecond)
			return nil
		}
		time.Sleep(400 * time.Millisecond)
	}
	return nil
}

// activateGeminiNativeTool clicks Gemini Web's "上传和工具" / "Tools" menu and selects the target native tool.
func activateGeminiNativeTool(ctx context.Context, sess *CDPSession, tool NativeTool) error {
	var labels []string
	needSubmenu := false
	switch tool {
	case NativeToolDeepResearch:
		labels = []string{"deep research", "深度研究"}
		needSubmenu = true
	case NativeToolImage:
		labels = []string{"制作图片", "create image", "generate image", "imagen"}
	case NativeToolCanvas:
		labels = []string{"canvas"}
		needSubmenu = true
	case NativeToolSearch:
		labels = []string{"在 google 上搜索", "search google", "google search"}
	default:
		return nil
	}

	// 1. Open the tools menu ("上传和工具" / "Tools" / "+").
	const jsOpenTools = `(function() {
		const btns = Array.from(document.querySelectorAll('button'));
		for (const b of btns) {
			if (b.offsetParent === null) continue;
			const aria = (b.getAttribute('aria-label') || '').toLowerCase();
			const txt = (b.innerText || '').trim().toLowerCase();
			if (aria.includes('上传和工具') || aria.includes('upload and tools') || aria === 'tools' || txt === 'tools' || txt === '工具') {
				b.click();
				return true;
			}
		}
		return false;
	})()`
	var opened bool
	if err := sess.EvalJSON(ctx, jsOpenTools, &opened); err != nil || !opened {
		return errors.New("could not find Gemini Web tools button")
	}
	time.Sleep(450 * time.Millisecond)

	tryClickLabels := func(want []string) bool {
		wantJSON, _ := json.Marshal(want)
		js := fmt.Sprintf(`(function(wants) {
			const items = Array.from(document.querySelectorAll('.cdk-overlay-container gem-menu-item, .cdk-overlay-container [role="menuitem"], .cdk-overlay-container [role="menuitemcheckbox"], .cdk-overlay-container button'));
			for (const el of items) {
				if (el.offsetParent === null) continue;
				const t = (el.innerText || '').trim().toLowerCase();
				const a = (el.getAttribute('aria-label') || '').trim().toLowerCase();
				for (const w of wants) {
					if (t === w || t.includes(w) || a.includes(w)) {
						el.click();
						return true;
					}
				}
			}
			return false;
		})(%s)`, string(wantJSON))
		var ok bool
		_ = sess.EvalJSON(ctx, js, &ok)
		return ok
	}

	// First try direct match (some tools appear directly at top level).
	if tryClickLabels(labels) {
		return nil
	}
	// If inside "更多工具" / "More tools", expand submenu and click again.
	if needSubmenu {
		if tryClickLabels([]string{"更多工具", "more tools"}) {
			time.Sleep(450 * time.Millisecond)
			if tryClickLabels(labels) {
				return nil
			}
		}
	}
	// Close menu cleanly on failure.
	_ = sess.EvalJSON(ctx, `document.dispatchEvent(new KeyboardEvent("keydown", {key:"Escape", bubbles:true}))`, nil)
	return fmt.Errorf("menu item for %q not found", tool)
}

// waitForDeepResearchReply waits for Gemini Web Deep Research: auto-clicks "开始研究" / "Start research"
// when the research plan appears, then waits for the full research report to finish.
func waitForDeepResearchReply(ctx context.Context, sess *CDPSession, prevCount int) (string, string, error) {
	var lastSeen string
	var banner string
	stableTicks := 0
	started := false
	confirmedPlan := false

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	const jsClickStartResearch = `(function() {
		const btns = Array.from(document.querySelectorAll('button'));
		for (const b of btns) {
			if (b.disabled || b.offsetParent === null) continue;
			const t = (b.innerText || '').trim().toLowerCase();
			if (t === '开始研究' || t === 'start research' || t.includes('开始研究') || t.includes('start research')) {
				b.click();
				return true;
			}
		}
		return false;
	})()`

	for {
		select {
		case <-ctx.Done():
			return lastSeen, banner, ctx.Err()
		case <-ticker.C:
			if !confirmedPlan {
				var clicked bool
				if err := sess.EvalJSON(ctx, jsClickStartResearch, &clicked); err == nil && clicked {
					confirmedPlan = true
					stableTicks = 0
					time.Sleep(2 * time.Second)
					continue
				}
			}
			var st geminiReplyState
			if err := sess.EvalJSON(ctx, jsReadGeminiReplies, &st); err != nil {
				continue
			}
			if b := ParseLimitBanner(st.BodySample); b != "" {
				banner = b
			}
			if st.Count > prevCount || (st.LastText != "" && st.LastText != lastSeen) {
				started = true
			}
			if !started {
				continue
			}
			if st.Generating {
				lastSeen = st.LastText
				stableTicks = 0
				continue
			}
			if st.LastText != "" && st.LastText == lastSeen {
				stableTicks++
				// Wait ~10s of stability for Deep Research (may pause briefly between search & synthesis phases).
				if stableTicks >= 5 {
					return st.LastText, banner, nil
				}
			} else {
				lastSeen = st.LastText
				stableTicks = 0
			}
		}
	}
}

// downloadLatestResponseImages locates generated images in the latest Gemini Web response,
// fetches them inside the authenticated browser context, and writes them to local disk.
func downloadLatestResponseImages(ctx context.Context, sess *CDPSession, outputPath, taskID string) ([]string, error) {
	const jsFetchImgs = `(async function() {
		const responses = document.querySelectorAll('model-response, message-content, .response-container-content');
		const root = responses.length > 0 ? responses[responses.length - 1] : document.body;
		const imgs = Array.from(root.querySelectorAll('img')).filter(img => {
			if (!img.src || img.src.startsWith('data:image/svg')) return false;
			const w = img.naturalWidth || img.width || 0;
			const h = img.naturalHeight || img.height || 0;
			return w >= 128 && h >= 128;
		});
		const results = [];
		for (let i = 0; i < Math.min(imgs.length, 4); i++) {
			try {
				const resp = await fetch(imgs[i].src, { credentials: 'include' });
				const blob = await resp.blob();
				const mime = blob.type || 'image/png';
				const dataUrl = await new Promise((resolve, reject) => {
					const r = new FileReader();
					r.onloadend = () => resolve(r.result);
					r.onerror = reject;
					r.readAsDataURL(blob);
				});
				results.push({ mime, data_url: String(dataUrl || '') });
			} catch (e) {
				results.push({ error: String(e) });
			}
		}
		return results;
	})()`

	var rawImgs []struct {
		Mime    string `json:"mime"`
		DataURL string `json:"data_url"`
		Error   string `json:"error"`
	}
	if err := sess.EvalJSON(ctx, jsFetchImgs, &rawImgs); err != nil {
		return nil, err
	}
	if len(rawImgs) == 0 {
		return nil, errors.New("no generated image (>=128px) found in response")
	}

	var saved []string
	for i, item := range rawImgs {
		idx := strings.Index(item.DataURL, ",")
		if idx < 0 {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(item.DataURL[idx+1:])
		if err != nil || len(b) == 0 {
			continue
		}
		ext := ".png"
		if strings.Contains(item.Mime, "jpeg") || strings.Contains(item.Mime, "jpg") {
			ext = ".jpg"
		} else if strings.Contains(item.Mime, "webp") {
			ext = ".webp"
		}

		dst := resolveImageOutputPath(outputPath, taskID, i, len(rawImgs), ext)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return saved, err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return saved, err
		}
		saved = append(saved, dst)
	}
	return saved, nil
}

func resolveImageOutputPath(outputPath, taskID string, idx, total int, ext string) string {
	out := strings.TrimSpace(outputPath)
	if out == "" {
		wd, _ := os.Getwd()
		if wd == "" {
			wd = os.TempDir()
		}
		if total <= 1 {
			return filepath.Join(wd, fmt.Sprintf("gemini_%s%s", taskID, ext))
		}
		return filepath.Join(wd, fmt.Sprintf("gemini_%s_%d%s", taskID, idx+1, ext))
	}
	abs, err := filepath.Abs(out)
	if err == nil {
		out = abs
	}
	if info, err := os.Stat(out); err == nil && info.IsDir() {
		if total <= 1 {
			return filepath.Join(out, fmt.Sprintf("gemini_%s%s", taskID, ext))
		}
		return filepath.Join(out, fmt.Sprintf("gemini_%s_%d%s", taskID, idx+1, ext))
	}
	if total <= 1 {
		return out
	}
	baseExt := filepath.Ext(out)
	if baseExt == "" {
		return fmt.Sprintf("%s_%d%s", out, idx+1, ext)
	}
	return fmt.Sprintf("%s_%d%s", strings.TrimSuffix(out, baseExt), idx+1, baseExt)
}

func recordPassiveWebLimit(store *Store, banner, account string, authUser int) {
	if store == nil || strings.TrimSpace(banner) == "" {
		return
	}
	now := nowUnix()
	_, resetAt := extractResetInfo(banner, now)
	cooldownSec := DefaultWebCooldownSec
	if resetAt > now {
		cooldownSec = resetAt - now
	}
	_ = store.MarkAccountLimited(account, authUser, banner, cooldownSec)
}

func recordNativeTask(store *Store, res *NativeResult, prompt string) {
	if store == nil || res == nil {
		return
	}
	mode := "native"
	if res.Tool != "" {
		mode = "native:" + res.Tool
	}
	now := nowUnix()
	_ = store.UpsertTask(&DelegateTask{
		ID:           res.TaskID,
		Account:      res.Account,
		AuthUser:     res.AuthUser,
		FailoverFrom: res.FailoverFrom,
		Mode:         mode,
		Model:        res.Model,
		Prompt:       prompt,
		Status:       TaskStatus(res.Status),
		StartedAt:    now - float64(res.DurationMs)/1000.0,
		UpdatedAt:    now,
		FinishedAt:   now,
		ReplyExcerpt: truncateStr(res.Reply, MaxReportBytes),
		QuotaNote:    res.QuotaNote,
		Error:        res.Error,
	})
}
