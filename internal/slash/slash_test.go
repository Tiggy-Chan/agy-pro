package slash

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/desktop"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/seamless"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func fptr(v float64) *float64 { return &v }

func seedVaultAccounts(t *testing.T, emails ...string) *vault.Vault {
	t.Helper()
	tmp := t.TempDir()
	v := vault.New(filepath.Join(tmp, "pool"))
	for _, em := range emails {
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
	return v
}

func TestParseCommand(t *testing.T) {
	cases := []struct {
		raw  string
		kind CmdKind
		args string
	}{
		{"/next", CmdNext, ""},
		{"  /next bob  ", CmdNext, "bob"},
		{"/agy-pro:next --pool claude", CmdNext, "--pool claude"},
		{"/agy-next --mask", CmdNext, "--mask"},
		{"please run /next later", CmdNone, ""},
		{"/next\nsecond line", CmdNone, ""},
		{"/compact", CmdNone, ""},
		{"", CmdNone, ""},
	}
	for _, tc := range cases {
		got := ParseCommand(tc.raw)
		if got.Kind != tc.kind || strings.Join(got.Args, " ") != tc.args {
			t.Errorf("ParseCommand(%q) = (%v, %q), want (%v, %q)", tc.raw, got.Kind, strings.Join(got.Args, " "), tc.kind, tc.args)
		}
	}
}

func TestHandlePreInvocationFastPass(t *testing.T) {
	v := seedVaultAccounts(t, "alice@example.com")

	// Normal prompt -> empty JSON `{}`
	var out bytes.Buffer
	rc := HandlePreInvocation(v, strings.NewReader(`{"invocationNum":0,"lastUserInput":"fix this bug"}`), &out)
	if rc != 0 || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected {} for normal prompt, got rc=%d out=%q", rc, out.String())
	}

	// invocationNum > 0 -> empty JSON `{}` even if lastUserInput was /next
	out.Reset()
	rc = HandlePreInvocation(v, strings.NewReader(`{"invocationNum":1,"lastUserInput":"/next"}`), &out)
	if rc != 0 || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected {} for invocationNum>0, got rc=%d out=%q", rc, out.String())
	}
}

func TestHandlePreInvocationLiveCtrlRespectsReserveAndPin(t *testing.T) {
	v := seedVaultAccounts(t, "a@example.com", "low@example.com", "good@example.com")
	now := float64(time.Now().Unix())
	_ = v.UpdateState(func(s *vault.State) {
		s.Active = "a@example.com"
		s.Strategy = vault.StrategyBalanced
		s.ReservePct = 2
		s.ReserveConfigured = true
		s.Quotas["a@example.com"] = &vault.Quota{H5Used: fptr(10), H5Rem: fptr(90), D7Used: fptr(10), D7Rem: fptr(90), At: now}
		// 1% remaining <= 2% reserve -> should be skipped by bare `/next`
		s.Quotas["low@example.com"] = &vault.Quota{H5Used: fptr(0), H5Rem: fptr(100), D7Used: fptr(99), D7Rem: fptr(1), At: now}
		// 4% remaining > 2% reserve -> eligible under default 2% reserve!
		s.Quotas["good@example.com"] = &vault.Quota{H5Used: fptr(0), H5Rem: fptr(100), D7Used: fptr(96), D7Rem: fptr(4), At: now}
	})

	prov := seamless.NewVaultTokenProvider(v, "/usr/bin/true", "a@example.com", 2, true, nil)
	proxy, err := seamless.Start(seamless.Options{Provider: prov, TempDir: t.TempDir()})
	if err != nil {
		t.Fatalf("seamless.Start: %v", err)
	}
	defer proxy.Close()

	t.Setenv(vault.CtrlURLEnvKey, proxy.CtrlURL())
	t.Setenv(vault.CtrlTokenEnvKey, proxy.CtrlToken())

	// 1. Bare /next must respect reserve=2% (skip low@ 1%, pick good@ 4%), terminate with 0 tokens,
	//    NOT put a@ in cooldown, and stay pinned under balanced strategy.
	var out bytes.Buffer
	rc := HandlePreInvocation(v, strings.NewReader(`{"invocationNum":0,"lastUserInput":"/next","modelName":"gemini-4-neon"}`), &out)
	if rc != 0 {
		t.Fatalf("expected rc=0, got %d", rc)
	}
	var resp hookResponse
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid hook response JSON: %v (%s)", err, out.String())
	}
	if resp.TerminationBehavior != "terminate" || len(resp.InjectSteps) != 1 || resp.InjectSteps[0].ErrorMessage == nil {
		t.Fatalf("expected terminate + errorMessage, got %+v", resp)
	}
	if !strings.Contains(resp.InjectSteps[0].ErrorMessage.UserMessage, "good@example.com") {
		t.Fatalf("expected switch to good@example.com (4%% > 2%% reserve), got: %s", resp.InjectSteps[0].ErrorMessage.UserMessage)
	}
	if got := prov.CurrentEmail(); got != "good@example.com" {
		t.Fatalf("expected provider CurrentEmail=good@example.com, got %q", got)
	}
	// Must NOT bounce back to a@example.com (90%) under balanced strategy!
	curForGemini, _, err := prov.CurrentForPool(router.PoolGemini)
	if err != nil || curForGemini != "good@example.com" {
		t.Fatalf("expected CurrentForPool to honor /next pin good@example.com under balanced, got %q err=%v", curForGemini, err)
	}
	// Old account must NOT be put into cooldown!
	if cd := v.LoadState().Cooldowns["a@example.com"]; cd != nil {
		t.Fatalf("manual /next must not penalize old account with cooldown, got %+v", cd)
	}

	// 2. Explicit `/next low` locks onto the 1% LOW account despite reserve=2%
	out.Reset()
	rc = HandlePreInvocation(v, strings.NewReader(`{"invocationNum":0,"lastUserInput":"/next low"}`), &out)
	if rc != 0 {
		t.Fatalf("expected rc=0, got %d", rc)
	}
	if prov.CurrentEmail() != "low@example.com" {
		t.Fatalf("expected explicit /next low -> low@example.com, got %q", prov.CurrentEmail())
	}
	pinned, locked := prov.PinnedEmail()
	if pinned != "low@example.com" || !locked {
		t.Fatalf("expected locked pin on low@example.com, got pinned=%q locked=%v", pinned, locked)
	}
	curAfterLock, _, _ := prov.CurrentForPool(router.PoolGemini)
	if curAfterLock != "low@example.com" {
		t.Fatalf("expected CurrentForPool to honor locked LOW account, got %q", curAfterLock)
	}
}

func TestHandlePreInvocationDesktopFallback(t *testing.T) {
	v := seedVaultAccounts(t, "desk1@example.com", "desk2@example.com")
	prov := seamless.NewVaultTokenProvider(v, "/usr/bin/true", "desk1@example.com", 2, true, nil)
	cs, err := desktop.StartControlServer(v.StateDir, prov, desktop.LiveState{
		PID:         os.Getpid(),
		ActiveEmail: "desk1@example.com",
		StartedAt:   float64(time.Now().Unix()),
	})
	if err != nil {
		t.Fatalf("StartControlServer: %v", err)
	}
	defer cs.Close()

	// Ensure CLI env vars are empty so hook exercises Desktop fallback via desktop-live.json
	t.Setenv(vault.CtrlURLEnvKey, "")
	t.Setenv(vault.CtrlTokenEnvKey, "")

	var out bytes.Buffer
	payload := `{"invocationNum":0,"lastUserInput":"/next","artifactDirectoryPath":"/home/u/.gemini/antigravity/brain/conv-1"}`
	if rc := HandlePreInvocation(v, strings.NewReader(payload), &out); rc != 0 {
		t.Fatalf("expected rc=0, got %d", rc)
	}
	if prov.CurrentEmail() != "desk2@example.com" {
		t.Fatalf("expected Desktop fallback switch to desk2@example.com, got %q (out=%s)", prov.CurrentEmail(), out.String())
	}
}

func TestHandlePreInvocationUnmanagedFallback(t *testing.T) {
	v := seedVaultAccounts(t, "u1@example.com", "u2@example.com")
	_ = v.UpdateState(func(s *vault.State) { s.Active = "u1@example.com" })
	t.Setenv(vault.CtrlURLEnvKey, "")
	t.Setenv(vault.CtrlTokenEnvKey, "")

	var out bytes.Buffer
	payload := `{"invocationNum":0,"lastUserInput":"/next","artifactDirectoryPath":"/home/u/.gemini/antigravity-cli/brain/conv-2"}`
	if rc := HandlePreInvocation(v, strings.NewReader(payload), &out); rc != 0 {
		t.Fatalf("expected rc=0, got %d", rc)
	}
	if got := v.LoadState().Active; got != "u2@example.com" {
		t.Fatalf("expected unmanaged fallback to persist u2@example.com, got %q", got)
	}
}

func TestReadLatestContextTokensAndHighContextWarning(t *testing.T) {
	trPath := filepath.Join(t.TempDir(), "transcript.jsonl")
	lines := strings.Join([]string{
		`{"type":"USER_INPUT","content":"hi"}`,
		`{"type":"PLANNER_RESPONSE","input_tokens":12000,"cache_read_tokens":40000}`,
		`{"type":"PLANNER_RESPONSE","input_tokens":15000,"cache_read_tokens":260000}`,
	}, "\n") + "\n"
	if err := os.WriteFile(trPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadLatestContextTokens(trPath); got != 275000 {
		t.Fatalf("expected 275000, got %d", got)
	}
	v := seedVaultAccounts(t, "a1@example.com", "a2@example.com")
	res := nextResult{live: true, oldEmail: "a1@example.com", newEmail: "a2@example.com", ctxTokens: 275000}
	plain := formatNextPlain(v, res)
	if !strings.Contains(plain, "275k") {
		t.Fatalf("expected high-context warning with 275k in plain output, got: %s", plain)
	}
	lowRes := nextResult{live: true, oldEmail: "a1@example.com", newEmail: "a2@example.com", ctxTokens: 80000}
	lowPlain := formatNextPlain(v, lowRes)
	if strings.Contains(lowPlain, "80k") {
		t.Fatalf("did not expect warning below 200k, got: %s", lowPlain)
	}
}
