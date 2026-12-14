package webagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const GoogleAddSessionURL = "https://accounts.google.com/AddSession?continue=https%3A%2F%2Fgemini.google.com%2Fapp"

// ErrWebLoginRequired indicates no signed-in browser session exists yet in the isolated profile.
var ErrWebLoginRequired = errors.New("not signed in to Gemini Web yet (run `agy-pro web login` once to sign in)")

var cdpHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
	},
	Timeout: 5 * time.Second,
}

// CDPVersion describes the response from GET http://127.0.0.1:<port>/json/version.
type CDPVersion struct {
	Browser              string `json:"Browser"`
	ProtocolVersion      string `json:"Protocol-Version"`
	UserAgent            string `json:"User-Agent"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// CDPTarget describes an inspectable browser tab from GET /json/list.
type CDPTarget struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// BrowserLaunchOptions configures launching the isolated Chromium-family browser across macOS/Linux/Windows.
type BrowserLaunchOptions struct {
	Port         int
	StartURL     string
	Headless     bool
	ForceVisible bool // If an owned headless browser is running, stop it first and open a visible window
}

// NormalizeCDPBaseURL validates and normalizes a loopback Chrome DevTools URL.
func NormalizeCDPBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		s = fmt.Sprintf("http://127.0.0.1:%d", DefaultCDPPort)
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid CDP URL %q: %w", raw, err)
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", fmt.Errorf("refusing non-loopback CDP host %q (loopback only for security)", host)
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func extractCDPPort(cdpBaseURL string) int {
	u, err := url.Parse(cdpBaseURL)
	if err != nil {
		return DefaultCDPPort
	}
	if pStr := u.Port(); pStr != "" {
		if p, err := strconv.Atoi(pStr); err == nil && p > 0 && p <= 65535 {
			return p
		}
	}
	return DefaultCDPPort
}

// DiscoverCDP probes a local Chromium-based browser with remote debugging enabled.
func DiscoverCDP(ctx context.Context, cdpBaseURL string) (*CDPVersion, []CDPTarget, error) {
	base, err := NormalizeCDPBaseURL(cdpBaseURL)
	if err != nil {
		return nil, nil, err
	}
	verReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/version", nil)
	if err != nil {
		return nil, nil, err
	}
	verResp, err := cdpHTTPClient.Do(verReq)
	if err != nil {
		return nil, nil, fmt.Errorf("connect Chrome CDP at %s: %w", base, err)
	}
	defer verResp.Body.Close()
	if verResp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("Chrome CDP /json/version returned HTTP %d", verResp.StatusCode)
	}
	var ver CDPVersion
	if err := json.NewDecoder(io.LimitReader(verResp.Body, 1<<18)).Decode(&ver); err != nil {
		return nil, nil, fmt.Errorf("decode /json/version: %w", err)
	}

	listReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/list", nil)
	if err != nil {
		return &ver, nil, nil
	}
	listResp, err := cdpHTTPClient.Do(listReq)
	if err != nil {
		return &ver, nil, nil
	}
	defer listResp.Body.Close()
	var targets []CDPTarget
	_ = json.NewDecoder(io.LimitReader(listResp.Body, 2<<20)).Decode(&targets)
	return &ver, targets, nil
}

// EnsureCDP guarantees a reachable local Chrome CDP endpoint with zero manual intervention
// once the user has signed in at least once:
//  1. Reuses any already-running CDP browser on the target port (visible or headless).
//  2. If offline and the isolated profile already has saved cookies/state, automatically
//     starts a silent detached `--headless=new` instance in the background (zero window flash).
//  3. If never signed in yet, returns ErrWebLoginRequired so callers guide the user cleanly.
func EnsureCDP(ctx context.Context, store *Store, cdpBaseURL string) (string, bool, error) {
	if store == nil {
		store = NewStore("")
	}
	raw := strings.TrimSpace(cdpBaseURL)
	if raw == "" {
		raw = store.LoadState().CDPURL
	}
	base, err := NormalizeCDPBaseURL(raw)
	if err != nil {
		return "", false, err
	}

	pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, _, dErr := DiscoverCDP(pCtx, base)
	cancel()
	if dErr == nil {
		store.TouchBrowserActivity()
		return base, false, nil
	}

	if !store.HasBrowserProfile() {
		return base, false, ErrWebLoginRequired
	}

	port := extractCDPPort(base)
	_, _, startedURL, lErr := LaunchBrowser(store, BrowserLaunchOptions{
		Port:     port,
		StartURL: "about:blank",
		Headless: true,
	})
	if lErr != nil {
		return base, false, lErr
	}
	// Confirm CDP responds after headless launch.
	vCtx, vCancel := context.WithTimeout(ctx, 4*time.Second)
	defer vCancel()
	if _, _, err := DiscoverCDP(vCtx, startedURL); err != nil {
		return startedURL, true, fmt.Errorf("silent headless browser failed to expose CDP at %s: %w", startedURL, err)
	}
	return startedURL, true, nil
}

// OpenCDPTarget creates a new browser tab via PUT /json/new?<encodedURL> (falling back to GET).
func OpenCDPTarget(ctx context.Context, cdpBaseURL, targetURL string) (*CDPTarget, error) {
	base, err := NormalizeCDPBaseURL(cdpBaseURL)
	if err != nil {
		return nil, err
	}
	endpoint := base + "/json/new?" + url.QueryEscape(targetURL)
	for _, method := range []string{http.MethodPut, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
		if err != nil {
			return nil, err
		}
		resp, err := cdpHTTPClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("open CDP tab: %w", err)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<18))
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			var t CDPTarget
			if err := json.Unmarshal(raw, &t); err != nil {
				return nil, fmt.Errorf("decode new target: %w", err)
			}
			return &t, nil
		}
		if resp.StatusCode != http.StatusMethodNotAllowed {
			return nil, fmt.Errorf("open CDP tab failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
	}
	return nil, errors.New("browser rejected /json/new")
}

// ActivateCDPTarget brings an existing tab to foreground (best effort).
func ActivateCDPTarget(ctx context.Context, cdpBaseURL, targetID string) {
	base, err := NormalizeCDPBaseURL(cdpBaseURL)
	if err != nil || targetID == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/activate/"+url.PathEscape(targetID), nil)
	if err != nil {
		return
	}
	resp, err := cdpHTTPClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

// CloseCDPTarget closes a browser tab by ID via GET /json/close/<id> (best effort).
func CloseCDPTarget(ctx context.Context, cdpBaseURL, targetID string) {
	base, err := NormalizeCDPBaseURL(cdpBaseURL)
	if err != nil || targetID == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/close/"+url.PathEscape(targetID), nil)
	if err != nil {
		return
	}
	resp, err := cdpHTTPClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

var (
	activeTabsMu sync.Mutex
	activeTabs   = map[string]bool{}
)

func registerActiveTab(id string) {
	if id == "" {
		return
	}
	activeTabsMu.Lock()
	activeTabs[id] = true
	activeTabsMu.Unlock()
}

func unregisterActiveTab(id string) {
	if id == "" {
		return
	}
	activeTabsMu.Lock()
	delete(activeTabs, id)
	activeTabsMu.Unlock()
}

// PruneStaleGeminiTabs closes excess idle gemini.google.com tabs left behind by interrupted
// CLI/MCP invocations while preserving at least keepMax tabs, any in-flight active tabs,
// DevMode tabs, and at least one browser tab overall so Chrome stays alive.
func PruneStaleGeminiTabs(ctx context.Context, cdpBaseURL string, keepMax int) int {
	if keepMax < 1 {
		keepMax = 1
	}
	_, targets, err := DiscoverCDP(ctx, cdpBaseURL)
	if err != nil {
		return 0
	}
	var pages []CDPTarget
	var candidates []CDPTarget
	activeTabsMu.Lock()
	for _, t := range targets {
		if t.Type != "page" {
			continue
		}
		pages = append(pages, t)
		if activeTabs[t.ID] {
			continue
		}
		lu := strings.ToLower(t.URL)
		if strings.Contains(lu, "gemini.google.com") && !strings.Contains(lu, "/devmode") {
			candidates = append(candidates, t)
		}
	}
	activeTabsMu.Unlock()

	if len(candidates) <= keepMax || len(pages) <= 1 {
		return 0
	}
	toClose := len(candidates) - keepMax
	maxSafeClose := len(pages) - 1
	if toClose > maxSafeClose {
		toClose = maxSafeClose
	}
	closed := 0
	for i := 0; i < toClose; i++ {
		CloseCDPTarget(ctx, cdpBaseURL, candidates[i].ID)
		closed++
	}
	return closed
}

// FindOrOpenTarget finds an existing page tab matching urlPred or opens a new tab at openURL.
func FindOrOpenTarget(ctx context.Context, cdpBaseURL string, urlPred func(string) bool, openURL string) (*CDPTarget, bool, error) {
	_, targets, err := DiscoverCDP(ctx, cdpBaseURL)
	if err != nil {
		return nil, false, err
	}
	for i := range targets {
		t := targets[i]
		if t.Type != "page" || t.WebSocketDebuggerURL == "" {
			continue
		}
		if urlPred != nil && urlPred(t.URL) {
			return &t, false, nil
		}
	}
	created, err := OpenCDPTarget(ctx, cdpBaseURL, openURL)
	if err != nil {
		return nil, false, err
	}
	return created, true, nil
}

// CDPSession is a minimal, pure-Go Chrome DevTools Protocol WebSocket client.
type CDPSession struct {
	conn    *websocket.Conn
	nextID  atomic.Int64
	writeMu sync.Mutex

	pendMu  sync.Mutex
	pending map[int64]chan cdpRawMsg
	closed  chan struct{}
	closeOp sync.Once
}

type cdpRawMsg struct {
	ID     int64           `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// DialCDP connects to a target's webSocketDebuggerUrl.
func DialCDP(ctx context.Context, wsURL string) (*CDPSession, error) {
	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		Proxy:            nil,
	}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("dial CDP websocket: %w", err)
	}
	s := &CDPSession{
		conn:    conn,
		pending: map[int64]chan cdpRawMsg{},
		closed:  make(chan struct{}),
	}
	go s.readLoop()
	return s, nil
}

func (s *CDPSession) readLoop() {
	defer s.closeAll()
	for {
		_, data, err := s.conn.ReadMessage()
		if err != nil {
			return
		}
		var msg cdpRawMsg
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.ID <= 0 {
			continue
		}
		s.pendMu.Lock()
		ch, ok := s.pending[msg.ID]
		if ok {
			delete(s.pending, msg.ID)
		}
		s.pendMu.Unlock()
		if ok {
			ch <- msg
			close(ch)
		}
	}
}

func (s *CDPSession) closeAll() {
	s.closeOp.Do(func() {
		close(s.closed)
		s.pendMu.Lock()
		for id, ch := range s.pending {
			close(ch)
			delete(s.pending, id)
		}
		s.pendMu.Unlock()
		_ = s.conn.Close()
	})
}

// Close closes the underlying CDP WebSocket connection.
func (s *CDPSession) Close() error {
	s.closeAll()
	return nil
}

// Call invokes any CDP protocol method and returns the raw JSON result.
func (s *CDPSession) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.nextID.Add(1)
	ch := make(chan cdpRawMsg, 1)

	s.pendMu.Lock()
	select {
	case <-s.closed:
		s.pendMu.Unlock()
		return nil, errors.New("CDP session closed")
	default:
		s.pending[id] = ch
	}
	s.pendMu.Unlock()

	req := map[string]any{
		"id":     id,
		"method": method,
	}
	if params != nil {
		req["params"] = params
	}

	s.writeMu.Lock()
	err := s.conn.WriteJSON(req)
	s.writeMu.Unlock()
	if err != nil {
		s.pendMu.Lock()
		delete(s.pending, id)
		s.pendMu.Unlock()
		return nil, fmt.Errorf("CDP send %s: %w", method, err)
	}

	select {
	case msg, ok := <-ch:
		if !ok {
			return nil, errors.New("CDP connection closed while awaiting response")
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("CDP %s error (%d): %s", method, msg.Error.Code, msg.Error.Message)
		}
		return msg.Result, nil
	case <-ctx.Done():
		s.pendMu.Lock()
		delete(s.pending, id)
		s.pendMu.Unlock()
		return nil, ctx.Err()
	}
}

// Navigate navigates the target page to urlStr.
func (s *CDPSession) Navigate(ctx context.Context, urlStr string) error {
	_, err := s.Call(ctx, "Page.navigate", map[string]any{"url": urlStr})
	return err
}

// EvalJSON evaluates a JavaScript expression (supporting Promises) and unmarshals the JSON result into out.
func (s *CDPSession) EvalJSON(ctx context.Context, jsExpr string, out any) error {
	raw, err := s.Call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    jsExpr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return err
	}
	var env struct {
		Result struct {
			Type        string          `json:"type"`
			Value       json.RawMessage `json:"value"`
			Description string          `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("decode CDP eval: %w", err)
	}
	if env.ExceptionDetails != nil {
		msg := env.ExceptionDetails.Text
		if env.ExceptionDetails.Exception != nil && env.ExceptionDetails.Exception.Description != "" {
			msg = env.ExceptionDetails.Exception.Description
		}
		return fmt.Errorf("JS exception: %s", msg)
	}
	if out == nil || len(env.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(env.Result.Value, out)
}

// InsertText inserts text at the currently focused element via Input.insertText.
func (s *CDPSession) InsertText(ctx context.Context, text string) error {
	_, err := s.Call(ctx, "Input.insertText", map[string]any{"text": text})
	return err
}

// DispatchEnter sends an Enter key press to the active element.
func (s *CDPSession) DispatchEnter(ctx context.Context) error {
	for _, typ := range []string{"keyDown", "keyUp"} {
		_, err := s.Call(ctx, "Input.dispatchKeyEvent", map[string]any{
			"type":                  typ,
			"key":                   "Enter",
			"code":                  "Enter",
			"windowsVirtualKeyCode": 13,
			"nativeVirtualKeyCode":  13,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// SetFileInputFiles uploads local files directly to a matching <input type="file"> element via CDP
// DOM.setFileInputFiles without triggering any OS file picker dialog.
func (s *CDPSession) SetFileInputFiles(ctx context.Context, cssSelector string, absPaths []string) error {
	if len(absPaths) == 0 {
		return nil
	}
	_, _ = s.Call(ctx, "DOM.enable", nil)
	docRaw, err := s.Call(ctx, "DOM.getDocument", map[string]any{"depth": 1, "pierce": true})
	if err != nil {
		return fmt.Errorf("DOM.getDocument: %w", err)
	}
	var doc struct {
		Root struct {
			NodeID int `json:"nodeId"`
		} `json:"root"`
	}
	if err := json.Unmarshal(docRaw, &doc); err != nil || doc.Root.NodeID == 0 {
		return errors.New("DOM.getDocument returned empty root node")
	}

	qRaw, err := s.Call(ctx, "DOM.querySelector", map[string]any{
		"nodeId":   doc.Root.NodeID,
		"selector": cssSelector,
	})
	if err != nil {
		return fmt.Errorf("DOM.querySelector(%s): %w", cssSelector, err)
	}
	var qRes struct {
		NodeID int `json:"nodeId"`
	}
	if err := json.Unmarshal(qRaw, &qRes); err != nil || qRes.NodeID == 0 {
		return fmt.Errorf("file input %q not found in DOM", cssSelector)
	}

	if _, err := s.Call(ctx, "DOM.setFileInputFiles", map[string]any{
		"nodeId": qRes.NodeID,
		"files":  absPaths,
	}); err != nil {
		return fmt.Errorf("DOM.setFileInputFiles: %w", err)
	}
	return nil
}

// FindBrowserBinary locates a Chromium-family browser supporting CDP on macOS, Linux, or Windows.
func FindBrowserBinary() string {
	if ov := strings.TrimSpace(os.Getenv("AGY_PRO_CHROME")); ov != "" {
		if info, err := os.Stat(ov); err == nil && !info.IsDir() {
			return ov
		}
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	case "windows":
		for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")} {
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
				filepath.Join(base, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
			)
		}
	default:
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "brave-browser", "microsoft-edge"} {
			if p, err := exec.LookPath(name); err == nil {
				return p
			}
		}
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

// LaunchBrowser launches the isolated Chromium-family browser in either visible login mode
// or silent detached `--headless=new` background mode across macOS, Linux, and Windows.
func LaunchBrowser(store *Store, opts BrowserLaunchOptions) (binPath string, pid int, cdpURL string, err error) {
	if store == nil {
		store = NewStore("")
	}
	port := opts.Port
	if port <= 0 {
		port = DefaultCDPPort
	}
	cdpURL = fmt.Sprintf("http://127.0.0.1:%d", port)

	// If we need a visible window (e.g. `agy-pro web login`), cleanly stop our own background
	// headless browser first so the isolated profile lock is released. Never kill foreign processes.
	if opts.ForceVisible {
		if owned := store.LoadOwnedBrowser(); owned != nil && owned.Headless {
			store.StopOwnedBrowser()
			time.Sleep(500 * time.Millisecond)
		}
	}

	// Reuse existing reachable CDP instance when compatible.
	probeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _, dErr := DiscoverCDP(probeCtx, cdpURL)
	cancel()
	if dErr == nil {
		if opts.StartURL != "" && opts.StartURL != "about:blank" {
			oCtx, oCancel := context.WithTimeout(context.Background(), 4*time.Second)
			if t, oErr := OpenCDPTarget(oCtx, cdpURL, opts.StartURL); oErr == nil && t != nil {
				ActivateCDPTarget(oCtx, cdpURL, t.ID)
			}
			oCancel()
		}
		return "", 0, cdpURL, nil
	}

	bin := FindBrowserBinary()
	if bin == "" {
		return "", 0, "", errors.New("no Chrome/Chromium/Edge/Brave binary found (set AGY_PRO_CHROME=/path/to/chrome)")
	}
	profileDir := store.BrowserProfileDir()
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		return "", 0, "", fmt.Errorf("create isolated browser profile: %w", err)
	}
	startURL := strings.TrimSpace(opts.StartURL)
	if startURL == "" {
		startURL = GeminiAppURL
	}

	args := []string{
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir=" + profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-blink-features=AutomationControlled",
	}
	if opts.Headless {
		args = append(args,
			"--headless=new",
			"--disable-gpu",
			"--window-size=1440,900",
		)
	}
	args = append(args, startURL)

	cmd := exec.Command(bin, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	detachBackgroundCmd(cmd)
	if err := cmd.Start(); err != nil {
		return "", 0, "", fmt.Errorf("launch browser %q: %w", bin, err)
	}
	pid = cmd.Process.Pid
	_ = cmd.Process.Release()

	now := nowUnix()
	_ = store.WriteBrowserProcess(&BrowserProcessInfo{
		PID:          pid,
		CDPURL:       cdpURL,
		Headless:     opts.Headless,
		Profile:      profileDir,
		Binary:       bin,
		StartedAt:    now,
		LastActiveAt: now,
	})

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pCtx, pCancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		_, _, err := DiscoverCDP(pCtx, cdpURL)
		pCancel()
		if err == nil {
			return bin, pid, cdpURL, nil
		}
		time.Sleep(350 * time.Millisecond)
	}
	return bin, pid, cdpURL, nil
}

// LaunchIsolatedBrowser opens a visible isolated Chrome window for interactive sign-in or DevMode setup.
func LaunchIsolatedBrowser(store *Store, port int, startURL string) (binPath string, pid int, cdpURL string, err error) {
	return LaunchBrowser(store, BrowserLaunchOptions{
		Port:         port,
		StartURL:     startURL,
		Headless:     false,
		ForceVisible: true,
	})
}
