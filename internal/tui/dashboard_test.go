package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Tiggy-Chan/agy-pro/internal/colab"
	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/usage"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

func fptr(v float64) *float64 { return &v }

func TestDashboardAutoRefreshClearsStaleCooldown(t *testing.T) {
	tmp := t.TempDir()
	v := vault.New(filepath.Join(tmp, "pool"))
	tok := filepath.Join(tmp, "alice.tok")
	raw, _ := json.Marshal(map[string]any{
		"id_token_email": "alice@example.com",
		"token":          map[string]any{"access_token": "a", "refresh_token": "r", "expiry": "2030-01-01T00:00:00Z"},
	})
	_ = os.WriteFile(tok, raw, 0o600)
	if _, err := v.ImportTokenFile(tok); err != nil {
		t.Fatalf("import failed: %v", err)
	}

	now := float64(time.Now().Unix())
	_ = v.UpdateState(func(s *vault.State) {
		s.Active = "alice@example.com"
		s.Cooldowns["alice@example.com"] = &vault.Cooldown{
			Until:  now + 5*86400,
			Reason: "7d quota exhausted",
			At:     now - 3600,
		}
		s.Quotas["alice@example.com"] = &vault.Quota{
			H5Used: fptr(0), H5Rem: fptr(100),
			D7Used: fptr(100), D7Rem: fptr(0), D7Reset: now + 5*86400,
			At: now - 3600,
		}
	})

	m := newModel(v, "/usr/bin/true")
	// 1. Auto-refresh on open must enqueue stale/exhausted account
	next, cmd := m.Update(autoRefreshStartMsg{})
	m = next.(model)
	if cmd == nil || !m.refreshing["alice@example.com"] {
		t.Fatalf("expected autoRefreshStartMsg to start probe for stale exhausted account")
	}

	// 2. When Google returns early reset (100% remaining), probeDoneMsg must clear stale cooldown!
	next, _ = m.Update(probeDoneMsg{
		email: "alice@example.com",
		q: &vault.Quota{
			H5Used: fptr(0), H5Rem: fptr(100), H5Reset: now + 5*3600,
			D7Used: fptr(0), D7Rem: fptr(100), D7Reset: now + 7*86400,
			At: now,
		},
	})
	m = next.(model)
	if m.state.Cooldowns["alice@example.com"] != nil {
		t.Fatalf("expected stale cooldown cleared after live probe confirmed 100%% remaining")
	}
	if !strings.Contains(m.View(), "ACTIVE") || strings.Contains(m.View(), "7D FULL") || strings.Contains(m.View(), "COOLING") {
		t.Fatalf("expected view to reflect recovered ACTIVE status, got:\n%s", m.View())
	}
}

func TestDashboardAutoCompactKeybinds(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pool")
	v := vault.New(dir)
	m := newModel(v, "/usr/bin/true")

	if got := vault.DisplayAutoCompact(m.state); got != "90%" {
		t.Fatalf("expected default compact 90%%, got %q", got)
	}
	if !strings.Contains(m.View(), "compact 90%") {
		t.Fatalf("expected View() header to show compact 90%%")
	}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("[")})
	m = next.(model)
	if got := vault.DisplayAutoCompact(m.state); got != "85%" {
		t.Fatalf("expected [ to step down to 85%%, got %q", got)
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("]")})
	m = next.(model)
	if got := vault.DisplayAutoCompact(m.state); got != "90%" {
		t.Fatalf("expected ] to step up to 90%%, got %q", got)
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m = next.(model)
	if got := vault.DisplayAutoCompact(m.state); got != "off" {
		t.Fatalf("expected a to toggle off from 90%%, got %q", got)
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m = next.(model)
	if got := vault.DisplayAutoCompact(m.state); got != "90%" {
		t.Fatalf("expected a to restore 90%% from off, got %q", got)
	}
}

func TestDashboardDeleteWithConfirm(t *testing.T) {
	tmp := t.TempDir()
	v := vault.New(filepath.Join(tmp, "pool"))
	for _, em := range []string{"alice@example.com", "bob@example.com"} {
		tok := filepath.Join(tmp, em+".tok")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token":          map[string]any{"access_token": "a", "refresh_token": "r", "expiry": "2030-01-01T00:00:00Z"},
		})
		_ = os.WriteFile(tok, raw, 0o600)
		if _, err := v.ImportTokenFile(tok); err != nil {
			t.Fatalf("import %s failed: %v", em, err)
		}
	}

	m := newModel(v, "/usr/bin/true")
	// Press d -> prompt confirmation, do NOT delete yet
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	m = next.(model)
	if m.confirmDel != "alice@example.com" || len(m.order) != 2 {
		t.Fatalf("expected confirmDel=alice@example.com with 2 accounts remaining, got confirmDel=%q len=%d", m.confirmDel, len(m.order))
	}
	// Press n -> cancels delete
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	m = next.(model)
	if m.confirmDel != "" || len(m.order) != 2 {
		t.Fatalf("expected cancel to preserve accounts, got confirmDel=%q len=%d", m.confirmDel, len(m.order))
	}
	// Press d then y -> deletes alice
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	m = next.(model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	m = next.(model)
	if len(m.order) != 1 || m.order[0] != "bob@example.com" {
		t.Fatalf("expected alice deleted leaving bob, got %v", m.order)
	}
}

func TestSessionPickerBehavior(t *testing.T) {
	now := time.Now()
	list := []sessions.Session{
		{ID: "11111111-0000-4000-8000-000000000001", Title: "Refactor CLI commands", Preview: "Streamline commands", Steps: 18, ModifiedAt: now.Add(-5 * time.Minute), Workspaces: []string{"/work/app"}, Running: true},
		{ID: "22222222-0000-4000-8000-000000000002", Title: "Fix quota parser", Preview: "Dual pool parser", Steps: 9, ModifiedAt: now.Add(-2 * time.Hour), Workspaces: []string{"/work/app"}},
		{ID: "33333333-0000-4000-8000-000000000003", Title: "Other repo notes", Preview: "Docs update", Steps: 4, ModifiedAt: now.Add(-24 * time.Hour), Workspaces: []string{"/work/other"}},
	}

	// Default opens in current directory scope
	m := newSessionModel(list, "/work/app", "/work", "alice@example.com")
	if m.showAll || len(m.filtered) != 2 {
		t.Fatalf("expected 2 CWD sessions initially, got showAll=%v len=%d", m.showAll, len(m.filtered))
	}
	if !strings.Contains(m.View(), "Refactor CLI commands") {
		t.Fatalf("expected View() to render first session")
	}

	// Tab switches to All workspaces
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(sessionModel)
	if !m.showAll || len(m.filtered) != 3 {
		t.Fatalf("expected Tab to show all 3 sessions, got showAll=%v len=%d", m.showAll, len(m.filtered))
	}

	// Typing filters live
	for _, r := range "other" {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(sessionModel)
	}
	if len(m.filtered) != 1 || m.filtered[0].ID != list[2].ID {
		t.Fatalf("expected live search 'other' to match 1 session, got %v", m.filtered)
	}

	// Esc clears query without quitting
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(sessionModel)
	if cmd != nil || m.query != "" || len(m.filtered) != 3 {
		t.Fatalf("expected first Esc to clear search only, got query=%q len=%d cmd=%v", m.query, len(m.filtered), cmd)
	}

	// Down + Ctrl+N selects second session with UseNextAccount=true
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = next.(sessionModel)
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
	m = next.(sessionModel)
	if cmd == nil || !m.result.Selected || !m.result.UseNextAccount || m.result.ConversationID != list[1].ID {
		t.Fatalf("expected Ctrl+N to pick second session on next account, got %+v", m.result)
	}

	// If CWD has zero sessions, auto-fallback to All workspaces view
	m2 := newSessionModel(list, "/work/empty", "/work", "alice@example.com")
	if !m2.showAll || len(m2.filtered) != 3 {
		t.Fatalf("expected auto-fallback to showAll when CWD has no sessions, got showAll=%v len=%d", m2.showAll, len(m2.filtered))
	}

	// Ctrl+F toggles FTS5 full-text mode cleanly
	next, _ = m2.Update(tea.KeyMsg{Type: tea.KeyCtrlF})
	m2 = next.(sessionModel)
	if !m2.ftsMode || !strings.Contains(m2.View(), "FTS5") {
		t.Fatalf("expected Ctrl+F to toggle FTS5 mode, got ftsMode=%v", m2.ftsMode)
	}
}

func TestDashboardTabSessionsMonitor(t *testing.T) {
	i18n.SetPref("zh")
	t.Cleanup(func() { i18n.SetPref("auto") })
	tmp := t.TempDir()
	emptyHome := filepath.Join(tmp, "empty-home")
	t.Setenv("HOME", emptyHome)
	t.Setenv("USERPROFILE", emptyHome)
	v := vault.New(filepath.Join(tmp, "pool"))
	m := newModel(v, "/usr/bin/true")
	now := time.Now()
	m.openCount = 2
	m.liveMeta = map[string]vault.LiveSession{
		"aaaa1111-0000-4000-8000-000000000001": {PID: 1234, ConvID: "aaaa1111-0000-4000-8000-000000000001", Email: "alice@example.com", TTY: "pts/4"},
	}
	m.sessionsList = []sessions.Session{
		{ID: "aaaa1111-0000-4000-8000-000000000001", Title: "后台构建任务", Preview: "build", Steps: 150, Turns: 18, Compacts: 3, ContextTokens: 612000, Model: "gemini-4-neon-xhigh", Subagents: 2, ModifiedAt: now.Add(-1 * time.Minute), Workspaces: []string{"/work/app"}, Running: true, Open: true},
		{ID: "bbbb2222-0000-4000-8000-000000000002", Title: "代码审查", Preview: "review", Steps: 5, Turns: 2, Compacts: 0, ContextTokens: 18500, Model: "claude-opus-4-6", ModifiedAt: now.Add(-20 * time.Minute), Workspaces: []string{"/work/app"}, Running: false, Open: true},
	}

	// Switch to Live Sessions tab via Tab (manually set tab so reloadSessions on empty HOME doesn't clear synthetic data)
	m.tab = tabSessions
	view := m.View()
	for _, want := range []string{"后台构建任务", "运行", "alice", "pts/4", "CMP", "CTX", "3次", "612K", "18轮对话", "gemini-4-neon-xhigh", "2个子代理"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected live sessions view to contain %q, got:\n%s", want, view)
		}
	}

	// Down + Ctrl+N resumes second session on next account
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = next.(model)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
	m = next.(model)
	if cmd == nil || m.result.Action != ActionResume || !m.result.UseNextAccount || m.result.ConversationID != "bbbb2222-0000-4000-8000-000000000002" {
		t.Fatalf("expected ActionResume with UseNextAccount=true, got %+v", m.result)
	}
}

func TestDashboardUsageTabAndLanguageKey(t *testing.T) {
	t.Setenv("AGY_PRO_LANG", "")
	i18n.SetPref("en")
	t.Cleanup(func() { i18n.SetPref("auto") })

	tmp := t.TempDir()
	emptyHome := filepath.Join(tmp, "empty-home")
	t.Setenv("HOME", emptyHome)
	t.Setenv("USERPROFILE", emptyHome)
	v := vault.New(filepath.Join(tmp, "pool"))
	m := newModel(v, "/usr/bin/true")

	// Direct jump to tab 3 (Usage)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
	m = next.(model)
	if m.tab != tabUsage || !m.usageLoading || cmd == nil {
		t.Fatalf("expected key 3 to open tabUsage and trigger async scan, got tab=%d loading=%v cmd=%v", m.tab, m.usageLoading, cmd)
	}

	// Simulate scan completion in English
	rep := usage.Report{
		Range:       usage.RangeToday,
		ActiveConvs: 2,
		Total:       usage.BucketStats{Calls: 12, Input: 50000, CacheRead: 950000, Output: 12000, Thinking: 4000},
		ByModel: []usage.ModelRow{
			{Model: "gemini-4-neon", Stats: usage.BucketStats{Calls: 12, Input: 50000, CacheRead: 950000, Output: 12000, Thinking: 4000}},
		},
		BySession: []usage.SessionRow{
			{ConvID: "cccc3333-0000-4000-8000-000000000003", Title: "Token Usage Test", Stats: usage.BucketStats{Calls: 12, Input: 50000, CacheRead: 950000, Output: 12000}},
		},
		ElapsedMs: 18,
	}
	next, _ = m.Update(usageLoadedMsg{rep: rep, autoTried: true})
	m = next.(model)
	viewEN := m.View()
	for _, want := range []string{"Usage", "1.01M", "95.0%", "gemini-4-neon", "Token Usage Test"} {
		if !strings.Contains(viewEN, want) {
			t.Fatalf("expected EN Usage tab view to contain %q, got:\n%s", want, viewEN)
		}
	}

	// Press 'g' to toggle language live in TUI (auto -> en -> zh)
	_ = v.UpdateState(func(s *vault.State) { s.Language = "en" })
	m.reload()
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("g")})
	m = next.(model)
	if i18n.Lang() != "zh" || !strings.Contains(m.View(), "用量统计") {
		t.Fatalf("expected g to switch TUI live from en -> zh, got lang=%q view:\n%s", i18n.Lang(), m.View())
	}

	// Press 'r' in Usage tab -> manual rescan completes and replaces scanning toast (never stuck)
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = next.(model)
	if !m.usageLoading || cmd == nil || !strings.Contains(m.toast, "正在重新统计") {
		t.Fatalf("expected r to start rescan toast, got loading=%v toast=%q", m.usageLoading, m.toast)
	}
	next, _ = m.Update(usageLoadedMsg{rep: rep, autoTried: true, manual: true})
	m = next.(model)
	if m.usageLoading || !strings.Contains(m.toast, "✓ 已重新统计") {
		t.Fatalf("expected manual usageLoadedMsg to clear loading and update toast, got loading=%v toast=%q", m.usageLoading, m.toast)
	}

	// Verify >6 models rolls up tail into "其他 (+2)" and renders TOTAL column
	repMany := rep
	repMany.ByModel = []usage.ModelRow{
		{Model: "m1", Stats: usage.BucketStats{Calls: 10, Input: 1000, CacheRead: 9000, Output: 500}},
		{Model: "m2", Stats: usage.BucketStats{Calls: 8, Input: 800, CacheRead: 7200, Output: 400}},
		{Model: "m3", Stats: usage.BucketStats{Calls: 6, Input: 600, CacheRead: 5400, Output: 300}},
		{Model: "m4", Stats: usage.BucketStats{Calls: 4, Input: 400, CacheRead: 3600, Output: 200}},
		{Model: "m5", Stats: usage.BucketStats{Calls: 2, Input: 200, CacheRead: 1800, Output: 100}},
		{Model: "m6", Stats: usage.BucketStats{Calls: 1, Input: 100, CacheRead: 900, Output: 50}},
		{Model: "m7", Stats: usage.BucketStats{Calls: 1, Input: 100, CacheRead: 900, Output: 50}},
	}
	next, _ = m.Update(usageLoadedMsg{rep: repMany, autoTried: true})
	m = next.(model)
	viewMany := m.View()
	if !strings.Contains(viewMany, "TOTAL") || !strings.Contains(viewMany, "其他 (+2)") {
		t.Fatalf("expected TOTAL column and '其他 (+2)' rollup row, got:\n%s", viewMany)
	}

	// Enter resumes top-burning session
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if cmd == nil || m.result.Action != ActionResume || m.result.ConversationID != "cccc3333-0000-4000-8000-000000000003" {
		t.Fatalf("expected Enter in Usage tab to resume top session, got %+v", m.result)
	}
}

func TestDashboardPrivacyMaskAndPoolPagination(t *testing.T) {
	t.Setenv("AGY_PRO_MASK", "")
	t.Setenv("AGY_PRO_LANG", "en")
	i18n.SetPref("en")
	t.Cleanup(func() { i18n.SetPref("auto") })

	tmp := t.TempDir()
	emptyHome := filepath.Join(tmp, "empty-home")
	t.Setenv("HOME", emptyHome)
	t.Setenv("USERPROFILE", emptyHome)
	v := vault.New(filepath.Join(tmp, "pool"))

	for i := 1; i <= 12; i++ {
		em := fmt.Sprintf("member%02d@gmail.com", i)
		tok := filepath.Join(tmp, em+".tok")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token":          map[string]any{"access_token": "a", "refresh_token": "r", "expiry": "2030-01-01T00:00:00Z"},
		})
		_ = os.WriteFile(tok, raw, 0o600)
		if _, err := v.ImportTokenFile(tok); err != nil {
			t.Fatalf("import %s failed: %v", em, err)
		}
	}

	m := newModel(v, "/usr/bin/true")
	// Resize to compact 20-row terminal -> poolPageRows() = 6 -> 12 accounts paginate cleanly
	next, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
	m = next.(model)
	v1 := m.View()
	if !strings.Contains(v1, "1-6/12") || !strings.Contains(v1, "member01@gmail.com") || strings.Contains(v1, "member12@gmail.com") {
		t.Fatalf("expected paginated 1-6/12 pool slice, got:\n%s", v1)
	}

	// Scroll down 8 times -> poolOffset advances to show member09
	for i := 0; i < 8; i++ {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = next.(model)
	}
	v2 := m.View()
	if m.poolOffset == 0 || !strings.Contains(v2, "member09@gmail.com") {
		t.Fatalf("expected poolOffset > 0 showing member09, offset=%d view:\n%s", m.poolOffset, v2)
	}

	// Press 'm' -> privacy mask hides all emails cleanly
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")})
	m = next.(model)
	vMasked := m.View()
	if !m.maskEmails || strings.Contains(vMasked, "member09@gmail.com") || !strings.Contains(vMasked, "me***@gmail.com") {
		t.Fatalf("expected masked emails after pressing m, got:\n%s", vMasked)
	}

	// Press 'm' again -> restores full email visibility
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")})
	m = next.(model)
	if m.maskEmails || !strings.Contains(m.View(), "member09@gmail.com") {
		t.Fatalf("expected unmasked emails after second m press")
	}
}

func TestHistoryPickerBehavior(t *testing.T) {
	now := time.Now()
	entries := []sessions.PromptEntry{
		{Text: "implement seamless failover proxy", Timestamp: now.Add(-2 * time.Minute), Workspace: "/work/agy-pro", ConversationID: "11111111-0000-4000-8000-000000000001", Kind: "prompt"},
		{Text: "/compact", Timestamp: now.Add(-5 * time.Minute), Workspace: "/work/agy-pro", ConversationID: "11111111-0000-4000-8000-000000000001", Kind: "slash_command"},
		{Text: "audit windows cert store", Timestamp: now.Add(-1 * time.Hour), Workspace: "/work/other", ConversationID: "22222222-0000-4000-8000-000000000002", Kind: "prompt"},
	}

	m := newHistoryModel(entries, "/work/agy-pro", "/work", "")
	// Default hides slash commands -> 2 prompts visible
	if len(m.filtered) != 2 || !strings.Contains(m.View(), "seamless failover") {
		t.Fatalf("expected 2 non-slash entries initially, got %d", len(m.filtered))
	}
	// Ctrl+S reveals slash commands -> 3 entries visible
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	m = next.(historyModel)
	if len(m.filtered) != 3 {
		t.Fatalf("expected 3 entries after Ctrl+S, got %d", len(m.filtered))
	}
	// Tab switches to CWD (/work/agy-pro) -> 2 entries
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(historyModel)
	if m.showAll || len(m.filtered) != 2 {
		t.Fatalf("expected 2 CWD entries after Tab, got showAll=%v len=%d", m.showAll, len(m.filtered))
	}
	// Ctrl+R picks resume on first entry
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	m = next.(historyModel)
	if cmd == nil || m.result.Action != HistoryPickResume || m.result.Entry.ConversationID != entries[0].ConversationID {
		t.Fatalf("expected Ctrl+R resume result, got %+v", m.result)
	}
}

func TestDashboardColabTabAndBurnAlert(t *testing.T) {
	t.Setenv("AGY_PRO_LANG", "")
	i18n.SetPref("en")
	t.Cleanup(func() { i18n.SetPref("auto") })

	tmp := t.TempDir()
	v := vault.New(filepath.Join(tmp, "pool"))
	for _, em := range []string{"pro@gmail.com", "free@gmail.com"} {
		tok := filepath.Join(tmp, em+".tok")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token":          map[string]any{"access_token": "a", "refresh_token": "r", "expiry": "2030-01-01T00:00:00Z"},
		})
		_ = os.WriteFile(tok, raw, 0o600)
		if _, err := v.ImportTokenFile(tok); err != nil {
			t.Fatalf("import %s failed: %v", em, err)
		}
	}

	m := newModel(v, "/usr/bin/true")
	// Press '4' -> switches to tabColab and triggers async probe
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("4")})
	m = next.(model)
	if m.tab != tabColab || !m.colabLoading || cmd == nil {
		t.Fatalf("expected key 4 to open tabColab, got tab=%d loading=%v cmd=%v", m.tab, m.colabLoading, cmd)
	}

	// Simulate live Colab probe showing an active A100 burning 5.30 CU/h
	next, _ = m.Update(colabLoadedMsg{
		statuses: map[string]*colab.AccountStatus{
			"pro@gmail.com": {
				Email: "pro@gmail.com",
				CCU: &colab.CCUInfo{
					CurrentBalance:        24.03,
					ConsumptionRateHourly: 5.30,
					AssignmentsCount:      1,
					EligibleGPUs:          []string{"G4", "A100", "L4", "T4"},
				},
				Assignments: []colab.Assignment{
					{Accelerator: "A100", Endpoint: "m-s-a100test", Variant: 1, MachineShape: colab.ShapeStandard},
				},
			},
			"free@gmail.com": {
				Email: "free@gmail.com",
				CCU:   &colab.CCUInfo{CurrentBalance: 0, EligibleGPUs: []string{"T4"}},
			},
		},
	})
	m = next.(model)
	view := m.View()
	for _, want := range []string{"Colab ●1", "24.03", "5.30", "G4,A100,L4,T4", "m-s-a100test"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected Colab tab view to contain %q, got:\n%s", want, view)
		}
	}

	// Press 'x' -> prompts [y/N] confirmation; Enter must cancel (not confirm!)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m = next.(model)
	if m.confirmStopColab != "pro@gmail.com" {
		t.Fatalf("expected confirmStopColab=pro@gmail.com, got %q", m.confirmStopColab)
	}
	next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	if m.confirmStopColab != "" || cmd != nil || m.colabLoading {
		t.Fatalf("expected Enter on [y/N] prompt to cancel cleanly, got confirm=%q loading=%v", m.confirmStopColab, m.colabLoading)
	}

	// Shrinking m.order while colabCursor points to tail must clamp safely without panicking
	m.colabCursor = 5
	m.reload()
	_ = m.View()
	if m.colabCursor != len(m.order)-1 {
		t.Fatalf("expected colabCursor clamped to %d, got %d", len(m.order)-1, m.colabCursor)
	}

	// Press 'm' -> masks emails in Colab tab too
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")})
	m = next.(model)
	if strings.Contains(m.View(), "pro@gmail.com") || !strings.Contains(m.View(), "pr***@gmail.com") {
		t.Fatalf("expected masked email in Colab tab view, got:\n%s", m.View())
	}
}

func TestDashboardDualPoolVisualizationAndStrategyToggle(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	v := vault.New(filepath.Join(tmp, "pool"))
	for _, em := range []string{"alice@gmail.com", "bob@gmail.com"} {
		tok := filepath.Join(tmp, em+".tok")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token":          map[string]any{"access_token": "tok-" + em, "refresh_token": "ref-" + em, "expiry": "2030-01-01T00:00:00Z"},
		})
		_ = os.WriteFile(tok, raw, 0o600)
		_, _ = v.ImportTokenFile(tok)
	}
	f := func(x float64) *float64 { return &x }
	now := float64(time.Now().Unix())
	_ = v.UpdateState(func(s *vault.State) {
		s.Active = "alice@gmail.com"
		s.Quotas["alice@gmail.com"] = &vault.Quota{H5Used: f(10), H5Rem: f(90), D7Used: f(20), D7Rem: f(80), C5Used: f(30), C5Rem: f(70), C7Used: f(40), C7Rem: f(60), At: now}
		s.Quotas["bob@gmail.com"] = &vault.Quota{H5Used: f(0), H5Rem: f(100), D7Used: f(0), D7Rem: f(100), C5Used: f(0), C5Rem: f(100), C7Used: f(0), C7Rem: f(100), At: now}
		s.PoolCooldowns["alice@gmail.com"] = map[string]*vault.Cooldown{
			"claude": {Until: now + 600, Reason: "claude 429", At: now, Pool: "claude"},
		}
	})

	m := newModel(v, "/usr/bin/true")
	m.width = 110
	view := m.View()
	if !strings.Contains(view, "G 2/2") || !strings.Contains(view, "C 1/2") || !strings.Contains(view, "C❄") {
		t.Fatalf("expected dual-pool ready counts and Claude pool cooldown indicator, got:\n%s", view)
	}

	// Press 'b' to toggle drain -> balanced live
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("b")})
	m = next.(model)
	if vault.EffectiveStrategy(v.LoadState()) != vault.StrategyBalanced || !strings.Contains(m.View(), "balanced") {
		t.Fatalf("expected 'b' to switch strategy to balanced, got state=%q view:\n%s", v.LoadState().Strategy, m.View())
	}
}

func TestDashboardWebAITab(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	v := vault.New(filepath.Join(tmp, "pool"))
	ws := webagent.NewStore(v.StateDir)
	_ = ws.RecordQuota(&webagent.WebQuota{
		Account:     "pro@example.com",
		Plan:        "Google AI Pro",
		H5Rem:       fptr(86),
		H5Used:      fptr(14),
		H5ResetText: "in 2h 10m",
		D7Rem:       fptr(72),
		D7Used:      fptr(28),
		At:          float64(time.Now().Unix()),
	})
	_ = ws.UpsertTask(&webagent.DelegateTask{
		ID:        "web-demo1234",
		Mode:      "bridge",
		Model:     "pro",
		Prompt:    "Audit gateway handlers",
		Status:    webagent.TaskCompleted,
		ToolCalls: 3,
	})

	m := newModel(v, "/usr/bin/true")
	m.width = 104
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("5")})
	m = next.(model)
	if m.tab != tabWeb {
		t.Fatalf("expected tabWeb=%d, got %d", tabWeb, m.tab)
	}
	view := m.View()
	if !strings.Contains(view, "Pro") || !strings.Contains(view, "pro@example.com") || !strings.Contains(view, "web-demo1234") {
		t.Fatalf("expected Web AI tab to render multi-account pool and delegated task, got:\n%s", view)
	}
}
