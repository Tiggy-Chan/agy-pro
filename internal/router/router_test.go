package router

import (
	"testing"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func f(v float64) *float64 { return &v }

func TestClassifyModelPool(t *testing.T) {
	cases := map[string]Pool{
		"gemini-4-neon-xhigh":               PoolGemini,
		"models/gemini-2.5-pro":             PoolGemini,
		"claude-sonnet-4-6":                 PoolClaude,
		"publishers/anthropic/models/claude": PoolClaude,
		"gpt-5-codex":                       PoolClaude,
		"o3-mini":                           PoolClaude,
		"":                                  PoolAny,
		"unknown-model":                     PoolAny,
	}
	for m, want := range cases {
		if got := ClassifyModelPool(m); got != want {
			t.Errorf("ClassifyModelPool(%q) = %q, want %q", m, got, want)
		}
	}
}

func TestPoolCooldownAndBucketRoutingIsolation(t *testing.T) {
	now := 1000.0
	order := []string{"alice@gmail.com", "bob@gmail.com"}
	st := &vault.State{
		Active:        "alice@gmail.com",
		Order:         order,
		Cooldowns:     map[string]*vault.Cooldown{},
		PoolCooldowns: map[string]map[string]*vault.Cooldown{},
		Quotas:        map[string]*vault.Quota{},
	}
	quotas := map[string]*vault.Quota{
		"alice@gmail.com": {H5Rem: f(100), D7Rem: f(100), C5Rem: f(0), C7Rem: f(0)},
		"bob@gmail.com":   {H5Rem: f(0), D7Rem: f(0), C5Rem: f(80), C7Rem: f(90)},
	}

	// Claude request from alice MUST proactively route to bob (since alice has 0% Claude)
	gotClaude, reason := PickForPool(order, "alice@gmail.com", PoolClaude, st, quotas, false, 10, now)
	if gotClaude != "bob@gmail.com" {
		t.Fatalf("expected Claude to route to bob, got %q (%s)", gotClaude, reason)
	}
	// Gemini request stays on alice (100% Gemini!)
	gotGemini, reason := PickForPool(order, "alice@gmail.com", PoolGemini, st, quotas, false, 10, now)
	if gotGemini != "alice@gmail.com" {
		t.Fatalf("expected Gemini to stay on alice, got %q (%s)", gotGemini, reason)
	}

	// Pool-scoped cooldown on alice's Claude must NOT block alice's Gemini!
	quotas["alice@gmail.com"].C5Rem = f(50)
	quotas["alice@gmail.com"].C7Rem = f(50)
	MarkPoolCooldown(st, "alice@gmail.com", PoolClaude, 1800, "claude 429", now)
	if ok, _ := AccountAvailabilityForPool("alice@gmail.com", PoolClaude, st, quotas, now); ok {
		t.Fatalf("expected alice Claude blocked by pool cooldown")
	}
	if ok, _ := AccountAvailabilityForPool("alice@gmail.com", PoolGemini, st, quotas, now); !ok {
		t.Fatalf("expected alice Gemini unaffected by Claude pool cooldown")
	}

	// Live quota reconciliation clears claude pool cooldown when C5/C7 > 0.5
	if !ReconcileCooldownWithQuota(st, "alice@gmail.com", quotas["alice@gmail.com"]) {
		t.Fatalf("expected ReconcileCooldownWithQuota to clear claude pool cooldown")
	}
	if ok, _ := AccountAvailabilityForPool("alice@gmail.com", PoolClaude, st, quotas, now); !ok {
		t.Fatalf("expected alice Claude available after reconciliation")
	}
}

func TestBalancedStrategyAndDualPoolSummary(t *testing.T) {
	now := 2000.0
	order := []string{"alice@gmail.com", "bob@gmail.com", "carol@gmail.com"}
	st := &vault.State{
		Active:        "alice@gmail.com",
		Order:         order,
		Strategy:      vault.StrategyBalanced,
		Cooldowns:     map[string]*vault.Cooldown{},
		PoolCooldowns: map[string]map[string]*vault.Cooldown{},
		Quotas:        map[string]*vault.Quota{},
	}
	quotas := map[string]*vault.Quota{
		"alice@gmail.com": {H5Rem: f(40), D7Rem: f(50), C5Rem: f(90), C7Rem: f(90)},
		"bob@gmail.com":   {H5Rem: f(95), D7Rem: f(90), C5Rem: f(30), C7Rem: f(30)},
		"carol@gmail.com": {H5Rem: f(70), D7Rem: f(80), C5Rem: f(100), C7Rem: f(100)},
	}

	// Balanced picks bob (90% minRem) over alice (40%) and carol (70%) for Gemini
	got, reason := Pick(order, st, quotas, false, 10, now)
	if got != "bob@gmail.com" || reason != "balanced-picked" {
		t.Fatalf("expected balanced Pick -> bob, got %q (%s)", got, reason)
	}

	// Balanced PickForPool for Claude picks carol (100% Claude) over alice (90%) and bob (30%)
	gotC, _ := PickForPool(order, "bob@gmail.com", PoolClaude, st, quotas, false, 10, now)
	if gotC != "carol@gmail.com" {
		t.Fatalf("expected balanced PickForPool(claude) -> carol, got %q", gotC)
	}

	// NextStandby under balanced picks highest remaining non-active (carol=70% > alice=40%)
	if sb := NextStandby(order, "bob@gmail.com", st, quotas, now); sb != "carol@gmail.com" {
		t.Fatalf("expected balanced NextStandby -> carol, got %q", sb)
	}

	// Anti-thrash: if bob (90%) and carol (90.5%) are within 1% and bob is current, stay on bob
	quotas["carol@gmail.com"].H5Rem = f(90.5)
	quotas["carol@gmail.com"].D7Rem = f(90.5)
	gotStay, reasonStay := Pick(order, st, quotas, false, 10, now)
	if gotStay != "bob@gmail.com" || reasonStay != "balanced-current" {
		t.Fatalf("expected anti-thrash keep bob, got %q (%s)", gotStay, reasonStay)
	}

	// SummarizeDualPool accurately tracks pool-specific cooldowns & totals
	MarkPoolCooldown(st, "alice@gmail.com", PoolClaude, 300, "claude 429", now)
	sum := SummarizeDualPool(order, st, quotas, now)
	if sum.GeminiReady != 3 || sum.ClaudeReady != 2 || sum.GeminiCooling != 0 || sum.ClaudeCooling != 1 {
		t.Fatalf("unexpected DualPoolTotals: %+v", sum)
	}
}
