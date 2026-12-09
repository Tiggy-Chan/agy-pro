package webagent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWorkspaceConfinementAndSymlinkEscapeProtection(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "repo")
	outside := filepath.Join(parent, "secret.txt")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "hello.go"), []byte("package sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	abs, rel, err := ws.ResolvePath("sub/hello.go", false)
	if err != nil || rel != "sub/hello.go" || !strings.HasSuffix(abs, filepath.Join("sub", "hello.go")) {
		t.Fatalf("ResolvePath valid file failed: abs=%q rel=%q err=%v", abs, rel, err)
	}

	// Traversal escape must fail.
	if _, _, err := ws.ResolvePath("../secret.txt", true); err == nil {
		t.Fatalf("expected ../ escape to be rejected")
	}
	if _, _, err := ws.ResolvePath(outside, true); err == nil {
		t.Fatalf("expected absolute path outside workspace to be rejected")
	}

	// Symlink escape (both direct file symlink and symlinked parent dir for create).
	if runtime.GOOS != "windows" {
		linkFile := filepath.Join(root, "leak.txt")
		if err := os.Symlink(outside, linkFile); err == nil {
			if _, _, err := ws.ResolvePath("leak.txt", false); err == nil {
				t.Fatalf("expected symlink file escape to be rejected")
			}
		}
		linkDir := filepath.Join(root, "escape_dir")
		if err := os.Symlink(parent, linkDir); err == nil {
			if _, _, err := ws.ResolvePath("escape_dir/newfile.txt", true); err == nil {
				t.Fatalf("expected create through symlinked directory to be rejected")
			}
		}
	}

	// Zero-restart hot-swap root directory.
	other := filepath.Join(parent, "repo2")
	_ = os.MkdirAll(other, 0o755)
	if err := ws.SetRoot(other); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	if !strings.HasSuffix(ws.Root(), "repo2") {
		t.Fatalf("expected switched root ending in repo2, got %q", ws.Root())
	}
}

func TestCodeOutlineMultiLanguage(t *testing.T) {
	root := t.TempDir()
	goSrc := `package demo

type Service struct {
	Name string
}

func (s *Service) Run() error {
	return nil
}

func Helper() {}
`
	tsSrc := `export interface User {
  id: string;
}
export class Manager {
  fetchUser(id: string): Promise<User> {
    return Promise.resolve({ id });
  }
}
export async function bootApp() {
  return true;
}
`
	rsSrc := `pub struct Engine {
    port: u16,
}
impl Engine {
    pub async fn start(&self) {}
}
`
	_ = os.WriteFile(filepath.Join(root, "svc.go"), []byte(goSrc), 0o644)
	_ = os.WriteFile(filepath.Join(root, "app.ts"), []byte(tsSrc), 0o644)
	_ = os.WriteFile(filepath.Join(root, "lib.rs"), []byte(rsSrc), 0o644)

	goOL := ExtractOutline(filepath.Join(root, "svc.go"), "svc.go", 50)
	if goOL.Language != "go" || len(goOL.Symbols) < 4 {
		t.Fatalf("unexpected Go outline: %+v", goOL)
	}
	foundMethod := false
	for _, s := range goOL.Symbols {
		if s.Kind == "method" && s.Name == "*Service.Run" {
			foundMethod = true
		}
	}
	if !foundMethod {
		t.Fatalf("expected *Service.Run method in Go outline, got %+v", goOL.Symbols)
	}

	tsOL := ExtractOutline(filepath.Join(root, "app.ts"), "app.ts", 50)
	if tsOL.Language != "typescript" || len(tsOL.Symbols) < 3 {
		t.Fatalf("unexpected TS outline: %+v", tsOL)
	}

	rsOL := ExtractOutline(filepath.Join(root, "lib.rs"), "lib.rs", 50)
	if rsOL.Language != "rust" || len(rsOL.Symbols) < 2 {
		t.Fatalf("unexpected Rust outline: %+v", rsOL)
	}
}

func TestTwoStageAtomicPatchAndRollback(t *testing.T) {
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "ws")
	_ = os.MkdirAll(wsDir, 0o755)
	_ = os.WriteFile(filepath.Join(wsDir, "a.txt"), []byte("alpha\nbeta\ngamma\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wsDir, "b.txt"), []byte("one\ntwo\n"), 0o644)

	store := NewStore(filepath.Join(tmp, "state"))
	ws, err := NewWorkspace(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	pe := NewPatchEngine(store)

	// Stage-1 atomicity: if second file fails, first file must remain untouched.
	_, err = pe.Apply(ws, []FilePatchOp{
		{Path: "a.txt", Hunks: []PatchHunk{{Target: "beta", Replacement: "BETA"}}},
		{Path: "b.txt", Hunks: []PatchHunk{{Target: "DOES_NOT_EXIST", Replacement: "X"}}},
	})
	if err == nil {
		t.Fatalf("expected atomic batch to fail on missing target")
	}
	aBytes, _ := os.ReadFile(filepath.Join(wsDir, "a.txt"))
	if string(aBytes) != "alpha\nbeta\ngamma\n" {
		t.Fatalf("a.txt was mutated despite failed batch: %q", string(aBytes))
	}

	// Valid multi-file patch + creation.
	res, err := pe.Apply(ws, []FilePatchOp{
		{Path: "a.txt", Hunks: []PatchHunk{{Target: "beta", Replacement: "BETA"}}},
		{Path: "nested/created.txt", Create: true, Content: "brand new\n"},
	})
	if err != nil {
		t.Fatalf("Apply valid batch failed: %v", err)
	}
	if len(res.FilesChanged) != 2 || len(res.Created) != 1 {
		t.Fatalf("unexpected PatchResult: %+v", res)
	}
	if got, _ := os.ReadFile(filepath.Join(wsDir, "a.txt")); string(got) != "alpha\nBETA\ngamma\n" {
		t.Fatalf("unexpected patched a.txt: %q", string(got))
	}
	if got, _ := os.ReadFile(filepath.Join(wsDir, "nested", "created.txt")); string(got) != "brand new\n" {
		t.Fatalf("unexpected created.txt: %q", string(got))
	}

	// Rollback restores a.txt and deletes nested/created.txt.
	rb, err := pe.RollbackLast(ws.Root())
	if err != nil {
		t.Fatalf("RollbackLast failed: %v", err)
	}
	if rb.SnapshotID != res.SnapshotID || len(rb.Restored) != 1 || len(rb.Deleted) != 1 {
		t.Fatalf("unexpected RollbackResult: %+v", rb)
	}
	if got, _ := os.ReadFile(filepath.Join(wsDir, "a.txt")); string(got) != "alpha\nbeta\ngamma\n" {
		t.Fatalf("a.txt not restored after rollback: %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(wsDir, "nested", "created.txt")); !os.IsNotExist(err) {
		t.Fatalf("created file still exists after rollback")
	}
}

func TestToolkitSecurityGuardsAndPureGoSearch(t *testing.T) {
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "ws")
	_ = os.MkdirAll(wsDir, 0o755)
	_ = os.WriteFile(filepath.Join(wsDir, "main.go"), []byte("package main\nfunc Greeting() string { return \"hello-agy\" }\n"), 0o644)

	store := NewStore(filepath.Join(tmp, "state"))
	ws, _ := NewWorkspace(wsDir)

	// Read-only toolkit must reject writes and exec.
	ro := NewToolkit(ws, store, ToolExecOptions{ReadOnly: true})
	if res, _ := ro.Call(context.Background(), "safe_patch", json.RawMessage(`{"edits":[]}`)); !res.IsError {
		t.Fatalf("expected safe_patch blocked in read-only mode")
	}
	if res, _ := ro.Call(context.Background(), "scoped_exec", json.RawMessage(`{"command":"go","args":["version"]}`)); !res.IsError {
		t.Fatalf("expected scoped_exec blocked in read-only mode")
	}

	// Writable default toolkit blocks shell_exec, disallowed commands, and destructive git subcommands.
	tk := NewToolkit(ws, store, ToolExecOptions{ReadOnly: false, EnableShell: false})
	if res, _ := tk.Call(context.Background(), "shell_exec", json.RawMessage(`{"script":"echo hi"}`)); !res.IsError {
		t.Fatalf("expected shell_exec blocked by default")
	}
	if err := validateAllowlistedCommand("rm", []string{"-rf", "."}); err == nil {
		t.Fatalf("expected rm rejected by allowlist")
	}
	if err := validateAllowlistedCommand("git", []string{"push", "--force"}); err == nil {
		t.Fatalf("expected git push rejected by scoped_exec")
	}
	if err := validateAllowlistedCommand("python3", []string{"-c", "import os"}); err == nil {
		t.Fatalf("expected python3 -c rejected by scoped_exec")
	}

	// Pure-Go search finds Greeting even without ripgrep.
	hits, trunc, err := searchPureGo(context.Background(), ws.Root(), ws.Root(), "hello-agy", false, true, "*.go", 20)
	if err != nil || trunc || len(hits) != 1 || hits[0].Line != 2 {
		t.Fatalf("unexpected searchPureGo result: hits=%+v trunc=%v err=%v", hits, trunc, err)
	}

	// batch_read returns numbered lines cleanly.
	br, unknown := tk.Call(context.Background(), "batch_read", json.RawMessage(`{"files":[{"path":"main.go","start_line":1,"end_line":5}]}`))
	if unknown || br.IsError || !strings.Contains(br.Content[0].Text, "2: func Greeting()") {
		t.Fatalf("unexpected batch_read result: %+v", br)
	}
}

func TestParseUsagePageTextBilingualAndProgressFallback(t *testing.T) {
	now := float64(time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC).Unix())

	enPage := `
Google AI Pro
alice@gmail.com
Usage limits
5-hour limit
82% remaining
Resets in 2 hr 15 min
Weekly limit
30% used
Resets in 4 days 3 hours
`
	qEN := ParseUsagePageText(enPage, GeminiUsageURL, "", nil, now)
	if qEN.Plan != "Google AI Pro" || qEN.Account != "alice@gmail.com" {
		t.Fatalf("unexpected plan/account: %+v", qEN)
	}
	if qEN.H5Rem == nil || *qEN.H5Rem != 82 || qEN.D7Rem == nil || *qEN.D7Rem != 70 {
		t.Fatalf("expected 5h=82%% 7d=70%%, got H5=%v D7=%v", qEN.H5Rem, qEN.D7Rem)
	}
	if qEN.H5ResetAt <= now || qEN.D7ResetAt <= now {
		t.Fatalf("expected parsed future reset timestamps, got h5=%v d7=%v", qEN.H5ResetAt, qEN.D7ResetAt)
	}

	zhPage := `
Google AI Pro
5 小时窗口
剩余 65%
1 小时 30 分钟后重置
每周限额
已用 40%
`
	qZH := ParseUsagePageText(zhPage, GeminiUsageURL, "bob@gmail.com", nil, now)
	if qZH.H5Rem == nil || *qZH.H5Rem != 65 || qZH.D7Rem == nil || *qZH.D7Rem != 60 {
		t.Fatalf("expected zh 5h=65%% 7d=60%%, got H5=%v D7=%v", qZH.H5Rem, qZH.D7Rem)
	}
	if qZH.H5ResetAt <= now {
		t.Fatalf("expected zh relative reset timestamp parsed, got %v", qZH.H5ResetAt)
	}

	// Progressbar fallback when numbers aren't in plain text.
	hints := []progressDOM{
		{Label: "5-hour window used", ValueNow: 25, ValueMax: 100, HasValue: true},
		{Label: "Weekly remaining", WidthPct: 90, HasWidth: true},
	}
	qBar := ParseUsagePageText("Usage limits", GeminiUsageURL, "", hints, now)
	if qBar.H5Rem == nil || *qBar.H5Rem != 75 || qBar.D7Rem == nil || *qBar.D7Rem != 90 {
		t.Fatalf("expected DOM progressbar fallback 5h=75%% 7d=90%%, got H5=%v D7=%v", qBar.H5Rem, qBar.D7Rem)
	}

	// Passive limit banner detection.
	banner := ParseLimitBanner("Chat header\nYou've reached your limit for Gemini Pro until 4:30 PM.\nFooter")
	if !strings.Contains(banner, "reached your limit") {
		t.Fatalf("expected limit banner detected, got %q", banner)
	}
}

func TestParseBridgeToolCallsAndFinalReport(t *testing.T) {
	reply := "Let me check the files.\n```agy-tool\n{\"tool\":\"code_search\",\"args\":{\"query\":\"StartGateway\"}}\n```\n```agy-tool\n[{\"tool\":\"batch_read\",\"args\":{\"files\":[{\"path\":\"a.go\"}]}}]\n```"
	calls := ParseBridgeToolCalls(reply)
	if len(calls) != 2 || calls[0].Tool != "code_search" || calls[1].Tool != "batch_read" {
		t.Fatalf("unexpected parsed bridge tool calls: %+v", calls)
	}

	finalReply := "Done!\n```agy-final\n{\"status\":\"completed\",\"summary\":\"Patched greeting\",\"files_changed\":[\"main.go\"],\"verification\":\"go test ok\"}\n```"
	rep := ParseFinalReport(finalReply, "web-1234")
	if rep.TaskID != "web-1234" || rep.Summary != "Patched greeting" || len(rep.FilesChanged) != 1 {
		t.Fatalf("unexpected final report: %+v", rep)
	}
}

func TestStreamableHTTPGatewayProtocolAndControlAPI(t *testing.T) {
	tmp := t.TempDir()
	ws1 := filepath.Join(tmp, "ws1")
	ws2 := filepath.Join(tmp, "ws2")
	_ = os.MkdirAll(ws1, 0o755)
	_ = os.MkdirAll(ws2, 0o755)
	_ = os.WriteFile(filepath.Join(ws1, "hello.txt"), []byte("hello world\n"), 0o644)

	store := NewStore(filepath.Join(tmp, "state"))
	ws, err := NewWorkspace(ws1)
	if err != nil {
		t.Fatal(err)
	}
	gw, err := StartGateway(GatewayConfig{
		ListenAddr: "127.0.0.1:0",
		Store:      store,
		Workspace:  ws,
	})
	if err != nil {
		t.Fatalf("StartGateway: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = gw.Close(ctx)
	}()

	info := gw.Info()

	// Wrong secret must be rejected with 401.
	badResp, err := http.Post("http://"+info.ListenAddr+"/mcp/wrong-secret", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatalf("POST wrong secret: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong secret, got %d", badResp.StatusCode)
	}

	// initialize sets Mcp-Session-Id.
	postMCP := func(body string, sid string) (*http.Response, []byte) {
		req, _ := http.NewRequest(http.MethodPost, info.LocalMCPURL, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if sid != "" {
			req.Header.Set("Mcp-Session-Id", sid)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST MCP: %v", err)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		resp.Body.Close()
		return resp, buf.Bytes()
	}

	initResp, initBody := postMCP(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, "")
	sid := initResp.Header.Get("Mcp-Session-Id")
	if initResp.StatusCode != http.StatusOK || sid == "" || !strings.Contains(string(initBody), "agy-pro-web-gateway") {
		t.Fatalf("unexpected initialize response: status=%d sid=%q body=%s", initResp.StatusCode, sid, string(initBody))
	}

	// Notification must return 202 Accepted.
	notifResp, _ := postMCP(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, sid)
	if notifResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 for notification, got %d", notifResp.StatusCode)
	}

	// tools/list returns 8 core tools + report_task_result.
	_, listBody := postMCP(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, sid)
	for _, toolName := range []string{"workspace_snapshot", "code_outline", "code_search", "batch_read", "git_diff", "safe_patch", "scoped_exec", "rollback_last", "report_task_result"} {
		if !strings.Contains(string(listBody), `"`+toolName+`"`) {
			t.Fatalf("tools/list missing %q: %s", toolName, string(listBody))
		}
	}

	// Delegated task callback wakes waiter immediately.
	waitCh := gw.RegisterTask("web-t1")
	_, repBody := postMCP(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"report_task_result","arguments":{"task_id":"web-t1","summary":"All done","files_changed":["hello.txt"]}}}`, sid)
	if !strings.Contains(string(repBody), "Task report recorded") {
		t.Fatalf("unexpected report_task_result response: %s", string(repBody))
	}
	select {
	case rep := <-waitCh:
		if rep.Summary != "All done" {
			t.Fatalf("unexpected task callback payload: %+v", rep)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for report_task_result callback")
	}

	// Zero-restart hot-swap workspace via loopback control API.
	updated, err := RequestWorkspaceSwitch(context.Background(), store, ws2)
	if err != nil {
		t.Fatalf("RequestWorkspaceSwitch: %v", err)
	}
	if !strings.HasSuffix(updated.Workspace, "ws2") {
		t.Fatalf("expected hot-swapped workspace ws2, got %q", updated.Workspace)
	}
}

func TestMultiAccountPoolRoutingSummaryAndCrossPlatformAssets(t *testing.T) {
	now := float64(time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC).Unix())
	store := NewStore(filepath.Join(t.TempDir(), "state"))

	// Verify NeedsAutoRefresh when empty vs fresh vs stale.
	if !NeedsAutoRefresh(store.LoadState(), now) {
		t.Fatalf("expected NeedsAutoRefresh=true on empty state")
	}

	err := store.ReplaceAccounts([]*WebQuota{
		{Account: "free@gmail.com", AuthUser: 0, Plan: "Free", H5Rem: floatPtr(100), D7Rem: floatPtr(100), At: now},
		{Account: "pro1@gmail.com", AuthUser: 1, Plan: "Google AI Pro", H5Rem: floatPtr(40), D7Rem: floatPtr(60), At: now},
		{Account: "pro2@gmail.com", AuthUser: 2, Plan: "Google AI Pro", H5Rem: floatPtr(92), D7Rem: floatPtr(85), At: now},
	})
	if err != nil {
		t.Fatalf("ReplaceAccounts: %v", err)
	}

	st := store.LoadState()
	if NeedsAutoRefresh(st, now+60) {
		t.Fatalf("expected fresh snapshot not to trigger auto-refresh at +60s")
	}
	if !NeedsAutoRefresh(st, now+WebQuotaAutoStaleSec+5) {
		t.Fatalf("expected stale snapshot to trigger auto-refresh")
	}

	sum := SummarizePool(st.Accounts, now)
	if sum.TotalAccounts != 3 || sum.PaidAccounts != 2 || sum.ReadyAccounts != 3 || sum.H5Sum != 232 {
		t.Fatalf("unexpected PoolSummary: %+v", sum)
	}

	// Balanced picks highest-quota Pro account (pro2).
	best := PickBestAccountFrom(st.Accounts, st.ActiveAccount, WebStrategyBalanced, now)
	if best == nil || best.Account != "pro2@gmail.com" || best.AuthUser != 2 {
		t.Fatalf("expected balanced to pick pro2@gmail.com, got %+v", best)
	}

	// Verify subscription tier detection & priority ordering: Ultra 20x > Ultra 5x > Pro > Free.
	if got := detectWebSubscriptionPlan("Google AI Ultra 20x\n5-hour limit"); got != "Google AI Ultra 20x" {
		t.Fatalf("expected Ultra 20x tier, got %q", got)
	}
	if got := detectWebSubscriptionPlan("Ultra 5x\nUsage limits"); got != "Google AI Ultra 5x" {
		t.Fatalf("expected Ultra 5x tier, got %q", got)
	}
	if got := detectWebSubscriptionPlan("PRO\nUsage limits"); got != "Google AI Pro" {
		t.Fatalf("expected bare PRO badge detected as Google AI Pro, got %q", got)
	}
	tierAccounts := []*WebQuota{
		{Account: "pro@gmail.com", AuthUser: 0, Plan: "Google AI Pro", H5Rem: floatPtr(95), D7Rem: floatPtr(95), At: now},
		{Account: "u5@gmail.com", AuthUser: 1, Plan: "Google AI Ultra 5x", H5Rem: floatPtr(80), D7Rem: floatPtr(80), At: now},
		{Account: "u20@gmail.com", AuthUser: 2, Plan: "Google AI Ultra 20x", H5Rem: floatPtr(70), D7Rem: floatPtr(70), At: now},
	}
	if top := PickBestAccountFrom(tierAccounts, "", WebStrategyBalanced, now); top == nil || top.Account != "u20@gmail.com" {
		t.Fatalf("expected Ultra 20x prioritized over Ultra 5x/Pro, got %+v", top)
	}

	// Verify auto-delegation policy normalization and persistence.
	if p, ok := store.SetPolicy("aggressive"); !ok || p != PolicyAggressive || EffectivePolicy(store.LoadState()) != PolicyAggressive {
		t.Fatalf("SetPolicy(aggressive) failed: p=%q ok=%v", p, ok)
	}
	if _, ok := store.SetPolicy("bogus-mode"); ok {
		t.Fatalf("expected invalid policy to be rejected")
	}

	// Marking pro2 rate-limited automatically fails over to pro1@gmail.com (not Free).
	if err := store.MarkAccountLimited("pro2@gmail.com", 2, "You've reached your limit", 1800); err != nil {
		t.Fatalf("MarkAccountLimited: %v", err)
	}
	st = store.LoadState()
	fb := PickNextFallbackAccount(st.Accounts, "pro2@gmail.com", 2, now+10)
	if fb == nil || fb.Account != "pro1@gmail.com" {
		t.Fatalf("expected fallback to pro1@gmail.com, got %+v", fb)
	}

	// Cross-platform cloudflared release asset resolution (macOS/Linux/Windows).
	for _, tc := range []struct {
		goos, goarch string
		wantSub      string
		wantTgz      bool
	}{
		{"darwin", "arm64", "darwin-arm64.tgz", true},
		{"darwin", "amd64", "darwin-amd64.tgz", true},
		{"linux", "amd64", "linux-amd64", false},
		{"linux", "arm64", "linux-arm64", false},
		{"windows", "amd64", "windows-amd64.exe", false},
		{"windows", "arm64", "windows-amd64.exe", false},
	} {
		asset, isTgz, err := CloudflaredAssetFor(tc.goos, tc.goarch)
		if err != nil || !strings.Contains(asset, tc.wantSub) || isTgz != tc.wantTgz {
			t.Fatalf("CloudflaredAssetFor(%s,%s): got asset=%q tgz=%v err=%v", tc.goos, tc.goarch, asset, isTgz, err)
		}
	}
}

func TestCDPMockLiveQuotaProbeAndToolBridgeEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "repo")
	_ = os.MkdirAll(wsDir, 0o755)
	_ = os.WriteFile(filepath.Join(wsDir, "app.txt"), []byte("version=1\n"), 0o644)
	store := NewStore(filepath.Join(tmp, "state"))

	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	var mu sync.Mutex
	var insertedPrompts []string
	replyRound := 0
	var wsSrvURL string

	cdpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/json/version":
			_ = json.NewEncoder(w).Encode(CDPVersion{Browser: "Chrome/136.0-mock"})
		case r.URL.Path == "/json/list":
			_ = json.NewEncoder(w).Encode([]CDPTarget{
				{ID: "t-usage", Type: "page", URL: GeminiUsageURL, WebSocketDebuggerURL: wsSrvURL + "/ws/usage"},
				{ID: "t-app", Type: "page", URL: GeminiAppURL, WebSocketDebuggerURL: wsSrvURL + "/ws/app"},
			})
		case strings.HasPrefix(r.URL.Path, "/json/activate/"):
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/ws/"):
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			isUsage := strings.HasSuffix(r.URL.Path, "/usage")
			usageNavURL := GeminiUsageURLFor(0)
			for {
				_, data, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var req struct {
					ID     int64          `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(data, &req) != nil {
					continue
				}
				var res any = map[string]any{}
				switch req.Method {
				case "Page.navigate":
					if u, ok := req.Params["url"].(string); ok && isUsage {
						// Simulate 2 signed-in Google accounts (u/0 and u/1); u/2 redirects back to u/0!
						if strings.Contains(u, "/u/2/") {
							usageNavURL = GeminiUsageURLFor(0)
						} else {
							usageNavURL = u
						}
					}
				case "Input.insertText":
					mu.Lock()
					if txt, ok := req.Params["text"].(string); ok {
						insertedPrompts = append(insertedPrompts, txt)
						replyRound++
					}
					mu.Unlock()
				case "Runtime.evaluate":
					expr, _ := req.Params["expression"].(string)
					if isUsage {
						snap := usageDOMSnapshot{
							URL:      usageNavURL,
							Account:  "prouser0@gmail.com",
							BodyText: "Google AI Pro\nUsage limits\n5-hour limit\n91% remaining\nResets in 3 hr 10 min\nWeekly limit\n84% remaining\n",
						}
						if strings.Contains(usageNavURL, "/u/1/") {
							snap = usageDOMSnapshot{
								URL:      usageNavURL,
								Account:  "prouser1@gmail.com",
								BodyText: "Google AI Pro\nUsage limits\n5-hour limit\n68% remaining\nResets in 1 hr 20 min\nWeekly limit\n75% remaining\n",
							}
						}
						res = map[string]any{
							"result": map[string]any{
								"type":  "object",
								"value": snap,
							},
						}
					} else if strings.Contains(expr, "has_editor") {
						res = map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"url": GeminiAppURL, "has_editor": true, "body_sample": "Gemini"}}}
					} else if strings.Contains(expr, "el.focus()") || strings.Contains(expr, "send-button") || strings.Contains(expr, "bard-mode-switcher") {
						res = map[string]any{"result": map[string]any{"type": "boolean", "value": true}}
					} else if strings.Contains(expr, "model-response") {
						mu.Lock()
						curRound := replyRound
						mu.Unlock()
						replyText := ""
						if curRound == 1 {
							replyText = "Patching app.txt now.\n```agy-tool\n{\"tool\":\"safe_patch\",\"args\":{\"edits\":[{\"path\":\"app.txt\",\"hunks\":[{\"target\":\"version=1\",\"replacement\":\"version=2\"}]}]}}\n```"
						} else if curRound >= 2 {
							replyText = "```agy-final\n{\"status\":\"completed\",\"summary\":\"Updated version to 2\",\"files_changed\":[\"app.txt\"],\"verification\":\"verified\"}\n```"
						}
						res = map[string]any{
							"result": map[string]any{
								"type": "object",
								"value": geminiReplyState{
									Count:      curRound,
									LastText:   replyText,
									Generating: false,
								},
							},
						}
					}
				}
				_ = conn.WriteJSON(map[string]any{"id": req.ID, "result": res})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdpSrv.Close()
	wsSrvURL = "ws" + strings.TrimPrefix(cdpSrv.URL, "http")

	// 1. Live multi-account quota sweep through mock CDP discovers u/0 and u/1 and stops on u/2 wrap-around.
	list, err := ProbeAllWebQuotas(context.Background(), QuotaProbeOptions{
		CDPURL: cdpSrv.URL,
		Store:  store,
	})
	if err != nil {
		t.Fatalf("ProbeAllWebQuotas: %v", err)
	}
	if len(list) != 2 || list[0].Account != "prouser0@gmail.com" || list[1].Account != "prouser1@gmail.com" ||
		list[0].H5Rem == nil || *list[0].H5Rem != 91 || list[1].H5Rem == nil || *list[1].H5Rem != 68 {
		t.Fatalf("unexpected multi-account live sweep from mock CDP: %+v", list)
	}

	// 2. End-to-end Tool-Bridge multi-round delegation modifies app.txt locally and returns compact report.
	orch := NewOrchestrator(store)
	task, err := orch.Start(context.Background(), DelegateRequest{
		Prompt:     "Bump version=1 to version=2 in app.txt",
		Workspace:  wsDir,
		Mode:       "bridge",
		Model:      "pro",
		CDPURL:     cdpSrv.URL,
		Wait:       true,
		TimeoutSec: 25,
	})
	if err != nil {
		t.Fatalf("Orchestrator.Start: %v", err)
	}
	if task.Status != TaskCompleted || task.ToolCalls != 1 || task.Report == nil || task.Report.Summary != "Updated version to 2" {
		t.Fatalf("unexpected delegated task outcome: %+v", task)
	}
	gotFile, _ := os.ReadFile(filepath.Join(wsDir, "app.txt"))
	if string(gotFile) != "version=2\n" {
		t.Fatalf("expected app.txt updated to version=2 by Gemini Web Tool-Bridge, got %q", string(gotFile))
	}
	// Verify second prompt sent back to Gemini Web contained our local tool output.
	mu.Lock()
	promptCnt := len(insertedPrompts)
	secondPrompt := ""
	if promptCnt >= 2 {
		secondPrompt = insertedPrompts[1]
	}
	mu.Unlock()
	if promptCnt < 2 || !strings.Contains(secondPrompt, "Patched 1 file(s)") {
		t.Fatalf("expected round-2 tool result echoed back to Gemini Web, got %d prompts: %q", promptCnt, secondPrompt)
	}
}

func TestDetectWebSubscriptionPlanIgnoresUltraUpsell(t *testing.T) {
	body := "发起新对话\n用量限额\nPRO\n方案的用量限额决定你在一段时间内可享受的 Gemini 用量。\n当前用量\n已使用 5%\n每周限额\n已使用 3%\n使用 AI Ultra，用量限额更高"
	if got := detectWebSubscriptionPlan(body); got != "Google AI Pro" {
		t.Fatalf("expected Google AI Pro despite Ultra upsell banner, got %q", got)
	}
	ultraBody := "Usage\nGoogle AI Ultra\n5-hour window\n80% remaining"
	if got := detectWebSubscriptionPlan(ultraBody); got != "Google AI Ultra" {
		t.Fatalf("expected Google AI Ultra, got %q", got)
	}
	ultra20x := "Usage\nGoogle AI Ultra 20x\n5-hour window\n90% remaining"
	if got := detectWebSubscriptionPlan(ultra20x); got != "Google AI Ultra 20x" {
		t.Fatalf("expected Google AI Ultra 20x, got %q", got)
	}
}

func TestNormalizeNativeToolAndImagePath(t *testing.T) {
	if got := NormalizeNativeTool("research"); got != NativeToolDeepResearch {
		t.Fatalf("NormalizeNativeTool(research) = %q", got)
	}
	if got := NormalizeNativeTool("制作图片"); got != NativeToolImage {
		t.Fatalf("NormalizeNativeTool(制作图片) = %q", got)
	}
	if got := NormalizeNativeTool("Canvas"); got != NativeToolCanvas {
		t.Fatalf("NormalizeNativeTool(Canvas) = %q", got)
	}
	dir := t.TempDir()
	p := resolveImageOutputPath(dir, "webn-abcd", 0, 1, ".png")
	if filepath.Base(p) != "gemini_webn-abcd.png" {
		t.Fatalf("unexpected image path: %s", p)
	}
	p2 := resolveImageOutputPath(filepath.Join(dir, "out.png"), "webn-abcd", 1, 2, ".png")
	if filepath.Base(p2) != "out_2.png" {
		t.Fatalf("unexpected multi-image path: %s", p2)
	}
}
