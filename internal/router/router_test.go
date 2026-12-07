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
