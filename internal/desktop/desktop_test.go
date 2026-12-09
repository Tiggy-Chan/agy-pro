package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/seamless"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func TestControlServerAuthLiveSwitchAndStaleCleanup(t *testing.T) {
	tmp := t.TempDir()
	v := vault.New(filepath.Join(tmp, "pool"))
	for _, em := range []string{"alice@example.com", "bob@example.com"} {
		tok := filepath.Join(tmp, em+".tok")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token": map[string]any{
				"access_token":  "tok-" + em,
				"refresh_token": "ref-" + em,
				"expiry":        "2030-01-01T00:00:00Z",
			},
		})
		_ = os.WriteFile(tok, raw, 0o600)
		if _, err := v.ImportTokenFile(tok); err != nil {
			t.Fatalf("import %s: %v", em, err)
		}
	}

	var switchedTo atomic.Value
	var csPtr atomic.Pointer[ControlServer]
	prov := seamless.NewVaultTokenProvider(v, "/usr/bin/true", "alice@example.com", 0, true, func(oldE, newE, reason string) {
		switchedTo.Store(newE)
		if c := csPtr.Load(); c != nil {
			c.RecordSwitch(oldE, newE, reason)
		}
	})

	cs, err := StartControlServer(v.StateDir, prov, LiveState{
		PID:         os.Getpid(),
		AppBin:      "/opt/Antigravity/antigravity",
		ProxyAddr:   "127.0.0.1:41234",
		ActiveEmail: "alice@example.com",
		StartedAt:   float64(time.Now().Unix()),
	})
	if err != nil {
		t.Fatalf("StartControlServer: %v", err)
	}
	csPtr.Store(cs)
	defer cs.Close()

	// 1. Unauthorized request must be rejected with 401
	resp, err := http.Get(cs.URL() + "/status")
	if err != nil {
		t.Fatalf("GET /status: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", resp.StatusCode)
	}

	// 2. QueryLiveStatus returns public state with ControlToken redacted
	st, err := QueryLiveStatus(context.Background(), v.StateDir)
	if err != nil || st == nil || st.ActiveEmail != "alice@example.com" || st.ControlToken != "" {
		t.Fatalf("unexpected QueryLiveStatus: %+v err=%v", st, err)
	}

	// 3. RequestLiveSwitch hot-swaps and locks active serving account to bob@example.com in-place
	updated, err := RequestLiveSwitch(context.Background(), v.StateDir, "bob@example.com", "test switch")
	if err != nil {
		t.Fatalf("RequestLiveSwitch: %v", err)
	}
	gotSwitched, _ := switchedTo.Load().(string)
	if updated.ActiveEmail != "bob@example.com" || !updated.Locked || updated.PinnedEmail != "bob@example.com" || updated.FailoverCount != 1 || gotSwitched != "bob@example.com" {
		t.Fatalf("expected hot-swap & lock to bob@example.com, got %+v switchedTo=%q", updated, gotSwitched)
	}
	if got := prov.CurrentEmail(); got != "bob@example.com" {
		t.Fatalf("expected provider CurrentEmail=bob@example.com, got %q", got)
	}

	// 3b. RequestLiveUnpin releases the manual lock while preserving active account
	unlocked, err := RequestLiveUnpin(context.Background(), v.StateDir)
	if err != nil {
		t.Fatalf("RequestLiveUnpin: %v", err)
	}
	if unlocked.Locked || unlocked.PinnedEmail != "" || unlocked.ActiveEmail != "bob@example.com" {
		t.Fatalf("expected unlocked state on bob@example.com, got %+v", unlocked)
	}

	// 3c. RequestLiveNext advances back to alice@example.com without setting manual lock
	nextSt, err := RequestLiveNext(context.Background(), v.StateDir, "", "", "manual-slash-next")
	if err != nil {
		t.Fatalf("RequestLiveNext: %v", err)
	}
	if nextSt.ActiveEmail != "alice@example.com" || nextSt.Locked {
		t.Fatalf("expected RequestLiveNext -> alice@example.com (locked=false), got %+v", nextSt)
	}

	// 4. Close removes desktop-live.json; stale dead PID file is cleaned on LoadLiveState
	cs.Close()
	if stAfter, err := LoadLiveState(v.StateDir); err != nil || stAfter != nil {
		t.Fatalf("expected nil LiveState after Close, got %+v err=%v", stAfter, err)
	}
	staleRaw, _ := json.Marshal(LiveState{PID: 99999999, ActiveEmail: "stale@example.com"})
	_ = os.WriteFile(LiveStatePath(v.StateDir), staleRaw, 0o600)
	if stDead, err := LoadLiveState(v.StateDir); err != nil || stDead != nil {
		t.Fatalf("expected stale dead-PID state cleaned, got %+v err=%v", stDead, err)
	}
	if _, statErr := os.Stat(LiveStatePath(v.StateDir)); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale desktop-live.json removed, statErr=%v", statErr)
	}
}

func TestInstallShortcutContainsAppSubcommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	dst, err := InstallShortcut("/usr/local/bin/agy-pro")
	if err != nil {
		t.Fatalf("InstallShortcut: %v", err)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("stat shortcut %s: %v", dst, err)
	}
	if runtime.GOOS == "linux" && !info.IsDir() {
		raw, err := os.ReadFile(dst)
		if err != nil {
			t.Fatalf("read shortcut %s: %v", dst, err)
		}
		if !strings.Contains(string(raw), "agy-pro") || !strings.Contains(string(raw), " app") {
			t.Fatalf("unexpected shortcut contents:\n%s", string(raw))
		}
	}
}

func TestBuildDarwinAppBundleAndWindowsShortcutScript(t *testing.T) {
	tmp := t.TempDir()
	iconSrc := filepath.Join(tmp, "icon.icns")
	_ = os.WriteFile(iconSrc, []byte("ICNS-FAKE"), 0o644)

	appDir := filepath.Join(tmp, "Antigravity (agy-pro).app")
	if err := BuildDarwinAppBundle(appDir, "/opt/my'bin/agy-pro", iconSrc); err != nil {
		t.Fatalf("BuildDarwinAppBundle: %v", err)
	}
	plistRaw, err := os.ReadFile(filepath.Join(appDir, "Contents", "Info.plist"))
	if err != nil || !strings.Contains(string(plistRaw), "CFBundleExecutable") || !strings.Contains(string(plistRaw), "AppIcon") {
		t.Fatalf("invalid Info.plist: %s err=%v", string(plistRaw), err)
	}
	launchRaw, err := os.ReadFile(filepath.Join(appDir, "Contents", "MacOS", "launcher"))
	if err != nil || !strings.Contains(string(launchRaw), `'/opt/my'\''bin/agy-pro' app "$@"`) {
		t.Fatalf("invalid launcher script: %s err=%v", string(launchRaw), err)
	}
	if _, err := os.Stat(filepath.Join(appDir, "Contents", "Resources", "AppIcon.icns")); err != nil {
		t.Fatalf("expected copied AppIcon.icns: %v", err)
	}
	if err := BuildDarwinAppBundle(appDir, "/bad\nbin", ""); err == nil {
		t.Fatalf("expected error for newline in binary path")
	}

	ps, err := BuildWindowsShortcutScript(`C:\Users\O'Brien\Antigravity.lnk`, `C:\Users\O'Brien\$(calc)\agy-pro.exe`, `C:\Program Files\Antigravity\Antigravity.exe`)
	if err != nil {
		t.Fatalf("BuildWindowsShortcutScript: %v", err)
	}
	if !strings.Contains(ps, `'C:\Users\O''Brien\Antigravity.lnk'`) || !strings.Contains(ps, `$sc.WindowStyle = 7`) || !strings.Contains(ps, `Antigravity.exe,0`) {
		t.Fatalf("unexpected PowerShell script: %s", ps)
	}
	psSmart, err := BuildWindowsShortcutScript("C:\\Users\\O\u2019Brien\\App.lnk", "C:\\agy-pro.exe", "")
	if err != nil || !strings.Contains(psSmart, "O\u2019\u2019Brien") || EncodePowerShellUTF16LE(psSmart) == "" {
		t.Fatalf("expected Unicode smart single quote escaped & UTF-16LE encoded: %q err=%v", psSmart, err)
	}
	if _, err := BuildWindowsShortcutScript("a\nb.lnk", "agy-pro.exe", ""); err == nil {
		t.Fatalf("expected control char rejection")
	}
}
