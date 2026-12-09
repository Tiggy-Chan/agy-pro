package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func TestAccountPickerPreselectsRecommendedAndAllowsPickingLowAccount(t *testing.T) {
	tmp := t.TempDir()
	v := vault.New(filepath.Join(tmp, "pool"))
	for _, em := range []string{"active@example.com", "low4@example.com", "low1@example.com", "ready@example.com"} {
		tok := filepath.Join(tmp, em+".tok")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token":          map[string]any{"access_token": "a-" + em, "refresh_token": "r-" + em, "expiry": "2030-01-01T00:00:00Z"},
		})
		_ = os.WriteFile(tok, raw, 0o600)
		if _, err := v.ImportTokenFile(tok); err != nil {
			t.Fatalf("import %s: %v", em, err)
		}
	}

	now := float64(time.Now().Unix())
	f := func(x float64) *float64 { return &x }
	_ = v.UpdateState(func(s *vault.State) {
		s.Active = "active@example.com"
		s.ReservePct = 2
		s.ReserveConfigured = true
		s.Quotas["active@example.com"] = &vault.Quota{H5Used: f(0), H5Rem: f(100), D7Used: f(99), D7Rem: f(1), At: now}
		s.Quotas["low4@example.com"] = &vault.Quota{H5Used: f(0), H5Rem: f(100), D7Used: f(96), D7Rem: f(4), At: now}
		s.Quotas["low1@example.com"] = &vault.Quota{H5Used: f(0), H5Rem: f(100), D7Used: f(99), D7Rem: f(1), At: now}
		s.Quotas["ready@example.com"] = &vault.Quota{H5Used: f(10), H5Rem: f(90), D7Used: f(10), D7Rem: f(90), At: now}
	})

	// Under reserve=2%, low4 (4% rem) is strictly > 2%, so recommended next is low4@example.com
	m := newAccountPickerModel(v, "/usr/bin/true", 2, true)
	if m.recommended != "low4@example.com" {
		t.Fatalf("expected recommended low4@example.com under reserve=2%%, got %q", m.recommended)
	}
	if m.order[m.cursor] != "low4@example.com" {
		t.Fatalf("expected initial cursor on recommended low4@example.com, got %q", m.order[m.cursor])
	}

	// Move down to low1@example.com (1% remaining <= 2% reserve) and press Enter -> must allow selecting it!
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = next.(accountPickerModel)
	if m.order[m.cursor] != "low1@example.com" {
		t.Fatalf("expected cursor on low1@example.com, got %q", m.order[m.cursor])
	}
	view := m.View()
	if !strings.Contains(view, "low1@example.com") || !strings.Contains(view, "reserve 2%") {
		t.Fatalf("unexpected account picker view:\n%s", view)
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(accountPickerModel)
	if !m.result.Selected || m.result.Email != "low1@example.com" {
		t.Fatalf("expected Selected low1@example.com, got %+v", m.result)
	}

	// Esc cancels cleanly
	m2 := newAccountPickerModel(v, "/usr/bin/true", 2, false)
	next2, _ := m2.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m2 = next2.(accountPickerModel)
	if m2.result.Selected {
		t.Fatalf("expected Esc to cancel selection")
	}
}
