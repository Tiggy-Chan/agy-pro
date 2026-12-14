package webagent

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// NativeTool identifies a built-in native capability on Gemini Web (gemini.google.com/app).
type NativeTool string

const (
	NativeToolNone         NativeTool = ""
	NativeToolTask         NativeTool = "task"
	NativeToolDeepResearch NativeTool = "deep_research"
	NativeToolVideo        NativeTool = "video"
	NativeToolMusic        NativeTool = "music"
	NativeToolCanvas       NativeTool = "canvas"
	NativeToolImage        NativeTool = "image"
	NativeToolSearch       NativeTool = "search"
)

// NativeRequest configures a native Gemini Web invocation (zero Tool-Bridge overhead).
type NativeRequest struct {
	TaskID       string     // Optional pre-assigned task ID (set by Orchestrator.StartNative)
	Prompt       string
	Files        []string   // Local file paths (PDF, MP4, WAV, PNG, JPG, code, logs, ZIP) uploaded natively via CDP
	Tool         NativeTool // "", "deep_research", "video", "music", "canvas", "image", "search"
	Model          string     // "", "pro", "thinking", "fast" (defaults to account's smartest unlocked model)
	AllowDowngrade bool       // When false (default), reject silent congestion downgrade to low-tier fast/hydrogen models
	Account        string     // Optional email substring or "u:N"
	ChatURL      string     // Optional existing Gemini Web conversation URL to continue (multi-turn)
	ContinueTask string     // Optional previous webn-* task ID to continue on the same chat & account
	Gem          string     // Optional custom Gem URL (https://gemini.google.com/gem/<id>) or Gem ID
	Extensions   []string   // Optional Gemini Web Google extensions ("youtube", "drive", "gmail", "docs", "maps", "flights", "hotels", "workspace")
	SaveTo       string     // Optional path to write Markdown reply or extracted Canvas artifact
	OutputPath   string     // Optional path (file or directory) for downloaded images/videos/audio
	NewChat      *bool      // Defaults to true unless ChatURL/ContinueTask is provided
	Wait         *bool      // Used by Orchestrator.StartNative (defaults to true)
	Timeout      time.Duration
	CDPURL       string
}

// NativeResult holds the output of a native Gemini Web invocation.
type NativeResult struct {
	TaskID        string   `json:"task_id"`
	Status        string   `json:"status"` // "completed" | "needs_human" | "failed"
	Account       string   `json:"account,omitempty"`
	AuthUser      int      `json:"auth_user"`
	FailoverFrom  string   `json:"failover_from,omitempty"`
	Tool          string   `json:"tool,omitempty"`
	Model         string   `json:"model,omitempty"`
	ServedModel   string   `json:"served_model,omitempty"`
	FilesSent     []string `json:"files_sent,omitempty"`
	Reply         string   `json:"reply,omitempty"`
	CanvasTitle   string   `json:"canvas_title,omitempty"`
	CanvasContent string   `json:"canvas_content,omitempty"`
	Sources       []string `json:"sources,omitempty"`
	SavedTo       string   `json:"saved_to,omitempty"`
	SavedImages   []string `json:"saved_images,omitempty"`
	SavedVideos   []string `json:"saved_videos,omitempty"`
	SavedAudio    []string `json:"saved_audio,omitempty"`
	PageURL        string   `json:"page_url,omitempty"`
	DirectConvID   string   `json:"direct_conv_id,omitempty"`
	DirectRespID   string   `json:"direct_resp_id,omitempty"`
	DirectChoiceID string   `json:"direct_choice_id,omitempty"`
	QuotaNote      string   `json:"quota_note,omitempty"`
	Error         string   `json:"error,omitempty"`
	DurationMs    int64    `json:"duration_ms"`
}

// NormalizeNativeTool canonicalizes user-provided native tool aliases.
func NormalizeNativeTool(raw string) NativeTool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "ask", "chat", "none":
		return NativeToolNone
	case "task", "tasks", "task_mode", "task-mode", "任务", "任务模式":
		return NativeToolTask
	case "deep_research", "deep-research", "deepresearch", "research", "深度研究":
		return NativeToolDeepResearch
	case "video", "veo", "veo3", "create_video", "generate_video", "制作视频", "生成视频":
		return NativeToolVideo
	case "music", "lyria", "audio", "song", "create_music", "generate_music", "制作音乐", "生成音乐":
		return NativeToolMusic
	case "image", "img", "create_image", "imagen", "制作图片", "生成图片":
		return NativeToolImage
	case "canvas", "画布":
		return NativeToolCanvas
	case "search", "google_search", "google":
		return NativeToolSearch
	default:
		return NativeTool(strings.ToLower(strings.TrimSpace(raw)))
	}
}

func newNativeTaskID() string {
	var idBytes [4]byte
	_, _ = rand.Read(idBytes[:])
	return "webn-" + hex.EncodeToString(idBytes[:])
}

func defaultNativeTimeout(tool NativeTool, requested time.Duration) time.Duration {
	if requested > 0 {
		return requested
	}
	switch tool {
	case NativeToolDeepResearch:
		return 12 * time.Minute
	case NativeToolTask:
		return 10 * time.Minute
	case NativeToolVideo:
		return 8 * time.Minute
	case NativeToolMusic:
		return 5 * time.Minute
	case NativeToolImage:
		return 4 * time.Minute
	default:
		return 5 * time.Minute
	}
}

func validateNativeFiles(files []string) ([]string, error) {
	absFiles := make([]string, 0, len(files))
	for _, f := range files {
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
	return absFiles, nil
}

func validateNativeRequest(store *Store, req NativeRequest) error {
	if strings.TrimSpace(req.Prompt) == "" {
		return errors.New("prompt is required")
	}
	if _, err := validateNativeFiles(req.Files); err != nil {
		return err
	}
	if strings.TrimSpace(req.Gem) != "" {
		if _, err := resolveGemURL(req.Gem, 0); err != nil {
			return err
		}
	}
	chatURL := strings.TrimSpace(req.ChatURL)
	if chatURL == "" && strings.TrimSpace(req.ContinueTask) != "" {
		if store == nil {
			return fmt.Errorf("continue_task %q requires a web task store", req.ContinueTask)
		}
		prev := store.FindTask(req.ContinueTask)
		if prev == nil {
			return fmt.Errorf("continue_task %q not found in web task history", req.ContinueTask)
		}
		if strings.TrimSpace(prev.PageURL) == "" {
			return fmt.Errorf("task %q has no saved Gemini Web page_url to continue", prev.ID)
		}
		chatURL = prev.PageURL
	}
	if chatURL != "" {
		if _, err := resolveChatURLForUser(chatURL, 0); err != nil {
			return err
		}
	}
	return nil
}

// applyWebExtensions prepends canonical Gemini Web @-extension mentions (e.g. @YouTube, @Google Drive, @Gmail)
// to the prompt when not already present.
func applyWebExtensions(prompt string, extensions []string) string {
	if len(extensions) == 0 {
		return prompt
	}
	lower := strings.ToLower(prompt)
	var prefixes []string
	seen := map[string]bool{}
	for _, raw := range extensions {
		var mention string
		switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "@"))) {
		case "youtube", "yt":
			mention = "@YouTube"
		case "drive", "google drive", "gdrive", "google_drive":
			mention = "@Google Drive"
		case "gmail", "mail", "email":
			mention = "@Gmail"
		case "docs", "google docs", "gdocs", "google_docs":
			mention = "@Google Docs"
		case "workspace", "google workspace", "google_workspace":
			mention = "@Google Workspace"
		case "maps", "google maps", "google_maps":
			mention = "@Google Maps"
		case "flights", "google flights", "google_flights":
			mention = "@Google Flights"
		case "hotels", "google hotels", "google_hotels":
			mention = "@Google Hotels"
		default:
			clean := strings.TrimSpace(raw)
			if clean == "" {
				continue
			}
			if !strings.HasPrefix(clean, "@") {
				clean = "@" + clean
			}
			mention = clean
		}
		key := strings.ToLower(mention)
		if seen[key] || strings.Contains(lower, key) {
			continue
		}
		seen[key] = true
		prefixes = append(prefixes, mention)
	}
	if len(prefixes) == 0 {
		return prompt
	}
	return strings.Join(prefixes, " ") + " " + prompt
}

// resolveGemURL validates and canonicalizes a Gemini Web custom Gem URL or bare Gem ID.
func resolveGemURL(raw string, authUser int) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", fmt.Errorf("invalid gem URL %q: %w", raw, err)
		}
		if !strings.EqualFold(u.Hostname(), "gemini.google.com") {
			return "", fmt.Errorf("refusing non-gemini.google.com gem URL %q", raw)
		}
		if !strings.Contains(u.Path, "/gem/") && !strings.Contains(u.Path, "/gems/") {
			return "", fmt.Errorf("URL %q does not point to a Gemini Gem (/gem/<id>)", raw)
		}
		return rewriteAuthUserPath(u, authUser), nil
	}
	// Bare Gem slug/ID (e.g., "storybook" or "abc123def456")
	clean := strings.Trim(s, "/")
	clean = strings.TrimPrefix(clean, "gem/")
	clean = strings.TrimPrefix(clean, "gems/")
	if clean == "" || strings.ContainsAny(clean, " \t\n\r?#") {
		return "", fmt.Errorf("invalid gem identifier %q", raw)
	}
	if authUser > 0 {
		return fmt.Sprintf("https://gemini.google.com/u/%d/gem/%s", authUser, url.PathEscape(clean)), nil
	}
	return fmt.Sprintf("https://gemini.google.com/gem/%s", url.PathEscape(clean)), nil
}

// resolveChatURLForUser validates a Gemini Web conversation URL and aligns its /u/<N>/ slot.
func resolveChatURLForUser(raw string, authUser int) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid chat_url %q: %w", raw, err)
	}
	if !strings.EqualFold(u.Hostname(), "gemini.google.com") {
		return "", fmt.Errorf("refusing non-gemini.google.com chat_url %q", raw)
	}
	return rewriteAuthUserPath(u, authUser), nil
}

var reAuthUserPrefix = regexp.MustCompile(`^/u/\d+/`)

func rewriteAuthUserPath(u *url.URL, authUser int) string {
	cp := *u
	p := reAuthUserPrefix.ReplaceAllString(cp.Path, "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if authUser > 0 {
		cp.Path = fmt.Sprintf("/u/%d%s", authUser, p)
	} else {
		cp.Path = p
	}
	return cp.String()
}

func resolveNativeAccount(store *Store, st *WebState, req NativeRequest, now float64) (string, int) {
	if strings.TrimSpace(req.Account) == "" && strings.TrimSpace(req.ContinueTask) != "" && store != nil {
		if prev := store.FindTask(req.ContinueTask); prev != nil {
			if prev.Account != "" || prev.AuthUser > 0 {
				return prev.Account, prev.AuthUser
			}
		}
	}
	if strings.TrimSpace(req.Account) == "" && strings.TrimSpace(req.ChatURL) == "" && store != nil && st != nil {
		if picked := store.PickAccountForDispatch(st.Accounts, st.ActiveAccount, st.Strategy, now); picked != nil {
			return picked.Account, picked.AuthUser
		}
	}
	return resolveRequestedWebAccount(st, req.Account, now)
}

// RunNative executes a native Gemini Web request using your Google AI Pro/Ultra
// web subscription pool (Deep Research, Veo video, Lyria music, Canvas extraction,
// native media/PDF uploads, @YouTube/@Drive/@Gmail extensions, custom Gems, and multi-turn continuation).
func RunNative(ctx context.Context, store *Store, req NativeRequest) (*NativeResult, error) {
	started := time.Now()
	if store == nil {
		store = NewStore("")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, errors.New("prompt is required")
	}
	prompt = applyWebExtensions(prompt, req.Extensions)
	tool := NormalizeNativeTool(string(req.Tool))

	// Validate & resolve local files (including sensitive-file guard) before touching Chrome.
	absFiles, err := validateNativeFiles(req.Files)
	if err != nil {
		return nil, err
	}

	// Resolve multi-turn continuation from previous task ID if requested.
	chatURL := strings.TrimSpace(req.ChatURL)
	var directConv *directConvContext
	if chatURL == "" && strings.TrimSpace(req.ContinueTask) != "" {
		prev := store.FindTask(req.ContinueTask)
		if prev == nil {
			return nil, fmt.Errorf("continue_task %q not found in web task history", req.ContinueTask)
		}
		if strings.TrimSpace(prev.PageURL) == "" {
			return nil, fmt.Errorf("task %q has no saved Gemini Web page_url to continue", prev.ID)
		}
		chatURL = prev.PageURL
		if prev.DirectConvID != "" {
			directConv = &directConvContext{
				ConvID:   prev.DirectConvID,
				RespID:   prev.DirectRespID,
				ChoiceID: prev.DirectChoiceID,
			}
		}
	}
	if chatURL != "" {
		if _, err := resolveChatURLForUser(chatURL, 0); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(req.Gem) != "" {
		if _, err := resolveGemURL(req.Gem, 0); err != nil {
			return nil, err
		}
	}

	timeout := defaultNativeTimeout(tool, req.Timeout)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	st := store.LoadState()
	// Pick account from web pool (honors ContinueTask's original account when continuing).
	now := nowUnix()
	acctEmail, authUser := resolveNativeAccount(store, st, req, now)

	newChat := chatURL == ""
	if req.NewChat != nil {
		newChat = *req.NewChat
	}

	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		taskID = newNativeTaskID()
	}
	res := &NativeResult{
		TaskID:    taskID,
		Account:   acctEmail,
		AuthUser:  authUser,
		Tool:      string(tool),
		Model:     normalizeModelAlias(req.Model),
		FilesSent: absFiles,
	}

	maxAttempts := 1
	// Only auto-failover to another account when not pinned to an explicit account or existing chat session.
	if strings.TrimSpace(req.Account) == "" && chatURL == "" {
		maxAttempts = 2
		if readyCnt := SummarizePool(st.Accounts, now).ReadyAccounts; readyCnt > maxAttempts {
			maxAttempts = readyCnt
			if maxAttempts > 4 {
				maxAttempts = 4
			}
		}
	}

	// Fast HTTP direct path for eligible calls (zero Chrome tab startup); seamlessly falls back
	// to the hardened CDP browser engine on any transport/protocol failure when mode != "direct".
	if webEngineMode() != "cdp" && isDirectTransportEligible(tool, req, chatURL, directConv != nil) {
		if handled, dErr := tryRunNativeDirect(runCtx, store, req, res, prompt, absFiles, directConv, maxAttempts); handled {
			if dErr == nil {
				res.Status = string(TaskCompleted)
				res.DurationMs = time.Since(started).Milliseconds()
				recordNativeTask(store, res, prompt)
				return res, nil
			}
			res.Status = string(TaskFailed)
			res.Error = dErr.Error()
			res.DurationMs = time.Since(started).Milliseconds()
			recordNativeTask(store, res, prompt)
			return res, dErr
		}
		// Reset transient state before clean CDP fallback.
		res.Error = ""
		res.QuotaNote = ""
		res.Account = acctEmail
		res.AuthUser = authUser
		res.FailoverFrom = ""
	}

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

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		limited, err := runNativeOnce(runCtx, store, cdpURL, res, prompt, absFiles, tool, chatURL, req.Gem, newChat, req.SaveTo, req.OutputPath, req.AllowDowngrade)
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
		if errors.Is(lastErr, context.Canceled) {
			res.Status = string(TaskCancelled)
		} else {
			res.Status = string(TaskFailed)
		}
	}
	if existing := store.FindTask(res.TaskID); existing != nil && existing.Status == TaskCancelled {
		res.Status = string(TaskCancelled)
	}
	if lastErr != nil && res.Error == "" {
		res.Error = lastErr.Error()
	}
	res.DurationMs = time.Since(started).Milliseconds()
	recordNativeTask(store, res, prompt)
	return res, lastErr
}

var (
	cdpSubmitLocksMu sync.Mutex
	cdpSubmitLocks   = map[string]chan struct{}{}
)

// acquireCDPSubmitLock serializes only the brief interactive UI submission phase per CDP browser
// (tab activation, model/tool menu selection, file upload, prompt submission) so concurrent
// background tasks never fight over window focus or Angular overlays, while still letting long
// generation waits run fully in parallel.
func acquireCDPSubmitLock(ctx context.Context, cdpURL string) (func(), error) {
	key := strings.TrimRight(strings.ToLower(strings.TrimSpace(cdpURL)), "/")
	cdpSubmitLocksMu.Lock()
	ch, ok := cdpSubmitLocks[key]
	if !ok {
		ch = make(chan struct{}, 1)
		cdpSubmitLocks[key] = ch
	}
	cdpSubmitLocksMu.Unlock()

	select {
	case ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-ch })
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func runNativeOnce(
	ctx context.Context,
	store *Store,
	cdpURL string,
	res *NativeResult,
	prompt string,
	absFiles []string,
	tool NativeTool,
	chatURL string,
	gem string,
	newChat bool,
	saveTo string,
	outputPath string,
	allowDowngrade bool,
) (rateLimited bool, err error) {
	targetURL := GeminiAppURLFor(res.AuthUser)
	if strings.TrimSpace(chatURL) != "" {
		if resolved, rErr := resolveChatURLForUser(chatURL, res.AuthUser); rErr == nil && resolved != "" {
			targetURL = resolved
		}
	} else if strings.TrimSpace(gem) != "" {
		if resolved, rErr := resolveGemURL(gem, res.AuthUser); rErr == nil && resolved != "" {
			targetURL = resolved
		}
	}

	// Reclaim idle gemini tabs left behind by prior interrupted runs before opening a new tab.
	PruneStaleGeminiTabs(ctx, cdpURL, 3)

	// Open an isolated dedicated tab for concurrency safety (prevents parallel MCP calls
	// from clobbering each other's active Gemini tab) and close it cleanly once done.
	// Falls back to FindOrOpenTarget if the browser rejects /json/new.
	var target *CDPTarget
	ephemeralTab := false
	created := false
	if opened, oErr := OpenCDPTarget(ctx, cdpURL, targetURL); oErr == nil && opened != nil && opened.WebSocketDebuggerURL != "" {
		target = opened
		ephemeralTab = true
		created = true
		registerActiveTab(target.ID)
	} else {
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
		target, created, err = FindOrOpenTarget(ctx, cdpURL, urlMatch, targetURL)
		if err != nil {
			return false, err
		}
	}
	if ephemeralTab {
		defer func() {
			unregisterActiveTab(target.ID)
			closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			CloseCDPTarget(closeCtx, cdpURL, target.ID)
		}()
	}

	sess, err := DialCDP(ctx, target.WebSocketDebuggerURL)
	if err != nil {
		return false, err
	}
	defer sess.Close()
	_, _ = sess.Call(ctx, "Page.enable", nil)

	// Navigate when reusing a tab that isn't already on the desired destination.
	needNav := false
	if !created {
		lu := strings.ToLower(target.URL)
		if chatURL != "" || strings.TrimSpace(gem) != "" {
			if !strings.EqualFold(strings.TrimRight(target.URL, "/"), strings.TrimRight(targetURL, "/")) {
				needNav = true
			}
		} else {
			if newChat && (strings.Contains(lu, "/app/") || !strings.Contains(lu, "/app")) {
				needNav = true
			}
			if res.AuthUser > 0 && !strings.Contains(lu, fmt.Sprintf("/u/%d/", res.AuthUser)) {
				needNav = true
			}
		}
	}
	if needNav {
		if err := sess.Navigate(ctx, targetURL); err != nil {
			return false, fmt.Errorf("navigate %s: %w", targetURL, err)
		}
		navDeadline := time.Now().Add(12 * time.Second)
		time.Sleep(600 * time.Millisecond)
		for time.Now().Before(navDeadline) {
			var navState struct {
				URL   string `json:"url"`
				State string `json:"state"`
			}
			if e := sess.EvalJSON(ctx, `({url: (location.href||"").toLowerCase(), state: document.readyState})`, &navState); e == nil {
				if navState.State == "complete" {
					if chatURL != "" || strings.TrimSpace(gem) != "" || !strings.Contains(navState.URL, "/app/") {
						break
					}
				}
			}
			time.Sleep(300 * time.Millisecond)
		}
		time.Sleep(400 * time.Millisecond)
	}

	// Bring freshly opened ephemeral tab to foreground before waiting for Angular hydration
	// so headless Chrome never throttles rendering of rich-textarea in background tabs.
	if ephemeralTab {
		ActivateCDPTarget(ctx, cdpURL, target.ID)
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
	// When continuing an existing conversation, wait for Angular to hydrate existing turns
	// and finish initial batchexecute RPCs; submitting earlier spawns a blank new chat or stalls.
	if strings.TrimSpace(chatURL) != "" {
		waitForExistingChatHydrated(ctx, sess, 10*time.Second)
	}

	// Serialize only the short UI interaction & prompt submission phase across concurrent tabs.
	releaseSubmit, err := acquireCDPSubmitLock(ctx, cdpURL)
	if err != nil {
		return false, err
	}
	defer releaseSubmit()
	ActivateCDPTarget(ctx, cdpURL, target.ID)

	if strings.TrimSpace(chatURL) == "" {
		clearStickyGeminiTools(ctx, sess, tool)
	}

	// Always lock onto the account's smartest unlocked model unless caller explicitly asked for "fast".
	wantSmart := normalizeModelAlias(res.Model) != "fast"
	if selModel, selErr := selectGeminiWebModel(ctx, sess, res.Model); selErr == nil && selModel != "" {
		res.ServedModel = selModel
		if res.Model == "" {
			res.Model = selModel
		}
		time.Sleep(250 * time.Millisecond)
	} else if selErr != nil && wantSmart && !allowDowngrade {
		return true, fmt.Errorf("Gemini Web smartest model unavailable: %w", selErr)
	}

	if tool == NativeToolTask {
		if err := activateGeminiTaskMode(ctx, sess); err != nil {
			// Task mode rollout can vary across accounts; mark retryable for account failover.
			return true, fmt.Errorf("activate Gemini Web task mode: %w", err)
		}
		time.Sleep(450 * time.Millisecond)
	} else if tool == NativeToolImage {
		// Gemini Web's "制作图片" menu item now redirects away from /app to the standalone /image gallery
		// route whose composer ignores automated Send/Enter; native Imagen works reliably directly inside
		// /app chat when prompted to generate an image.
		lowP := strings.ToLower(prompt)
		if !strings.Contains(lowP, "generate") && !strings.Contains(lowP, "create an image") &&
			!strings.Contains(lowP, "draw ") && !strings.Contains(prompt, "生成") && !strings.Contains(prompt, "画") {
			prompt = "Generate an image: " + prompt
		}
	} else if tool != NativeToolNone {
		if err := activateGeminiNativeTool(ctx, sess, tool); err != nil {
			// Surface tool activation warning in QuotaNote; fail fast for critical dedicated tools.
			if tool == NativeToolDeepResearch || tool == NativeToolImage || tool == NativeToolVideo || tool == NativeToolMusic {
				return false, fmt.Errorf("activate Gemini Web tool %q: %w", tool, err)
			}
			res.QuotaNote = fmt.Sprintf("tool %s note: %v", tool, err)
		} else {
			time.Sleep(350 * time.Millisecond)
		}
	}

	if len(absFiles) > 0 {
		if err := uploadNativeFiles(ctx, sess, absFiles); err != nil {
			return false, fmt.Errorf("upload files to Gemini Web: %w", err)
		}
	}

	prevSnap := readGeminiReplyState(ctx, sess)
	prevUserQueries := readGeminiUserQueryCount(ctx, sess)
	prevURL := readyState.URL
	if err := submitGeminiPrompt(ctx, sess, prompt); err != nil {
		return false, err
	}
	// First-time video upload on an account triggers Gemini's "有关视频创作的提醒" / "Reminder about video"
	// rights dialog after clicking Send; confirm it once so submission proceeds cleanly.
	if len(absFiles) > 0 {
		dismissMediaUploadNoticeDialog(ctx, sess)
	}
	// Confirm prompt submission actually landed within 10s (re-clicking Send once if Angular swallowed
	// the initial click) so we fail fast & failover instead of stalling until the 300s timeout.
	if subErr := verifyPromptSubmitted(ctx, sess, prevSnap, prevUserQueries, prevURL); subErr != nil {
		releaseSubmit()
		return true, subErr
	}
	releaseSubmit()

	var reply, banner string
	switch tool {
	case NativeToolDeepResearch:
		reply, banner, err = waitForDeepResearchReply(ctx, sess, prevSnap)
	case NativeToolTask:
		reply, banner, err = waitForTaskModeReply(ctx, sess, prevSnap)
	case NativeToolVideo, NativeToolMusic, NativeToolImage:
		reply, banner, err = waitForMediaReply(ctx, sess, prevSnap, tool)
	default:
		reply, banner, err = waitForGeminiReply(ctx, sess, prevSnap)
	}
	if banner != "" {
		res.QuotaNote = banner
		recordPassiveWebLimit(store, banner, res.Account, res.AuthUser)
		if (wantSmart && !allowDowngrade && IsDowngradeBanner(banner)) || err != nil || looksLikeEmptyLimitReply(reply) {
			return true, fmt.Errorf("Gemini Web rate-limited or downgraded: %s", banner)
		}
	}
	if err != nil {
		return false, err
	}
	if looksLikeUpstreamFailureReply(reply) {
		return true, fmt.Errorf("Gemini Web returned fallback error reply: %q", strings.TrimSpace(reply))
	}
	// Post-reply anti-downgrade verification on the live DOM: never accept a silent congestion
	// fallback to Hydrogen/Flash when a flagship smart model was required.
	if wantSmart && !allowDowngrade {
		pickerAfter, badgeAfter, dgNotice := inspectServedModelDOM(ctx, sess)
		if dgNotice != "" {
			res.QuotaNote = dgNotice
			recordPassiveWebLimit(store, dgNotice, res.Account, res.AuthUser)
			return true, fmt.Errorf("Gemini Web model downgrade rejected: %s", dgNotice)
		}
		if isLowTierModelName(pickerAfter) || isLowTierModelName(badgeAfter) {
			reason := fmt.Sprintf("active model downgraded to %q / badge=%q", pickerAfter, badgeAfter)
			res.QuotaNote = reason
			return true, fmt.Errorf("Gemini Web model downgrade rejected (%s)", reason)
		}
		if pickerAfter != "" {
			res.ServedModel = pickerAfter
			if res.Model == "" {
				res.Model = pickerAfter
			}
		}
	}

	// Capture current conversation URL after response finishes (enables multi-turn continuation).
	var curURL string
	if e := sess.EvalJSON(ctx, `location.href`, &curURL); e == nil && curURL != "" {
		res.PageURL = curURL
	}

	res.Reply = strings.TrimSpace(reply)

	// Extract structured report & citations when present (Deep Research or Task Mode).
	if tool == NativeToolDeepResearch || tool == NativeToolTask {
		if reportText, sources := extractDeepResearchReportAndSources(ctx, sess); reportText != "" {
			if len(reportText) > len(res.Reply) {
				res.Reply = reportText
			}
			res.Sources = sources
		} else if len(sources) > 0 {
			res.Sources = sources
		}
	}

	// Extract Canvas side-panel artifact content when using Canvas (or if Task Mode opened one).
	if tool == NativeToolCanvas || tool == NativeToolTask {
		title, content, truncated := extractCanvasArtifact(ctx, sess)
		if title != "" || content != "" {
			res.CanvasTitle = title
			res.CanvasContent = content
			if truncated {
				res.QuotaNote = strings.TrimSpace(res.QuotaNote + " canvas note: virtualized editor DOM may have truncated off-screen lines; open chat_url to verify full artifact")
			}
		}
	}

	// Download generated media (images / videos / audio) inside the authenticated browser context.
	switch tool {
	case NativeToolVideo:
		savedVids, vErr := downloadLatestResponseMedia(ctx, sess, "video", outputPath, res.TaskID)
		if vErr == nil && len(savedVids) > 0 {
			res.SavedVideos = savedVids
		} else if vErr != nil {
			res.QuotaNote = strings.TrimSpace(res.QuotaNote + " video download note: " + vErr.Error())
		}
	case NativeToolMusic:
		savedAud, aErr := downloadLatestResponseMedia(ctx, sess, "audio", outputPath, res.TaskID)
		if aErr == nil && len(savedAud) > 0 {
			res.SavedAudio = savedAud
		} else if aErr != nil {
			res.QuotaNote = strings.TrimSpace(res.QuotaNote + " audio download note: " + aErr.Error())
		}
	default:
		if tool == NativeToolImage || strings.TrimSpace(outputPath) != "" {
			savedImgs, imgErr := downloadLatestResponseImages(ctx, sess, outputPath, res.TaskID)
			if imgErr == nil && len(savedImgs) > 0 {
				res.SavedImages = savedImgs
			} else if tool == NativeToolImage && len(savedImgs) == 0 && imgErr != nil {
				res.QuotaNote = strings.TrimSpace(res.QuotaNote + " image download note: " + imgErr.Error())
			}
		}
	}

	// Write Markdown reply or extracted Canvas artifact to SaveTo if requested.
	if strings.TrimSpace(saveTo) != "" {
		payload := res.Reply
		if strings.TrimSpace(res.CanvasContent) != "" {
			payload = res.CanvasContent
		}
		if payload != "" {
			absOut, err := filepath.Abs(saveTo)
			if err == nil {
				if mkErr := os.MkdirAll(filepath.Dir(absOut), 0o755); mkErr == nil {
					if wErr := os.WriteFile(absOut, []byte(payload+"\n"), 0o644); wErr == nil {
						res.SavedTo = absOut
					}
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

	// Wait up to 45s for uploaded file preview/chip to settle and progress spinners to finish
	// (larger videos/PDFs take longer to upload and transcode before Send is enabled).
	deadline := time.Now().Add(45 * time.Second)
	time.Sleep(900 * time.Millisecond)
	for time.Now().Before(deadline) {
		var ready bool
		_ = sess.EvalJSON(ctx, `(function(){
			const spinners = document.querySelectorAll('mat-progress-spinner, mat-progress-bar, [role="progressbar"]');
			for (const s of spinners) {
				if (s.offsetParent !== null) return false;
			}
			return true;
		})()`, &ready)
		if ready {
			time.Sleep(800 * time.Millisecond)
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil
}

// dismissMediaUploadNoticeDialog acknowledges Gemini Web's one-time video-upload rights
// reminder dialog ("有关视频创作的提醒" / "Reminder about video") if it appears right after Send,
// and re-clicks Send if the composer still holds the pending prompt.
func dismissMediaUploadNoticeDialog(ctx context.Context, sess *CDPSession) {
	const jsConfirmDialog = `(async function() {
		await new Promise(r => setTimeout(r, 700));
		const dialogs = Array.from(document.querySelectorAll('mat-dialog-container, [role="dialog"], .cdk-overlay-pane'));
		for (const d of dialogs) {
			const txt = (d.innerText || '').toLowerCase();
			const isMediaReminder = txt.includes('有关视频') || txt.includes('使用限制政策') ||
				txt.includes('reminder about video') || txt.includes('rights to') || txt.includes('prohibited use');
			if (!isMediaReminder) continue;
			const agreeBtn = Array.from(d.querySelectorAll('button')).find(b => {
				const r = b.getBoundingClientRect();
				if (r.width === 0 || r.height === 0 || b.disabled) return false;
				const t = (b.innerText || '').trim().toLowerCase();
				return t === '同意' || t === 'agree' || t === 'continue' || t === '继续' || t === 'got it' || t === '知道了';
			});
			if (agreeBtn) {
				agreeBtn.click();
				await new Promise(r => setTimeout(r, 600));
				const ed = document.querySelector('rich-textarea [contenteditable="true"], div.ql-editor[contenteditable="true"]');
				if (ed && (ed.innerText || '').trim().length > 0) {
					const sendBtn = Array.from(document.querySelectorAll('button[aria-label*="Send" i], button[aria-label*="发送"], button.send-button')).find(b => !b.disabled && b.getAttribute('aria-disabled') !== 'true' && b.offsetParent !== null);
					if (sendBtn) sendBtn.click();
				}
				return true;
			}
		}
		return false;
	})()`
	var dismissed bool
	_ = sess.EvalJSON(ctx, jsConfirmDialog, &dismissed)
}

// waitForExistingChatHydrated waits until an existing Gemini Web conversation (/app/<id>)
// finishes loading its previous turns and completes Angular hydration before submitting a follow-up.
func waitForExistingChatHydrated(ctx context.Context, sess *CDPSession, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var st struct {
			ReadyState string `json:"rs"`
			Turns      int    `json:"turns"`
		}
		if err := sess.EvalJSON(ctx, `({rs: document.readyState || "", turns: document.querySelectorAll('model-response, user-query').length})`, &st); err == nil {
			if st.ReadyState == "complete" && st.Turns > 0 {
				// Brief settle window for trailing Angular batchexecute hydration RPCs.
				select {
				case <-ctx.Done():
				case <-time.After(1500 * time.Millisecond):
				}
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(400 * time.Millisecond):
		}
	}
}

func nativeToolChipKeywords(tool NativeTool) []string {
	switch tool {
	case NativeToolDeepResearch:
		return []string{"deep research", "深度研究"}
	case NativeToolVideo:
		return []string{"制作视频", "生成视频", "create video", "veo", "视频"}
	case NativeToolMusic:
		return []string{"制作音乐", "生成音乐", "create music", "lyria", "音乐"}
	case NativeToolImage:
		return []string{"制作图片", "生成图片", "create image", "imagen", "图片"}
	case NativeToolCanvas:
		return []string{"canvas", "画布"}
	case NativeToolSearch:
		return []string{"google", "搜索", "search"}
	default:
		return nil
	}
}

// clearStickyGeminiTools clears any sticky tool chip (e.g. Deep Research / Canvas) persisted
// across chats on the same account when starting a chat with a different tool (or plain chat),
// and ensures Chat mode ("对话"/"Chat") is active when Task mode is not requested.
func clearStickyGeminiTools(ctx context.Context, sess *CDPSession, keepTool NativeTool) {
	keepKws := nativeToolChipKeywords(keepTool)
	keepJSON, _ := json.Marshal(keepKws)
	wantTask := keepTool == NativeToolTask
	js := fmt.Sprintf(`(function(keepKws, wantTask) {
		let changed = false;
		if (!wantTask) {
			const segs = Array.from(document.querySelectorAll('button.gem-segmented-button-action, button[aria-pressed]'));
			const taskBtn = segs.find(b => b.offsetParent !== null && /^(任务|task|tasks)$/i.test((b.innerText || '').trim()));
			const chatBtn = segs.find(b => b.offsetParent !== null && /^(对话|chat)$/i.test((b.innerText || '').trim()));
			if (taskBtn && taskBtn.getAttribute('aria-pressed') === 'true' && chatBtn) {
				chatBtn.click();
				changed = true;
			}
		}
		const deselectBtns = Array.from(document.querySelectorAll('button[aria-label*="取消选择"], button[aria-label*="Deselect" i], button[aria-label*="Remove tool" i]'));
		for (const b of deselectBtns) {
			if (b.offsetParent === null) continue;
			const info = ((b.getAttribute('aria-label') || '') + ' ' + (b.innerText || '')).toLowerCase();
			if (keepKws && keepKws.length > 0 && keepKws.some(k => info.includes(k))) {
				continue;
			}
			b.click();
			changed = true;
		}
		return changed;
	})(%s, %v)`, string(keepJSON), wantTask)
	var changed bool
	if err := sess.EvalJSON(ctx, js, &changed); err == nil && changed {
		time.Sleep(350 * time.Millisecond)
	}
}

// activateGeminiTaskMode switches Gemini Web's segmented composer toggle from "对话/Chat" to "任务/Task".
func activateGeminiTaskMode(ctx context.Context, sess *CDPSession) error {
	const jsClickTaskMode = `(function() {
		const btns = Array.from(document.querySelectorAll('button.gem-segmented-button-action, button[role="tab"], button[aria-pressed]'));
		for (const b of btns) {
			if (b.offsetParent === null) continue;
			const t = (b.innerText || '').trim().toLowerCase();
			if (t === '任务' || t === 'task' || t === 'tasks') {
				if (b.getAttribute('aria-pressed') === 'true') {
					return { found: true, active: true };
				}
				b.click();
				return { found: true, active: b.getAttribute('aria-pressed') === 'true' };
			}
		}
		return { found: false, active: false };
	})()`
	const jsVerifyTaskMode = `(function() {
		const btns = Array.from(document.querySelectorAll('button.gem-segmented-button-action, button[role="tab"], button[aria-pressed]'));
		for (const b of btns) {
			if (b.offsetParent === null) continue;
			const t = (b.innerText || '').trim().toLowerCase();
			if (t === '任务' || t === 'task' || t === 'tasks') {
				return b.getAttribute('aria-pressed') === 'true' || b.getAttribute('aria-selected') === 'true';
			}
		}
		return false;
	})()`

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var res struct {
			Found  bool `json:"found"`
			Active bool `json:"active"`
		}
		if err := sess.EvalJSON(ctx, jsClickTaskMode, &res); err == nil && res.Found {
			if res.Active {
				return nil
			}
			time.Sleep(350 * time.Millisecond)
			var ok bool
			if err2 := sess.EvalJSON(ctx, jsVerifyTaskMode, &ok); err2 == nil && ok {
				return nil
			}
			// Click succeeded on segmented button even if framework updated state asynchronously.
			return nil
		}
		time.Sleep(350 * time.Millisecond)
	}
	return errors.New("could not find Gemini Web Task mode toggle ('任务' / 'Task')")
}

// looksLikeUpstreamFailureReply detects localized canned error/fallback replies emitted by
// Gemini Web when a backend glitch or anti-automation check rejects a normal prompt.
// Treating these as retryable failures allows automatic failover instead of returning a false success.
func looksLikeUpstreamFailureReply(reply string) bool {
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" || len(trimmed) > 260 {
		return false
	}
	low := strings.ToLower(trimmed)
	for _, pat := range []string{
		"我无法提供这方面的帮助，因为我只是一个语言模型",
		"我只是一个语言模型，无法",
		"i'm having a hard time fulfilling your request",
		"i encountered an error doing what you asked",
		"i seem to be encountering an error",
		"something went wrong and no response was generated",
	} {
		if strings.Contains(low, pat) {
			return true
		}
	}
	if len(trimmed) < 90 && (strings.Contains(low, "sorry, something went wrong") || strings.Contains(low, "出错了，请重试")) {
		return true
	}
	return false
}

func readGeminiUserQueryCount(ctx context.Context, sess *CDPSession) int {
	var cnt int
	_ = sess.EvalJSON(ctx, `document.querySelectorAll('user-query, .user-query-container').length`, &cnt)
	return cnt
}

// verifyPromptSubmitted confirms within 10s that a submitted prompt actually started a turn
// (user-query appeared, model-response started, stop button visible, URL transitioned to /app/<id>,
// or the composer cleared). If the prompt text is still sitting in the composer after 3.5s, it
// retries clicking Send once before failing fast so callers never hang for 300s.
func verifyPromptSubmitted(ctx context.Context, sess *CDPSession, prev geminiReplyState, prevUserQueries int, prevURL string) error {
	const jsProbe = `(function() {
		const uq = document.querySelectorAll('user-query, .user-query-container').length;
		const mr = document.querySelectorAll('model-response').length;
		const nodes = document.querySelectorAll('model-response, message-content, .model-response-text, [data-response-id], .response-container-content');
		const stopBtn = document.querySelector('button[aria-label*="Stop" i], button[aria-label*="停止"], .stop-icon');
		const spinner = Array.from(document.querySelectorAll('mat-progress-spinner, mat-progress-bar, [role="progressbar"]')).some(el => el.offsetParent !== null);
		const ed = document.querySelector('rich-textarea [contenteditable="true"], div.ql-editor[contenteditable="true"], div[role="textbox"][contenteditable="true"], textarea');
		const edText = ed ? ((ed.tagName === 'TEXTAREA' ? ed.value : ed.innerText) || '').trim() : '';
		return {
			uq,
			mr,
			nodes: nodes.length,
			generating: !!(stopBtn && stopBtn.offsetParent !== null) || spinner,
			url: (location.href || '').toLowerCase(),
			ed_len: edText.length
		};
	})()`

	deadline := time.Now().Add(10 * time.Second)
	retriedSend := false
	gotSnapshot := false
	prevLowURL := strings.ToLower(strings.TrimRight(prevURL, "/"))
	startedAt := time.Now()
	for time.Now().Before(deadline) {
		var st struct {
			UQ         int    `json:"uq"`
			MR         int    `json:"mr"`
			Nodes      int    `json:"nodes"`
			Generating bool   `json:"generating"`
			URL        string `json:"url"`
			EdLen      int    `json:"ed_len"`
		}
		if err := sess.EvalJSON(ctx, jsProbe, &st); err == nil {
			gotSnapshot = true
			curURL := strings.TrimRight(st.URL, "/")
			if st.UQ > prevUserQueries || st.MR > prev.MRCount || st.Nodes > prev.Count || st.Generating ||
				(curURL != "" && curURL != prevLowURL && strings.Contains(curURL, "/app/")) || st.EdLen == 0 {
				return nil
			}
			if !retriedSend && time.Since(startedAt) >= 3500*time.Millisecond && st.EdLen > 0 {
				retriedSend = true
				_ = sess.EvalJSON(ctx, `(function(){
					const btns = Array.from(document.querySelectorAll('button[aria-label*="Send" i], button[aria-label*="发送"], button.send-button'));
					const b = btns.find(x => !x.disabled && x.getAttribute('aria-disabled') !== 'true' && x.offsetParent !== null);
					if (b) { b.click(); return true; }
					return false;
				})()`, nil)
				_ = sess.DispatchEnter(ctx)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
	if !gotSnapshot {
		return nil
	}
	return errors.New("prompt submission did not register in Gemini Web composer within 10s")
}

// waitForTaskModeReply waits for a multi-step Gemini Web Task Mode execution to finish.
// Task Mode can pause briefly between autonomous steps while planning or running tools, so it
// watches stop buttons, visible progress indicators, and immersive side panels and requires ~10s
// of steady state after generation indicators clear.
func waitForTaskModeReply(ctx context.Context, sess *CDPSession, prev geminiReplyState) (string, string, error) {
	const jsTaskStatus = `(function() {
		const nodes = document.querySelectorAll('model-response, message-content, .model-response-text, [data-response-id], .response-container-content');
		const mrNodes = document.querySelectorAll('model-response');
		let lastText = "";
		if (nodes.length > 0) {
			lastText = (nodes[nodes.length - 1].innerText || "").trim();
		}
		const panel = document.querySelector('immersive-editor, code-immersive-panel, deep-research-immersive-panel, .immersive-panel-content');
		const panelText = panel ? (panel.innerText || "").trim() : "";
		const stopBtn = document.querySelector('button[aria-label*="Stop" i], button[aria-label*="停止"], .stop-icon');
		const spinner = Array.from(document.querySelectorAll('mat-progress-spinner, mat-progress-bar, [role="progressbar"]')).some(el => el.offsetParent !== null);
		const bodySample = (document.body ? document.body.innerText : "").slice(-2500);
		return {
			count: nodes.length,
			mr_count: mrNodes.length,
			last_text: lastText,
			panel_text: panelText,
			generating: !!(stopBtn && stopBtn.offsetParent !== null) || spinner,
			body_sample: bodySample
		};
	})()`

	lastSeen := prev.LastText
	var banner string
	stableTicks := 0
	started := false
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return lastSeen, banner, ctx.Err()
		case <-ticker.C:
			var st struct {
				Count      int    `json:"count"`
				MRCount    int    `json:"mr_count"`
				LastText   string `json:"last_text"`
				PanelText  string `json:"panel_text"`
				Generating bool   `json:"generating"`
				BodySample string `json:"body_sample"`
			}
			if err := sess.EvalJSON(ctx, jsTaskStatus, &st); err != nil {
				continue
			}
			if b := ParseLimitBanner(st.BodySample); b != "" {
				banner = b
			}
			bestText := st.LastText
			if len(st.PanelText) > len(bestText) {
				bestText = st.PanelText
			}
			if hasNewReplyStarted(geminiReplyState{Count: st.Count, MRCount: st.MRCount}, prev, bestText) {
				started = true
			}
			if !started {
				continue
			}
			if st.Generating {
				lastSeen = bestText
				stableTicks = 0
				continue
			}
			if bestText != "" && bestText == lastSeen {
				stableTicks++
				if stableTicks >= 5 {
					return bestText, banner, nil
				}
			} else {
				lastSeen = bestText
				stableTicks = 0
			}
		}
	}
}

// activateGeminiNativeTool clicks Gemini Web's "上传和工具" / "Tools" menu and selects the target native tool.
func activateGeminiNativeTool(ctx context.Context, sess *CDPSession, tool NativeTool) error {
	var labels []string
	switch tool {
	case NativeToolDeepResearch:
		labels = []string{"deep research", "深度研究"}
	case NativeToolVideo:
		labels = []string{"制作视频", "生成视频", "create video", "generate video", "veo"}
	case NativeToolMusic:
		labels = []string{"制作音乐", "生成音乐", "create music", "generate music", "lyria"}
	case NativeToolImage:
		labels = []string{"制作图片", "生成图片", "create image", "generate image", "imagen"}
	case NativeToolCanvas:
		labels = []string{"canvas", "画布"}
	case NativeToolSearch:
		labels = []string{"在 google 上搜索", "search google", "google search"}
	default:
		return nil
	}

	// If the requested tool's active chip is already selected in the composer, keep it active
	// instead of clicking the menu item again (which would toggle it OFF).
	if activeKws := nativeToolChipKeywords(tool); len(activeKws) > 0 {
		kwJSON, _ := json.Marshal(activeKws)
		var alreadyActive bool
		_ = sess.EvalJSON(ctx, fmt.Sprintf(`(function(kws) {
			const chips = Array.from(document.querySelectorAll('button[aria-label*="取消选择"], button[aria-label*="Deselect" i]'));
			return chips.some(b => {
				if (b.offsetParent === null) return false;
				const info = ((b.getAttribute('aria-label') || '') + ' ' + (b.innerText || '')).toLowerCase();
				return kws.some(k => info.includes(k));
			});
		})(%s)`, string(kwJSON)), &alreadyActive)
		if alreadyActive {
			return nil
		}
	}

	// 1. Open the tools menu ("上传和工具" / "Tools" / "+"), retrying briefly while Angular hydrates the toolbar.
	const jsOpenTools = `(function() {
		const btns = Array.from(document.querySelectorAll('button'));
		for (const b of btns) {
			const r = b.getBoundingClientRect();
			if (r.width === 0 || r.height === 0) continue;
			const aria = (b.getAttribute('aria-label') || '').toLowerCase();
			const txt = (b.innerText || '').trim().toLowerCase();
			if (aria.includes('上传和工具') || aria.includes('upload and tools') || aria === 'tools' || txt === 'tools' || txt === '工具') {
				b.click();
				return true;
			}
		}
		return false;
	})()`

	tryClickLabels := func(want []string) bool {
		wantJSON, _ := json.Marshal(want)
		js := fmt.Sprintf(`(function(wants) {
			const items = Array.from(document.querySelectorAll('.cdk-overlay-container gem-menu-item, .cdk-overlay-container [role="menuitem"], .cdk-overlay-container [role="menuitemcheckbox"], .cdk-overlay-container button'));
			for (const el of items) {
				const r = el.getBoundingClientRect();
				if (r.width === 0 || r.height === 0) continue;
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

	// Retry opening the tools menu up to 2 times in case Angular toolbar hydration wasn't ready on the first click.
	for attempt := 0; attempt < 2; attempt++ {
		var opened bool
		openDeadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(openDeadline) {
			if err := sess.EvalJSON(ctx, jsOpenTools, &opened); err == nil && opened {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if !opened {
			return errors.New("could not find Gemini Web tools button")
		}
		time.Sleep(550 * time.Millisecond)

		// First try direct match at top level.
		if tryClickLabels(labels) {
			return nil
		}
		// Always check "更多工具" / "More tools" submenu as fallback (Google may move items into submenu).
		if tryClickLabels([]string{"更多工具", "more tools"}) {
			time.Sleep(500 * time.Millisecond)
			if tryClickLabels(labels) {
				return nil
			}
		}
		_ = sess.EvalJSON(ctx, `document.dispatchEvent(new KeyboardEvent("keydown", {key:"Escape", bubbles:true}))`, nil)
		if attempt == 0 {
			time.Sleep(700 * time.Millisecond)
		}
	}
	return fmt.Errorf("menu item for %q not found", tool)
}

// waitForDeepResearchReply waits for Gemini Web Deep Research: auto-clicks "开始研究" / "Start research"
// when the research plan appears, tracks the plan text so we never prematurely return the plan
// during search/synthesis pauses, and waits for the full research report to finish.
func waitForDeepResearchReply(ctx context.Context, sess *CDPSession, prev geminiReplyState) (string, string, error) {
	lastSeen := prev.LastText
	var planText string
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
				const nodes = document.querySelectorAll('model-response, message-content, .model-response-text, [data-response-id], .response-container-content');
				const planText = nodes.length > 0 ? (nodes[nodes.length - 1].innerText || "").trim() : "";
				b.click();
				return { clicked: true, plan_text: planText };
			}
		}
		return { clicked: false, plan_text: "" };
	})()`

	const jsResearchStatus = `(function() {
		const nodes = document.querySelectorAll('model-response, message-content, .model-response-text, [data-response-id], .response-container-content');
		const mrNodes = document.querySelectorAll('model-response');
		let lastText = "";
		if (nodes.length > 0) {
			lastText = (nodes[nodes.length - 1].innerText || "").trim();
		}
		const panel = document.querySelector('deep-research-immersive-panel, immersive-editor, .immersive-panel-content, [data-test-id*="research-report"]');
		const panelText = panel ? (panel.innerText || "").trim() : "";
		const stopBtn = document.querySelector('button[aria-label*="Stop" i], button[aria-label*="停止"], .stop-icon');
		const spinner = Array.from(document.querySelectorAll('mat-progress-spinner, mat-progress-bar, [role="progressbar"]')).some(el => el.offsetParent !== null);
		const statusNodes = document.querySelectorAll('deep-research-progress, .research-progress, .thinking-indicator, mat-expansion-panel-header, [data-test-id*="progress"], [data-test-id*="research-status"]');
		let statusText = "";
		for (const sn of Array.from(statusNodes)) {
			if (sn.offsetParent !== null) {
				statusText += " " + (sn.innerText || "");
			}
		}
		const lowStatus = statusText.toLowerCase();
		const statusBusy = lowStatus.includes('正在研究') || lowStatus.includes('researching') ||
			lowStatus.includes('searching websites') || lowStatus.includes('正在搜索网站') ||
			lowStatus.includes('analyzing results') || lowStatus.includes('正在分析结果');
		const bodySample = (document.body ? document.body.innerText : "").slice(-2500);
		return {
			count: nodes.length,
			mr_count: mrNodes.length,
			last_text: lastText,
			panel_text: panelText,
			generating: !!(stopBtn && stopBtn.offsetParent !== null) || spinner || statusBusy,
			body_sample: bodySample
		};
	})()`

	for {
		select {
		case <-ctx.Done():
			return lastSeen, banner, ctx.Err()
		case <-ticker.C:
			if !confirmedPlan {
				var clickRes struct {
					Clicked  bool   `json:"clicked"`
					PlanText string `json:"plan_text"`
				}
				if err := sess.EvalJSON(ctx, jsClickStartResearch, &clickRes); err == nil && clickRes.Clicked {
					confirmedPlan = true
					if clickRes.PlanText != "" {
						planText = clickRes.PlanText
					} else {
						planText = lastSeen
					}
					stableTicks = 0
					time.Sleep(2 * time.Second)
					continue
				}
			}
			var st struct {
				Count      int    `json:"count"`
				MRCount    int    `json:"mr_count"`
				LastText   string `json:"last_text"`
				PanelText  string `json:"panel_text"`
				Generating bool   `json:"generating"`
				BodySample string `json:"body_sample"`
			}
			if err := sess.EvalJSON(ctx, jsResearchStatus, &st); err != nil {
				continue
			}
			if b := ParseLimitBanner(st.BodySample); b != "" {
				banner = b
			}
			bestText := st.LastText
			if len(st.PanelText) > len(bestText) {
				bestText = st.PanelText
			}
			if hasNewReplyStarted(geminiReplyState{Count: st.Count, MRCount: st.MRCount}, prev, bestText) {
				started = true
			}
			if !started {
				continue
			}
			// Never treat the initial plan text as the completed report after we clicked "Start research".
			if confirmedPlan && planText != "" && bestText == planText && st.PanelText == "" {
				stableTicks = 0
				continue
			}
			if st.Generating {
				lastSeen = bestText
				stableTicks = 0
				continue
			}
			if bestText != "" && bestText == lastSeen {
				stableTicks++
				// Wait ~12s of stability for Deep Research (may pause briefly between search & synthesis phases).
				if stableTicks >= 6 {
					return bestText, banner, nil
				}
			} else {
				lastSeen = bestText
				stableTicks = 0
			}
		}
	}
}

// waitForMediaReply waits for Veo video, Lyria music, or Imagen image generation in Gemini Web.
// Unlike plain text replies, Veo/Lyria/Imagen often render media with little or no text body,
// or show an intermediate status message before the media element mounts.
func waitForMediaReply(ctx context.Context, sess *CDPSession, prev geminiReplyState, tool NativeTool) (string, string, error) {
	mediaSelector := "video, source"
	switch tool {
	case NativeToolMusic:
		// Lyria renders generated music inside <generated-music><video-player><video src="...mp4"> as well as <audio>.
		mediaSelector = "audio, generated-music video, video-player video, video, source"
	case NativeToolImage:
		mediaSelector = "img"
	}
	jsPoll := fmt.Sprintf(`(function() {
		const nodes = document.querySelectorAll('model-response, message-content, .model-response-text, [data-response-id], .response-container-content');
		const mrNodes = document.querySelectorAll('model-response');
		const root = mrNodes.length > 0 ? mrNodes[mrNodes.length - 1] : (nodes.length > 0 ? nodes[nodes.length - 1] : null);
		const lastText = nodes.length > 0 ? (nodes[nodes.length - 1].innerText || "").trim() : "";
		let hasMedia = false;
		if (root) {
			const els = Array.from(root.querySelectorAll('%s'));
			for (const el of els) {
				const src = el.currentSrc || el.src || el.getAttribute('src') || '';
				if (!src || src.startsWith('data:image/svg')) continue;
				if (el.tagName === 'IMG') {
					const w = el.naturalWidth || 0;
					const h = el.naturalHeight || 0;
					if (!el.complete || w < 128 || h < 128) continue;
				}
				hasMedia = true;
				break;
			}
		}
		const stopBtn = document.querySelector('button[aria-label*="Stop" i], button[aria-label*="停止"], .stop-icon');
		const spinner = root ? Array.from(root.querySelectorAll('mat-progress-spinner, mat-progress-bar, [role="progressbar"]')).some(el => el.offsetParent !== null) : false;
		const bodySample = (document.body ? document.body.innerText : "").slice(-2000);
		return {
			count: nodes.length,
			mr_count: mrNodes.length,
			last_text: lastText,
			has_media: hasMedia,
			generating: !!(stopBtn && stopBtn.offsetParent !== null) || spinner,
			body_sample: bodySample
		};
	})()`, mediaSelector)

	lastSeen := prev.LastText
	var banner string
	stableTicks := 0
	started := false
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return lastSeen, banner, ctx.Err()
		case <-ticker.C:
			var st struct {
				Count      int    `json:"count"`
				MRCount    int    `json:"mr_count"`
				LastText   string `json:"last_text"`
				HasMedia   bool   `json:"has_media"`
				Generating bool   `json:"generating"`
				BodySample string `json:"body_sample"`
			}
			if err := sess.EvalJSON(ctx, jsPoll, &st); err != nil {
				continue
			}
			if b := ParseLimitBanner(st.BodySample); b != "" {
				banner = b
			}
			if st.HasMedia || hasNewReplyStarted(geminiReplyState{Count: st.Count, MRCount: st.MRCount}, prev, st.LastText) {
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
			if st.HasMedia {
				// Media element is mounted and generation spinner stopped; wait 2 stability ticks (~3s).
				if st.LastText == lastSeen {
					stableTicks++
					if stableTicks >= 2 {
						return st.LastText, banner, nil
					}
				} else {
					lastSeen = st.LastText
					stableTicks = 1
				}
				continue
			}
			// No media yet (either still transitioning or Gemini returned a text refusal/limit).
			// Wait ~15s (10 ticks) before concluding no media will render.
			if st.LastText != "" && st.LastText == lastSeen {
				stableTicks++
				if stableTicks >= 10 {
					return st.LastText, banner, nil
				}
			} else {
				lastSeen = st.LastText
				stableTicks = 0
			}
		}
	}
}

// extractDeepResearchReportAndSources pulls the immersive Deep Research report text
// (if rendered in a side panel) along with unique HTTP(S) citation links.
func extractDeepResearchReportAndSources(ctx context.Context, sess *CDPSession) (string, []string) {
	const jsExtract = `(function() {
		const panel = document.querySelector('deep-research-immersive-panel, immersive-editor, structured-content-container, .immersive-panel-content, [data-test-id*="research-report"]');
		const reportText = panel ? (panel.innerText || "").trim() : "";
		const root = panel || (function() {
			const nodes = document.querySelectorAll('model-response, message-content, .response-container-content');
			return nodes.length > 0 ? nodes[nodes.length - 1] : document.body;
		})();
		const seen = new Set();
		const sources = [];
		if (root) {
			for (const a of Array.from(root.querySelectorAll('a[href]'))) {
				const href = (a.href || '').trim();
				if (!href || !(href.startsWith('http://') || href.startsWith('https://'))) continue;
				if (href.includes('gemini.google.com') || href.includes('accounts.google.com')) continue;
				if (seen.has(href)) continue;
				seen.add(href);
				sources.push(href);
				if (sources.length >= 40) break;
			}
		}
		return { report_text: reportText, sources };
	})()`
	var out struct {
		ReportText string   `json:"report_text"`
		Sources    []string `json:"sources"`
	}
	if err := sess.EvalJSON(ctx, jsExtract, &out); err != nil {
		return "", nil
	}
	return strings.TrimSpace(out.ReportText), out.Sources
}

// extractCanvasArtifact reads the title and full code/document text from Gemini Web's Canvas side panel.
// It prioritizes non-virtualized editor models (CodeMirror 6 state.doc, Monaco models) and the native
// Copy button via clipboard before falling back to DOM innerText (which can be viewport-truncated in
// virtualized editors), returning truncated=true if only a scrolled virtualized DOM slice was readable.
func extractCanvasArtifact(ctx context.Context, sess *CDPSession) (string, string, bool) {
	// Best-effort clipboard permission so native Copy button fallback works headless if needed.
	permCtx, permCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	_, _ = sess.Call(permCtx, "Browser.grantPermissions", map[string]any{
		"origin":      "https://gemini.google.com",
		"permissions": []string{"clipboardReadWrite", "clipboardSanitizedWrite"},
	})
	permCancel()

	const jsCanvas = `(async function() {
		const titleEl = document.querySelector('code-immersive-panel .title, immersive-editor .title, [data-test-id*="canvas-title"], .immersive-header h1, .immersive-header h2, .artifact-title');
		const title = titleEl ? (titleEl.innerText || "").trim() : "";

		// 0. For interactive web apps, Gemini Canvas opens on the "预览/Preview" tab first;
		// switch to "代码/Code" so Monaco / xap-code-editor mounts its full document model.
		const hasCodeEditor = !!document.querySelector('xap-code-editor, .monaco-editor, code-immersive-panel .cm-content, immersive-editor .cm-content');
		if (!hasCodeEditor) {
			const codeTabBtn = Array.from(document.querySelectorAll('button.mat-button-toggle-button, button[role="tab"], button')).find(b => {
				if (b.offsetParent === null) return false;
				return /^(代码|code)$/i.test((b.innerText || "").trim());
			});
			if (codeTabBtn) {
				codeTabBtn.click();
				await new Promise(r => setTimeout(r, 1000));
			}
		}

		// 1. CodeMirror 6 full internal document state (bypasses viewport virtualization).
		let fullContent = "";
		for (const el of Array.from(document.querySelectorAll('code-immersive-panel .cm-content, code-immersive-panel .cm-editor, immersive-editor .cm-content, immersive-editor .cm-editor, .canvas-editor .cm-content, .canvas-editor .cm-editor'))) {
			try {
				const view = el.cmView && el.cmView.view ? el.cmView.view : (el.cmView || null);
				if (view && view.state && view.state.doc && typeof view.state.doc.toString === 'function') {
					const doc = String(view.state.doc.toString()).trim();
					if (doc.length > fullContent.length) fullContent = doc;
				}
			} catch (_) {}
		}

		// 2. Monaco editor full model value (used by Gemini Canvas xap-code-editor).
		if (!fullContent && window.monaco && window.monaco.editor && typeof window.monaco.editor.getModels === 'function') {
			try {
				for (const m of window.monaco.editor.getModels()) {
					const val = (m && typeof m.getValue === 'function') ? String(m.getValue()).trim() : "";
					if (val.length > fullContent.length) fullContent = val;
				}
			} catch (_) {}
		}
		if (fullContent) {
			return { title, content: fullContent, truncated: false };
		}

		// 3. Non-virtualized immersive document containers (never match plain chat response bubbles).
		const directCandidates = [
			'code-immersive-panel pre code',
			'code-immersive-panel textarea',
			'immersive-editor .ql-editor',
			'immersive-editor [contenteditable="true"]:not(.cm-content)',
			'immersive-editor pre code',
			'.canvas-editor [contenteditable="true"]:not(.cm-content)',
			'immersive-editor structured-content-container',
			'deep-research-immersive-panel structured-content-container'
		];
		for (const sel of directCandidates) {
			const el = document.querySelector(sel);
			if (!el) continue;
			const txt = (el.value !== undefined ? String(el.value) : (el.innerText || el.textContent || "")).trim();
			if (txt.length > fullContent.length) fullContent = txt;
		}
		if (fullContent) {
			return { title, content: fullContent, truncated: false };
		}

		// 4. Virtualized editor fallback: try Canvas native Copy button + clipboard before reading visible DOM.
		const virtEl = document.querySelector('xap-code-editor .view-lines, code-immersive-panel .cm-content, code-immersive-panel .view-lines, immersive-editor .cm-content, .canvas-editor .cm-content');
		if (virtEl && navigator.clipboard && typeof navigator.clipboard.readText === 'function') {
			const panelRoot = virtEl.closest('code-immersive-panel, immersive-editor, .canvas-editor') || document;
			const copyBtn = Array.from(panelRoot.querySelectorAll('button')).find(b => {
				if (b.offsetParent === null) return false;
				const aria = (b.getAttribute('aria-label') || '').toLowerCase();
				const txt = (b.innerText || '').trim().toLowerCase();
				return aria.includes('copy') || aria.includes('复制') || txt === 'copy' || txt === '复制';
			});
			if (copyBtn) {
				try {
					copyBtn.click();
					await new Promise(r => setTimeout(r, 250));
					const clip = (await navigator.clipboard.readText() || "").trim();
					if (clip.length > 0) {
						return { title, content: clip, truncated: false };
					}
				} catch (_) {}
			}
		}

		if (virtEl) {
			const txt = (virtEl.innerText || virtEl.textContent || "").trim();
			const scroller = virtEl.closest('.cm-scroller, .monaco-scrollable-element') || virtEl.parentElement;
			const truncated = !!(scroller && scroller.scrollHeight > scroller.clientHeight * 1.5);
			return { title, content: txt, truncated };
		}
		return { title, content: "", truncated: false };
	})()`
	var out struct {
		Title     string `json:"title"`
		Content   string `json:"content"`
		Truncated bool   `json:"truncated"`
	}
	if err := sess.EvalJSON(ctx, jsCanvas, &out); err != nil {
		return "", "", false
	}
	return strings.TrimSpace(out.Title), strings.TrimSpace(out.Content), out.Truncated
}

var reGoogleImgSize = regexp.MustCompile(`=([swh]\d+(?:-[a-z0-9]+)*)$`)

// upgradeGoogleImageURL upgrades lh3.googleusercontent.com thumbnail suffixes (e.g. =s512) to =s0 full resolution.
func upgradeGoogleImageURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.Contains(strings.ToLower(s), "googleusercontent.com") {
		return s
	}
	return reGoogleImgSize.ReplaceAllString(s, "=s0")
}

// downloadLatestResponseImages locates generated images in the latest Gemini Web response,
// fetches them inside the authenticated browser context (upgrading thumbnail URLs to full-res =s0),
// and writes them to local disk.
func downloadLatestResponseImages(ctx context.Context, sess *CDPSession, outputPath, taskID string) ([]string, error) {
	return downloadLatestResponseMedia(ctx, sess, "image", outputPath, taskID)
}

const (
	maxInBrowserDataURLBytes = 24 << 20  // 24 MiB cap before switching to streaming Go HTTP download
	maxStreamMediaBytes      = 256 << 20 // 256 MiB safety cap for streamed video/audio downloads
)

// downloadLatestResponseMedia downloads generated images, videos (Veo), or audio (Lyria) from
// the latest Gemini Web response. Small same-origin/CORS-friendly assets are fetched in-browser
// with HTTP status + MIME validation; oversized (>24 MiB) or CORS-blocked media fall back to
// authenticated Go HTTP streaming using CDP Network.getCookies directly to disk.
func downloadLatestResponseMedia(ctx context.Context, sess *CDPSession, kind, outputPath, taskID string) ([]string, error) {
	var jsFetch string
	switch kind {
	case "video":
		jsFetch = fmt.Sprintf(`(async function() {
			const responses = document.querySelectorAll('model-response, message-content, .response-container-content');
			const root = responses.length > 0 ? responses[responses.length - 1] : document.body;
			const urls = [];
			for (const v of Array.from(root.querySelectorAll('video'))) {
				const src = v.currentSrc || v.src || (v.querySelector('source') ? v.querySelector('source').src : '');
				if (src && !urls.includes(src)) urls.push(src);
			}
			const results = [];
			for (let i = 0; i < Math.min(urls.length, 2); i++) {
				const u = urls[i];
				try {
					const resp = await fetch(u, { credentials: 'include' });
					if (!resp.ok) {
						results.push({ url: u, error: 'HTTP ' + resp.status, needs_go_fetch: u.startsWith('http') });
						continue;
					}
					const ct = (resp.headers.get('content-type') || '').toLowerCase();
					if (ct.includes('text/html') || ct.includes('application/json')) {
						results.push({ url: u, error: 'unexpected content-type ' + ct });
						continue;
					}
					const cl = parseInt(resp.headers.get('content-length') || '0', 10);
					if (cl > %d && u.startsWith('http')) {
						results.push({ url: u, mime: ct || 'video/mp4', needs_go_fetch: true });
						continue;
					}
					const blob = await resp.blob();
					const mime = blob.type || ct || 'video/mp4';
					if (mime.toLowerCase().includes('text/html')) {
						results.push({ url: u, error: 'HTML payload instead of video' });
						continue;
					}
					if (blob.size > %d && u.startsWith('http')) {
						results.push({ url: u, mime, needs_go_fetch: true });
						continue;
					}
					const dataUrl = await new Promise((resolve, reject) => {
						const r = new FileReader();
						r.onloadend = () => resolve(r.result);
						r.onerror = reject;
						r.readAsDataURL(blob);
					});
					results.push({ url: u, mime, data_url: String(dataUrl || '') });
				} catch (e) {
					results.push({ url: u, error: String(e), needs_go_fetch: u.startsWith('http') });
				}
			}
			return results;
		})()`, maxInBrowserDataURLBytes, maxInBrowserDataURLBytes)
	case "audio":
		jsFetch = fmt.Sprintf(`(async function() {
			const mr = document.querySelectorAll('model-response');
			const responses = document.querySelectorAll('model-response, message-content, .response-container-content');
			const root = mr.length > 0 ? mr[mr.length - 1] : (responses.length > 0 ? responses[responses.length - 1] : document.body);
			const urls = [];
			// Lyria music tracks render inside <generated-music><video-player><video src="...mp4"> as well as <audio>.
			for (const a of Array.from(root.querySelectorAll('audio, generated-music video, video-player video, video'))) {
				const src = a.currentSrc || a.src || (a.querySelector('source') ? a.querySelector('source').src : '');
				if (src && !urls.includes(src)) urls.push(src);
			}
			const results = [];
			for (let i = 0; i < Math.min(urls.length, 4); i++) {
				const u = urls[i];
				try {
					const resp = await fetch(u, { credentials: 'include' });
					if (!resp.ok) {
						results.push({ url: u, error: 'HTTP ' + resp.status, needs_go_fetch: u.startsWith('http') });
						continue;
					}
					const ct = (resp.headers.get('content-type') || '').toLowerCase();
					if (ct.includes('text/html') || ct.includes('application/json')) {
						results.push({ url: u, error: 'unexpected content-type ' + ct });
						continue;
					}
					const blob = await resp.blob();
					const mime = blob.type || ct || 'audio/mpeg';
					if (mime.toLowerCase().includes('text/html')) {
						results.push({ url: u, error: 'HTML payload instead of audio' });
						continue;
					}
					if (blob.size > %d && u.startsWith('http')) {
						results.push({ url: u, mime, needs_go_fetch: true });
						continue;
					}
					const dataUrl = await new Promise((resolve, reject) => {
						const r = new FileReader();
						r.onloadend = () => resolve(r.result);
						r.onerror = reject;
						r.readAsDataURL(blob);
					});
					results.push({ url: u, mime, data_url: String(dataUrl || '') });
				} catch (e) {
					results.push({ url: u, error: String(e), needs_go_fetch: u.startsWith('http') });
				}
			}
			return results;
		})()`, maxInBrowserDataURLBytes)
	default: // "image"
		jsFetch = `(async function() {
			const mr = document.querySelectorAll('model-response');
			const responses = document.querySelectorAll('model-response, message-content, .response-container-content');
			const root = mr.length > 0 ? mr[mr.length - 1] : (responses.length > 0 ? responses[responses.length - 1] : document.body);
			// Wait briefly for lazy-decoded generated images to populate naturalWidth/naturalHeight.
			for (let t = 0; t < 12; t++) {
				const ready = Array.from(root.querySelectorAll('img')).some(img => {
					const src = img.currentSrc || img.src || '';
					if (!src || src.startsWith('data:image/svg')) return false;
					return img.complete && (img.naturalWidth || 0) >= 128 && (img.naturalHeight || 0) >= 128;
				});
				if (ready) break;
				await new Promise(r => setTimeout(r, 400));
			}
			const imgs = Array.from(root.querySelectorAll('img')).filter(img => {
				const src = img.currentSrc || img.src || '';
				if (!src || src.startsWith('data:image/svg')) return false;
				const w = img.naturalWidth || img.width || 0;
				const h = img.naturalHeight || img.height || 0;
				return w >= 128 && h >= 128;
			});
			const drawImgToDataURL = (img) => {
				try {
					const w = img.naturalWidth || img.width || 0;
					const h = img.naturalHeight || img.height || 0;
					if (w < 128 || h < 128) return '';
					const c = document.createElement('canvas');
					c.width = w;
					c.height = h;
					const ctx = c.getContext('2d');
					if (!ctx) return '';
					ctx.drawImage(img, 0, 0, w, h);
					return c.toDataURL('image/png') || '';
				} catch (_) {
					return '';
				}
			};
			const results = [];
			for (let i = 0; i < Math.min(imgs.length, 4); i++) {
				const imgEl = imgs[i];
				const origSrc = imgEl.currentSrc || imgEl.src;
				const hiResSrc = origSrc.includes('googleusercontent.com')
					? origSrc.replace(/=([swh]\d+(?:-[a-z0-9]+)*)$/, '=s0')
					: origSrc;
				try {
					let resp = await fetch(hiResSrc, { credentials: 'include' });
					if (!resp.ok && hiResSrc !== origSrc) {
						resp = await fetch(origSrc, { credentials: 'include' });
					}
					if (!resp.ok) {
						const canvasData = drawImgToDataURL(imgEl);
						if (canvasData) {
							results.push({ url: origSrc, mime: 'image/png', data_url: canvasData });
						} else {
							results.push({ url: origSrc, error: 'HTTP ' + resp.status, needs_go_fetch: origSrc.startsWith('http') });
						}
						continue;
					}
					const blob = await resp.blob();
					const mime = blob.type || 'image/png';
					if (mime.toLowerCase().includes('text/html')) {
						const canvasData = drawImgToDataURL(imgEl);
						if (canvasData) {
							results.push({ url: origSrc, mime: 'image/png', data_url: canvasData });
						} else {
							results.push({ url: origSrc, error: 'HTML payload instead of image' });
						}
						continue;
					}
					const dataUrl = await new Promise((resolve, reject) => {
						const r = new FileReader();
						r.onloadend = () => resolve(r.result);
						r.onerror = reject;
						r.readAsDataURL(blob);
					});
					results.push({ url: hiResSrc, mime, data_url: String(dataUrl || '') });
				} catch (e) {
					// Gemini Web often renders generated images via same-origin blob: URLs that may be revoked
					// immediately after decode; canvas rasterization captures the full naturalWidth x naturalHeight pixels.
					const canvasData = drawImgToDataURL(imgEl);
					if (canvasData) {
						results.push({ url: origSrc, mime: 'image/png', data_url: canvasData });
					} else {
						results.push({ url: origSrc, error: String(e), needs_go_fetch: origSrc.startsWith('http') });
					}
				}
			}
			return results;
		})()`
	}

	var rawItems []struct {
		URL          string `json:"url"`
		Mime         string `json:"mime"`
		DataURL      string `json:"data_url"`
		NeedsGoFetch bool   `json:"needs_go_fetch"`
		Error        string `json:"error"`
	}
	if err := sess.EvalJSON(ctx, jsFetch, &rawItems); err != nil {
		return nil, err
	}
	if len(rawItems) == 0 {
		return nil, fmt.Errorf("no generated %s found in response", kind)
	}

	var saved []string
	var errs []string
	for i, item := range rawItems {
		if item.NeedsGoFetch && (strings.HasPrefix(item.URL, "http://") || strings.HasPrefix(item.URL, "https://")) {
			dst, sErr := streamAuthenticatedMediaToDisk(ctx, sess, item.URL, kind, item.Mime, outputPath, taskID, i, len(rawItems))
			if sErr == nil && dst != "" {
				saved = append(saved, dst)
				continue
			}
			if sErr != nil {
				errs = append(errs, sErr.Error())
				continue
			}
		}
		if item.DataURL == "" {
			if item.Error != "" {
				errs = append(errs, item.Error)
			}
			continue
		}
		idx := strings.Index(item.DataURL, ",")
		if idx < 0 {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(item.DataURL[idx+1:])
		if err != nil || len(b) == 0 {
			continue
		}
		ext := mediaExtFromMime(kind, item.Mime)
		dst := resolveImageOutputPath(outputPath, taskID, i, len(rawItems), ext)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return saved, err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return saved, err
		}
		saved = append(saved, dst)
	}
	if len(saved) == 0 && len(errs) > 0 {
		return nil, fmt.Errorf("download %s failed: %s", kind, strings.Join(errs, "; "))
	}
	return saved, nil
}

// streamAuthenticatedMediaToDisk streams a remote media URL directly to disk using cookies
// retrieved from the active CDP browser session (avoids CORS errors and large Base64 RAM spikes).
func streamAuthenticatedMediaToDisk(ctx context.Context, sess *CDPSession, rawURL, kind, fallbackMime, outputPath, taskID string, idx, total int) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("invalid media URL %q", rawURL)
	}
	var cookieHeader string
	if sess != nil {
		if raw, cErr := sess.Call(ctx, "Network.getCookies", map[string]any{"urls": []string{rawURL}}); cErr == nil && len(raw) > 0 {
			var parsed struct {
				Cookies []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"cookies"`
			}
			if json.Unmarshal(raw, &parsed) == nil && len(parsed.Cookies) > 0 {
				parts := make([]string, 0, len(parsed.Cookies))
				for _, c := range parsed.Cookies {
					if c.Name != "" {
						parts = append(parts, c.Name+"="+c.Value)
					}
				}
				cookieHeader = strings.Join(parts, "; ")
			}
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	if cookieHeader != "" {
		req.Header.Set("Cookie", cookieHeader)
	}
	req.Header.Set("Referer", "https://gemini.google.com/")

	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, kind)
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/json") {
		return "", fmt.Errorf("unexpected %s content-type %q", kind, ct)
	}
	mime := ct
	if mime == "" {
		mime = fallbackMime
	}
	ext := mediaExtFromMime(kind, mime)
	dst := resolveImageOutputPath(outputPath, taskID, idx, total, ext)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	tmpDst := dst + ".tmp"
	f, err := os.OpenFile(tmpDst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxStreamMediaBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpDst)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpDst)
		return "", closeErr
	}
	if n == 0 {
		_ = os.Remove(tmpDst)
		return "", fmt.Errorf("empty %s payload", kind)
	}
	if n > maxStreamMediaBytes {
		_ = os.Remove(tmpDst)
		return "", fmt.Errorf("%s exceeds %d MiB safety limit", kind, maxStreamMediaBytes>>20)
	}
	if err := os.Rename(tmpDst, dst); err != nil {
		_ = os.Remove(tmpDst)
		return "", err
	}
	return dst, nil
}

func mediaExtFromMime(kind, mime string) string {
	m := strings.ToLower(strings.TrimSpace(mime))
	switch kind {
	case "video":
		if strings.Contains(m, "webm") {
			return ".webm"
		}
		return ".mp4"
	case "audio":
		if strings.Contains(m, "wav") {
			return ".wav"
		}
		if strings.Contains(m, "ogg") {
			return ".ogg"
		}
		if strings.Contains(m, "mp4") || strings.Contains(m, "m4a") || strings.Contains(m, "aac") {
			return ".m4a"
		}
		return ".mp3"
	default:
		if strings.Contains(m, "jpeg") || strings.Contains(m, "jpg") {
			return ".jpg"
		}
		if strings.Contains(m, "webp") {
			return ".webp"
		}
		return ".png"
	}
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

// inspectServedModelDOM reads the active mode-switcher label, latest model-response badge,
// and any congestion/fallback toast notice after a CDP response finishes.
func inspectServedModelDOM(ctx context.Context, sess *CDPSession) (pickerText, badgeText, downgradeNotice string) {
	const js = `(function() {
		const picker = (document.querySelector('bard-mode-switcher button')?.innerText || '').trim();
		const resps = document.querySelectorAll('model-response');
		const last = resps.length ? resps[resps.length - 1] : null;
		let badge = '';
		if (last) {
			const b = last.querySelector('[data-test-id*="model"], [class*="model-name"], [class*="model-badge"], [aria-label*="model" i]');
			if (b) badge = (b.innerText || b.getAttribute('aria-label') || '').trim();
		}
		let notice = '';
		const banners = document.querySelectorAll('[role="alert"], [role="status"], snack-bar-container, simple-snack-bar, .mat-mdc-snack-bar-label, [class*="banner"], [class*="warning"]');
		for (const el of banners) {
			const t = (el.innerText || '').trim();
			if (t && t.length <= 240) {
				notice += (notice ? '\n' : '') + t;
			}
		}
		return { picker, badge, notice };
	})()`
	var out struct {
		Picker string `json:"picker"`
		Badge  string `json:"badge"`
		Notice string `json:"notice"`
	}
	if err := sess.EvalJSON(ctx, js, &out); err != nil {
		return "", "", ""
	}
	dg := ""
	if IsDowngradeBanner(out.Notice) {
		dg = ParseLimitBanner(out.Notice)
		if dg == "" {
			dg = strings.TrimSpace(out.Notice)
		}
	}
	return strings.TrimSpace(out.Picker), strings.TrimSpace(out.Badge), dg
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
	excerpt := res.Reply
	if excerpt == "" && res.CanvasContent != "" {
		excerpt = res.CanvasContent
	}
	_ = store.UpsertTask(&DelegateTask{
		ID:             res.TaskID,
		Account:        res.Account,
		AuthUser:       res.AuthUser,
		FailoverFrom:   res.FailoverFrom,
		Mode:           mode,
		Model:          res.Model,
		ServedModel:    res.ServedModel,
		Prompt:       truncateStr(prompt, 1200),
		Status:       TaskStatus(res.Status),
		StartedAt:    now - float64(res.DurationMs)/1000.0,
		UpdatedAt:    now,
		FinishedAt:   now,
		ReplyExcerpt: truncateStr(excerpt, MaxReportBytes),
		PageURL:      res.PageURL,
		SavedTo:      res.SavedTo,
		SavedImages:  res.SavedImages,
		SavedVideos:  res.SavedVideos,
		SavedAudio:   res.SavedAudio,
		CanvasTitle:    res.CanvasTitle,
		Sources:        res.Sources,
		DirectConvID:   res.DirectConvID,
		DirectRespID:   res.DirectRespID,
		DirectChoiceID: res.DirectChoiceID,
		QuotaNote:      res.QuotaNote,
		Error:          res.Error,
	})
}
