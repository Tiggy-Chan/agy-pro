package webagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	body := "发起新对话\n用量限额\nPRO\n方案的用量限额决定你在一段时间内可享受的 Gemini 用量。\n当前用量\ninfo\n已使用 5%\n重置时间：17:29\n每周限额\n已使用 3%\n重置时间：12月15日11:29\n使用 AI Ultra，用量限额更高"
	if got := detectWebSubscriptionPlan(body); got != "Google AI Pro" {
		t.Fatalf("expected Google AI Pro despite Ultra upsell banner, got %q", got)
	}
	parsed := ParseUsagePageText(body, "https://gemini.google.com/u/0/usage", "pro@example.com", nil, 1796978000)
	if parsed.H5Rem == nil || *parsed.H5Rem != 95 {
		t.Fatalf("expected 5h remaining 95%% from 当前用量, got %v", parsed.H5Rem)
	}
	if parsed.D7Rem == nil || *parsed.D7Rem != 97 {
		t.Fatalf("expected weekly remaining 97%% from 每周限额, got %v", parsed.D7Rem)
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

func TestNativeExclusiveCapabilitiesHelpersAndSecretGuard(t *testing.T) {
	if got := NormalizeNativeTool("veo"); got != NativeToolVideo {
		t.Fatalf("NormalizeNativeTool(veo) = %q", got)
	}
	if got := NormalizeNativeTool("制作视频"); got != NativeToolVideo {
		t.Fatalf("NormalizeNativeTool(制作视频) = %q", got)
	}
	if got := NormalizeNativeTool("lyria"); got != NativeToolMusic {
		t.Fatalf("NormalizeNativeTool(lyria) = %q", got)
	}
	if got := NormalizeNativeTool("制作音乐"); got != NativeToolMusic {
		t.Fatalf("NormalizeNativeTool(制作音乐) = %q", got)
	}
	if got := NormalizeNativeTool("任务"); got != NativeToolTask {
		t.Fatalf("NormalizeNativeTool(任务) = %q", got)
	}
	if got := NormalizeNativeTool("task_mode"); got != NativeToolTask {
		t.Fatalf("NormalizeNativeTool(task_mode) = %q", got)
	}

	// Upstream fallback error replies must be detected for automatic retry/failover.
	for _, errReply := range []string{
		"我无法提供这方面的帮助，因为我只是一个语言模型。",
		"I'm having a hard time fulfilling your request. Can I help you with something else instead?",
		"I encountered an error doing what you asked. Could you try again?",
		"I seem to be encountering an error. Can I try something else for you?",
	} {
		if !looksLikeUpstreamFailureReply(errReply) {
			t.Fatalf("expected looksLikeUpstreamFailureReply(%q) = true", errReply)
		}
	}
	for _, goodReply := range []string{
		"Hello! How can I help you today?",
		"Paris",
		"Here is a detailed analysis explaining why a language model might refuse prompts when...",
	} {
		if looksLikeUpstreamFailureReply(goodReply) {
			t.Fatalf("expected looksLikeUpstreamFailureReply(%q) = false", goodReply)
		}
	}

	// validateNativeFiles must resolve accessible regular files and reject directories or missing files.
	tmpDir := t.TempDir()
	sampleFile := filepath.Join(tmpDir, "notes.log")
	if err := os.WriteFile(sampleFile, []byte("ok\n"), 0o600); err != nil {
		t.Fatalf("write sample: %v", err)
	}
	if resolved, err := validateNativeFiles([]string{sampleFile}); err != nil || len(resolved) != 1 {
		t.Fatalf("expected validateNativeFiles to accept regular file, got %v err=%v", resolved, err)
	}
	if _, err := validateNativeFiles([]string{tmpDir}); err == nil {
		t.Fatalf("expected validateNativeFiles to reject directory path")
	}
	if _, err := validateNativeFiles([]string{filepath.Join(tmpDir, "missing.txt")}); err == nil {
		t.Fatalf("expected validateNativeFiles to reject missing file")
	}

	// Extension @-mention normalization and deduplication.
	p1 := applyWebExtensions("Summarize this talk https://youtu.be/abc", []string{"youtube", "yt"})
	if p1 != "@YouTube Summarize this talk https://youtu.be/abc" {
		t.Fatalf("unexpected applyWebExtensions(youtube): %q", p1)
	}
	p2 := applyWebExtensions("Check @Gmail for invoice", []string{"gmail", "drive"})
	if p2 != "@Google Drive Check @Gmail for invoice" {
		t.Fatalf("unexpected applyWebExtensions(dedup): %q", p2)
	}

	// Gem URL resolution and domain safety check.
	g1, err := resolveGemURL("storybook", 2)
	if err != nil || g1 != "https://gemini.google.com/u/2/gem/storybook" {
		t.Fatalf("resolveGemURL(storybook, 2) = %q, %v", g1, err)
	}
	g2, err := resolveGemURL("https://gemini.google.com/gem/abc123", 1)
	if err != nil || g2 != "https://gemini.google.com/u/1/gem/abc123" {
		t.Fatalf("resolveGemURL(full, 1) = %q, %v", g2, err)
	}
	if _, err := resolveGemURL("https://evil.example.com/gem/abc", 0); err == nil {
		t.Fatalf("expected resolveGemURL to reject non-gemini.google.com host")
	}

	// Image full-res URL upgrade.
	if got := upgradeGoogleImageURL("https://lh3.googleusercontent.com/gg/abc=s512-rj"); got != "https://lh3.googleusercontent.com/gg/abc=s0" {
		t.Fatalf("upgradeGoogleImageURL = %q", got)
	}
	if got := upgradeGoogleImageURL("https://example.com/img=s512"); got != "https://example.com/img=s512" {
		t.Fatalf("non-google URL should not be modified: %q", got)
	}

	// Media extension detection.
	if ext := mediaExtFromMime("video", "video/mp4"); ext != ".mp4" {
		t.Fatalf("mediaExtFromMime(video/mp4) = %q", ext)
	}
	if ext := mediaExtFromMime("audio", "audio/wav"); ext != ".wav" {
		t.Fatalf("mediaExtFromMime(audio/wav) = %q", ext)
	}
}

func TestRunNativeCanvasExtractionContinueTaskAndTabCleanup(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	_ = store.UpdateState(func(st *WebState) {
		st.Accounts = []*WebQuota{{Account: "pro@example.com", AuthUser: 1, Plan: "Google AI Pro", H5Rem: floatPtr(90), D7Rem: floatPtr(95)}}
	})

	var mu sync.Mutex
	var openedURLs []string
	var closedIDs []string
	promptCount := 0
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/json/version":
			_ = json.NewEncoder(w).Encode(CDPVersion{Browser: "Chrome/Test"})
		case r.URL.Path == "/json/list":
			_ = json.NewEncoder(w).Encode([]CDPTarget{})
		case r.URL.Path == "/json/new":
			mu.Lock()
			rawQ, _ := url.QueryUnescape(r.URL.RawQuery)
			openedURLs = append(openedURLs, rawQ)
			tabID := fmt.Sprintf("tab-%d", len(openedURLs))
			mu.Unlock()
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/" + tabID
			_ = json.NewEncoder(w).Encode(CDPTarget{ID: tabID, Type: "page", URL: rawQ, WebSocketDebuggerURL: wsURL})
		case strings.HasPrefix(r.URL.Path, "/json/activate/"):
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/json/close/"):
			mu.Lock()
			closedIDs = append(closedIDs, strings.TrimPrefix(r.URL.Path, "/json/close/"))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/ws/"):
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			for {
				var msg struct {
					ID     int64           `json:"id"`
					Method string          `json:"method"`
					Params json.RawMessage `json:"params"`
				}
				if err := conn.ReadJSON(&msg); err != nil {
					return
				}
				replyVal := func(v any) {
					_ = conn.WriteJSON(map[string]any{
						"id":     msg.ID,
						"result": map[string]any{"result": map[string]any{"value": v}},
					})
				}
				switch msg.Method {
				case "Page.enable", "Input.dispatchKeyEvent", "Browser.grantPermissions":
					_ = conn.WriteJSON(map[string]any{"id": msg.ID, "result": map[string]any{}})
				case "Input.insertText":
					mu.Lock()
					promptCount++
					mu.Unlock()
					_ = conn.WriteJSON(map[string]any{"id": msg.ID, "result": map[string]any{}})
				case "Runtime.evaluate":
					var p struct {
						Expression string `json:"expression"`
					}
					_ = json.Unmarshal(msg.Params, &p)
					expr := p.Expression
					switch {
					case strings.Contains(expr, "has_editor"):
						replyVal(map[string]any{"url": "https://gemini.google.com/u/1/app/chat-xyz", "has_editor": true, "body_sample": ""})
					case strings.Contains(expr, "上传和工具") || strings.Contains(expr, "cdk-overlay-container") || strings.Contains(expr, "execCommand") || strings.Contains(expr, "send-button"):
						replyVal(true)
					case strings.Contains(expr, "code-immersive-panel"):
						replyVal(map[string]any{"title": "Dashboard.html", "content": "<html><body>Canvas OK</body></html>"})
					case expr == "location.href":
						replyVal("https://gemini.google.com/u/1/app/chat-xyz")
					case strings.Contains(expr, "ed_len"):
						mu.Lock()
						c := promptCount
						mu.Unlock()
						replyVal(map[string]any{"uq": c, "mr": c, "nodes": c, "generating": false, "url": "https://gemini.google.com/u/1/app/chat-xyz", "ed_len": 0})
					case strings.Contains(expr, "last_text"):
						mu.Lock()
						c := promptCount
						mu.Unlock()
						replyVal(map[string]any{"count": c, "last_text": "Created in Canvas!", "generating": false, "body_sample": ""})
					default:
						replyVal(true)
					}
				}
			}
		}
	}))
	defer srv.Close()

	outFile := filepath.Join(dir, "canvas_out.html")
	res1, err := RunNative(context.Background(), store, NativeRequest{
		Prompt: "Build a dashboard",
		Tool:   NativeToolCanvas,
		SaveTo: outFile,
		CDPURL: srv.URL,
	})
	if err != nil {
		t.Fatalf("RunNative(canvas) failed: %v", err)
	}
	if res1.CanvasTitle != "Dashboard.html" || !strings.Contains(res1.CanvasContent, "Canvas OK") {
		t.Fatalf("expected Canvas artifact extracted, got title=%q content=%q", res1.CanvasTitle, res1.CanvasContent)
	}
	if savedBytes, err := os.ReadFile(outFile); err != nil || !strings.Contains(string(savedBytes), "Canvas OK") {
		t.Fatalf("expected SaveTo to contain CanvasContent, got %q err=%v", string(savedBytes), err)
	}
	if res1.PageURL != "https://gemini.google.com/u/1/app/chat-xyz" {
		t.Fatalf("expected PageURL captured, got %q", res1.PageURL)
	}

	// Second call continues the exact same chat via ContinueTask without specifying Account or ChatURL.
	res2, err := RunNative(context.Background(), store, NativeRequest{
		Prompt:       "Add dark mode",
		ContinueTask: res1.TaskID,
		CDPURL:       srv.URL,
	})
	if err != nil {
		t.Fatalf("RunNative(continue_task) failed: %v", err)
	}
	if res2.AuthUser != 1 {
		t.Fatalf("expected ContinueTask to preserve AuthUser=1, got %d", res2.AuthUser)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(openedURLs) != 2 || openedURLs[1] != "https://gemini.google.com/u/1/app/chat-xyz" {
		t.Fatalf("expected second tab to open saved chat URL, got %v", openedURLs)
	}
	if len(closedIDs) != 2 {
		t.Fatalf("expected both ephemeral tabs closed cleanly, got closedIDs=%v", closedIDs)
	}
}

func TestStartNativeAsyncValidationFailureAndCancelPreservation(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	orch := NewOrchestrator(store)
	waitFalse := false

	// 1. Invalid continue_task must fail synchronously (no zombie TaskRunning created).
	if _, _, err := orch.StartNative(context.Background(), NativeRequest{
		Prompt:       "Follow up",
		ContinueTask: "webn-doesnotexist",
		Wait:         &waitFalse,
	}); err == nil {
		t.Fatalf("expected StartNative(wait=false) with unknown continue_task to fail synchronously")
	}
	if len(store.LoadState().Tasks) != 0 {
		t.Fatalf("expected 0 tasks persisted on validation failure, got %d", len(store.LoadState().Tasks))
	}

	// 2. Early background failure (ErrWebLoginRequired) must transition to TaskNeedsHuman, not stick in TaskRunning.
	_, taskLogin, err := orch.StartNative(context.Background(), NativeRequest{
		Prompt: "Hello",
		CDPURL: "http://127.0.0.1:1", // unreachable port + empty profile => ErrWebLoginRequired
		Wait:   &waitFalse,
	})
	if err != nil || taskLogin == nil {
		t.Fatalf("expected async task launch, got task=%v err=%v", taskLogin, err)
	}
	deadline := time.Now().Add(6 * time.Second)
	var finalLogin *DelegateTask
	for time.Now().Before(deadline) {
		finalLogin = store.FindTask(taskLogin.ID)
		if finalLogin != nil && finalLogin.Status != TaskRunning {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if finalLogin == nil || finalLogin.Status != TaskNeedsHuman {
		t.Fatalf("expected early login failure to transition task to needs_human, got %+v", finalLogin)
	}

	// 3. Cancelling an in-flight async native task must preserve TaskCancelled (never overwritten as TaskFailed).
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/json/version":
			_ = json.NewEncoder(w).Encode(CDPVersion{Browser: "Chrome/Test"})
		case r.URL.Path == "/json/list":
			_ = json.NewEncoder(w).Encode([]CDPTarget{})
		case r.URL.Path == "/json/new":
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/cancel-tab"
			_ = json.NewEncoder(w).Encode(CDPTarget{ID: "cancel-tab", Type: "page", URL: GeminiAppURL, WebSocketDebuggerURL: wsURL})
		case strings.HasPrefix(r.URL.Path, "/json/activate/"), strings.HasPrefix(r.URL.Path, "/json/close/"):
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/ws/"):
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			for {
				var msg struct {
					ID     int64           `json:"id"`
					Method string          `json:"method"`
					Params json.RawMessage `json:"params"`
				}
				if err := conn.ReadJSON(&msg); err != nil {
					return
				}
				replyVal := func(v any) {
					_ = conn.WriteJSON(map[string]any{
						"id":     msg.ID,
						"result": map[string]any{"result": map[string]any{"value": v}},
					})
				}
				switch msg.Method {
				case "Page.enable", "Input.dispatchKeyEvent", "Input.insertText":
					_ = conn.WriteJSON(map[string]any{"id": msg.ID, "result": map[string]any{}})
				case "Runtime.evaluate":
					var p struct {
						Expression string `json:"expression"`
					}
					_ = json.Unmarshal(msg.Params, &p)
					switch {
					case strings.Contains(p.Expression, "has_editor"):
						replyVal(map[string]any{"url": GeminiAppURL, "has_editor": true, "body_sample": ""})
					case strings.Contains(p.Expression, "last_text"):
						// Stay generating forever until cancelled.
						replyVal(map[string]any{"count": 1, "last_text": "still generating...", "generating": true, "body_sample": ""})
					default:
						replyVal(true)
					}
				}
			}
		}
	}))
	defer srv.Close()

	_, cancelTask, err := orch.StartNative(context.Background(), NativeRequest{
		Prompt: "Long running query",
		CDPURL: srv.URL,
		Wait:   &waitFalse,
	})
	if err != nil || cancelTask == nil {
		t.Fatalf("expected async task launch for cancel test, got err=%v", err)
	}
	time.Sleep(400 * time.Millisecond)
	if !orch.Cancel(cancelTask.ID) {
		t.Fatalf("expected Cancel(%s) to return true", cancelTask.ID)
	}
	// Wait for background goroutine teardown to complete and verify TaskCancelled is preserved.
	time.Sleep(500 * time.Millisecond)
	gotCancelled := store.FindTask(cancelTask.ID)
	if gotCancelled == nil || gotCancelled.Status != TaskCancelled {
		t.Fatalf("expected cancelled task to remain %q, got %+v", TaskCancelled, gotCancelled)
	}
}

func TestValidateNativeFilesAndStreamingMediaDownload(t *testing.T) {
	dir := t.TempDir()

	// Regular files and symlinks to readable files are accepted without artificial filename blocking.
	cfgFile := filepath.Join(dir, ".env.local")
	if err := os.WriteFile(cfgFile, []byte("SAMPLE=1\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	aliasLink := filepath.Join(dir, "innocent.txt")
	if err := os.Symlink(cfgFile, aliasLink); err == nil {
		if resolved, err := validateNativeFiles([]string{aliasLink}); err != nil || len(resolved) != 1 {
			t.Fatalf("expected symlink to readable file to be allowed, got %v err=%v", resolved, err)
		}
	}

	// acquireCDPSubmitLock must honor context cancellation instead of deadlocking.
	release, err := acquireCDPSubmitLock(context.Background(), "http://127.0.0.1:9999")
	if err != nil {
		t.Fatalf("acquireCDPSubmitLock: %v", err)
	}
	cCtx, cCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cCancel()
	if _, err := acquireCDPSubmitLock(cCtx, "http://127.0.0.1:9999"); !errors.Is(err, context.DeadlineExceeded) {
		release()
		t.Fatalf("expected DeadlineExceeded while lock held, got %v", err)
	}
	release()

	// Streaming Go HTTP media download must send CDP cookies, save valid MP4, and reject HTML error pages.
	mediaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.mp4":
			if !strings.Contains(r.Header.Get("Cookie"), "SID=secret-cookie") {
				http.Error(w, "missing cookie", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("FAKE-MP4-BYTES"))
		case "/html-err.mp4":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html>login required</html>"))
		}
	}))
	defer mediaSrv.Close()

	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	cdpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var msg struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Method == "Network.getCookies" {
				_ = conn.WriteJSON(map[string]any{
					"id": msg.ID,
					"result": map[string]any{
						"cookies": []map[string]any{{"name": "SID", "value": "secret-cookie"}},
					},
				})
			}
		}
	}))
	defer cdpSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(cdpSrv.URL, "http")
	sess, err := DialCDP(context.Background(), wsURL)
	if err != nil {
		t.Fatalf("DialCDP: %v", err)
	}
	defer sess.Close()

	outMP4 := filepath.Join(dir, "veo_out.mp4")
	gotPath, err := streamAuthenticatedMediaToDisk(context.Background(), sess, mediaSrv.URL+"/ok.mp4", "video", "video/mp4", outMP4, "webn-test", 0, 1)
	if err != nil || gotPath != outMP4 {
		t.Fatalf("streamAuthenticatedMediaToDisk(ok.mp4) failed: path=%q err=%v", gotPath, err)
	}
	raw, _ := os.ReadFile(outMP4)
	if string(raw) != "FAKE-MP4-BYTES" {
		t.Fatalf("unexpected streamed mp4 payload: %q", string(raw))
	}

	if _, err := streamAuthenticatedMediaToDisk(context.Background(), sess, mediaSrv.URL+"/html-err.mp4", "video", "video/mp4", filepath.Join(dir, "bad.mp4"), "webn-test", 0, 1); err == nil {
		t.Fatalf("expected HTML payload to be rejected by streamAuthenticatedMediaToDisk")
	}

	// Artifact badges formatting for CLI/TUI task tables.
	if got := FormatTaskArtifactBadges(&DelegateTask{SavedVideos: []string{"/a.mp4"}, Sources: []string{"https://x"}}); got != "vid:1 src:1" {
		t.Fatalf("FormatTaskArtifactBadges = %q", got)
	}
	if got := FormatTaskArtifactBadges(&DelegateTask{CanvasTitle: "App.html", SavedTo: "/tmp/app.html"}); got != "canvas saved" {
		t.Fatalf("FormatTaskArtifactBadges(canvas) = %q", got)
	}
}

func TestLooksLikeLoadedUsagePageIgnoresIndeterminateSpinner(t *testing.T) {
	sidebarOnly := "Gemini · 发起新对话 · 全部 · Metric Summary Request · Friendly Greeting · 仿生人大模型情商评测基准"
	indeterminate := []progressDOM{{Label: "", HasValue: false, HasWidth: false}}
	if looksLikeLoadedUsagePage(sidebarOnly, indeterminate) {
		t.Fatalf("indeterminate loading progressbar should not mark usage page as loaded")
	}
	determinate := []progressDOM{{Label: "5-Hour Window", ValueNow: 91, ValueMax: 100, HasValue: true}}
	if !looksLikeLoadedUsagePage(sidebarOnly, determinate) {
		t.Fatalf("determinate progressbar with body should mark usage page as loaded")
	}
}

func TestHasNewReplyStartedIgnoresStalePreviousTurn(t *testing.T) {
	prev := geminiReplyState{Count: 4, MRCount: 1, LastText: "Paris"}
	same := geminiReplyState{Count: 4, MRCount: 1, LastText: "Paris"}
	if hasNewReplyStarted(same, prev, same.LastText) {
		t.Fatalf("identical previous turn state must not trigger startedReply")
	}
	newMR := geminiReplyState{Count: 5, MRCount: 2, LastText: ""}
	if !hasNewReplyStarted(newMR, prev, newMR.LastText) {
		t.Fatalf("incremented MRCount should trigger startedReply")
	}
	changedText := geminiReplyState{Count: 4, MRCount: 1, LastText: "France."}
	if !hasNewReplyStarted(changedText, prev, changedText.LastText) {
		t.Fatalf("changed reply text should trigger startedReply")
	}
}

func TestNativeToolChipKeywords(t *testing.T) {
	for _, tc := range []struct {
		tool NativeTool
		want string
	}{
		{NativeToolDeepResearch, "deep research"},
		{NativeToolCanvas, "canvas"},
		{NativeToolVideo, "veo"},
		{NativeToolMusic, "lyria"},
		{NativeToolImage, "imagen"},
	} {
		kws := nativeToolChipKeywords(tc.tool)
		found := false
		for _, k := range kws {
			if k == tc.want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("nativeToolChipKeywords(%q) = %v, missing %q", tc.tool, kws, tc.want)
		}
	}
}

func TestParseBridgeToolCallsAndFinalReportUnfencedDOM(t *testing.T) {
	domToolReply := "代码段\n{\"tool\":\"batch_read\",\"args\":{\"paths\":[\"internal/webagent/types.go\"]}}\n"
	calls := ParseBridgeToolCalls(domToolReply)
	if len(calls) != 1 || calls[0].Tool != "batch_read" {
		t.Fatalf("expected 1 unfenced batch_read tool call, got %+v", calls)
	}
	if _, ok := extractExplicitFinalReport(domToolReply, "web-1"); ok {
		t.Fatalf("tool call payload must not be misclassified as final report")
	}

	domFinalReply := "Code snippet\n{\"status\":\"completed\",\"summary\":\"DefaultCDPPort is 9222\",\"files_changed\":[],\"verification\":\"checked types.go\"}\n"
	rep, ok := extractExplicitFinalReport(domFinalReply, "web-1")
	if !ok || rep == nil || rep.Summary != "DefaultCDPPort is 9222" {
		t.Fatalf("expected unfenced final report, got ok=%v rep=%+v", ok, rep)
	}
}
