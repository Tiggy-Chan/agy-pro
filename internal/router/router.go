package router

import (
	"strings"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// Pool identifies an independent Antigravity model quota bucket.
type Pool string

const (
	PoolAny    Pool = ""
	PoolGemini Pool = "gemini"
	PoolClaude Pool = "claude"
)

// ClassifyModelPool maps a model identifier from Antigravity requests into its billing bucket.
func ClassifyModelPool(model string) Pool {
	m := strings.ToLower(strings.TrimSpace(model))
	m = strings.TrimPrefix(m, "models/")
	m = strings.TrimPrefix(m, "publishers/anthropic/models/")
	m = strings.TrimPrefix(m, "publishers/google/models/")
	if m == "" {
		return PoolAny
	}
	if strings.Contains(m, "claude") ||
		strings.Contains(m, "anthropic") ||
		strings.Contains(m, "gpt") ||
		strings.Contains(m, "openai") ||
		strings.HasPrefix(m, "o1") ||
		strings.HasPrefix(m, "o3") ||
		strings.HasPrefix(m, "o4") ||
		strings.HasPrefix(m, "3p") {
		return PoolClaude
	}
	if strings.Contains(m, "gemini") {
		return PoolGemini
	}
	return PoolAny
}

func PruneExpiredCooldowns(st *vault.State, now float64) {
	if st == nil {
		return
	}
	for email, cd := range st.Cooldowns {
		if cd == nil || cd.Until <= now {
			delete(st.Cooldowns, email)
		}
	}
	for email, pools := range st.PoolCooldowns {
		for p, cd := range pools {
			if cd == nil || cd.Until <= now {
				delete(pools, p)
			}
		}
		if len(pools) == 0 {
			delete(st.PoolCooldowns, email)
		}
	}
}

// StatusKind returns a stable, language-independent availability code for Gemini (primary): "ok", "cooling", "7d", or "5h".
func StatusKind(email string, st *vault.State, quotas map[string]*vault.Quota, now float64) string {
	return PoolStatusKind(email, PoolGemini, st, quotas, now)
}

// PoolStatusKind returns a stable, language-independent availability code for a specific pool:
// "ok", "cooling", "7d", or "5h".
func PoolStatusKind(email string, pool Pool, st *vault.State, quotas map[string]*vault.Quota, now float64) string {
	effPool := pool
	if effPool == PoolAny {
		effPool = PoolGemini
	}
	if st != nil {
		if cd := st.Cooldowns[email]; cd != nil && cd.Until > now {
			return "cooling"
		}
		if st.PoolCooldowns != nil {
			if cd := st.PoolCooldowns[email][string(effPool)]; cd != nil && cd.Until > now {
				return "cooling"
			}
		}
	}
	if q := quotas[email]; q != nil {
		if effPool == PoolClaude {
			if q.C7Rem != nil && *q.C7Rem <= 0.5 {
				return "7d"
			}
			if q.C5Rem != nil && *q.C5Rem <= 0.5 {
				return "5h"
			}
			return "ok"
		}
		if q.D7Rem != nil && *q.D7Rem <= 0.5 {
			return "7d"
		}
		if q.H5Rem != nil && *q.H5Rem <= 0.5 {
			return "5h"
		}
	}
	return "ok"
}

// PoolCooldownRemaining returns the longest active cooldown duration (seconds) and reason
// affecting email for the specified pool (considering both global and pool-scoped cooldowns).
func PoolCooldownRemaining(email string, pool Pool, st *vault.State, now float64) (float64, string) {
	if st == nil {
		return 0, ""
	}
	effPool := pool
	if effPool == PoolAny {
		effPool = PoolGemini
	}
	var maxRem float64
	var reason string
	if cd := st.Cooldowns[email]; cd != nil && cd.Until > now {
		maxRem = cd.Until - now
		reason = cd.Reason
	}
	if st.PoolCooldowns != nil {
		if cd := st.PoolCooldowns[email][string(effPool)]; cd != nil && cd.Until > now {
			if rem := cd.Until - now; rem > maxRem {
				maxRem = rem
				reason = cd.Reason
			}
		}
	}
	return maxRem, reason
}

// RemainingForPool extracts the bottleneck remaining percentage (min of 5h and 7d), 7d remaining,
// 5h remaining, and whether at least one bucket value is known for the given pool.
// Unknown quotas return (100, 100, 100, false) so newly added unprobed accounts are not starved.
func RemainingForPool(q *vault.Quota, pool Pool) (minRem, d7Rem, h5Rem float64, known bool) {
	if q == nil {
		return 100, 100, 100, false
	}
	var p5, p7 *float64
	if pool == PoolClaude {
		p5, p7 = q.C5Rem, q.C7Rem
	} else {
		p5, p7 = q.H5Rem, q.D7Rem
	}
	switch {
	case p5 != nil && p7 != nil:
		m := *p5
		if *p7 < m {
			m = *p7
		}
		return m, *p7, *p5, true
	case p7 != nil:
		return *p7, *p7, *p7, true
	case p5 != nil:
		return *p5, *p5, *p5, true
	default:
		return 100, 100, 100, false
	}
}

// DualPoolTotals aggregates ready counts, cooling counts, and summed remaining capacity across
// both Gemini and Claude/GPT quota buckets for status dashboards and MCP apps.
type DualPoolTotals struct {
	TotalAccounts int     `json:"total_accounts"`
	GeminiReady   int     `json:"gemini_ready"`
	ClaudeReady   int     `json:"claude_ready"`
	GeminiCooling int     `json:"gemini_cooling"`
	ClaudeCooling int     `json:"claude_cooling"`
	Gemini5hSum   float64 `json:"gemini_5h_sum"`
	Gemini7dSum   float64 `json:"gemini_7d_sum"`
	GeminiKnown   int     `json:"gemini_known"`
	Claude5hSum   float64 `json:"claude_5h_sum"`
	Claude7dSum   float64 `json:"claude_7d_sum"`
	ClaudeKnown   int     `json:"claude_known"`
}

// SummarizeDualPool computes combined Gemini & Claude/GPT pool availability and aggregate capacity.
func SummarizeDualPool(order []string, st *vault.State, quotas map[string]*vault.Quota, now float64) DualPoolTotals {
	tot := DualPoolTotals{TotalAccounts: len(order)}
	for _, e := range order {
		gOK, _ := AccountAvailabilityForPool(e, PoolGemini, st, quotas, now)
		cOK, _ := AccountAvailabilityForPool(e, PoolClaude, st, quotas, now)
		if gOK {
			tot.GeminiReady++
		}
		if cOK {
			tot.ClaudeReady++
		}
		if rem, _ := PoolCooldownRemaining(e, PoolGemini, st, now); rem > 0 {
			tot.GeminiCooling++
		}
		if rem, _ := PoolCooldownRemaining(e, PoolClaude, st, now); rem > 0 {
			tot.ClaudeCooling++
		}
		if q := quotas[e]; q != nil {
			if q.H5Rem != nil || q.D7Rem != nil {
				tot.GeminiKnown++
				if q.H5Rem != nil {
					tot.Gemini5hSum += *q.H5Rem
				}
				if q.D7Rem != nil {
					tot.Gemini7dSum += *q.D7Rem
				}
			}
			if q.C5Rem != nil || q.C7Rem != nil {
				tot.ClaudeKnown++
				if q.C5Rem != nil {
					tot.Claude5hSum += *q.C5Rem
				}
				if q.C7Rem != nil {
					tot.Claude7dSum += *q.C7Rem
				}
			}
		}
	}
	return tot
}

func AccountAvailability(email string, st *vault.State, quotas map[string]*vault.Quota, now float64) (bool, string) {
	return AccountAvailabilityForPool(email, PoolGemini, st, quotas, now)
}

// AccountAvailabilityForPool checks whether email has usable quota and no active cooldown
// for the specific model bucket (PoolClaude checks 3p C5/C7 + claude cooldown; PoolGemini/PoolAny
// checks Gemini H5/D7 + gemini cooldown). Global cooldowns block all pools.
func AccountAvailabilityForPool(email string, pool Pool, st *vault.State, quotas map[string]*vault.Quota, now float64) (bool, string) {
	effPool := pool
	if effPool == PoolAny {
		effPool = PoolGemini
	}
	if st != nil {
		if cd := st.Cooldowns[email]; cd != nil && cd.Until > now {
			return false, i18n.T("router.cooling", vault.FmtDuration(cd.Until-now))
		}
		if st.PoolCooldowns != nil {
			if cd := st.PoolCooldowns[email][string(effPool)]; cd != nil && cd.Until > now {
				return false, i18n.T("router.cooling", vault.FmtDuration(cd.Until-now))
			}
		}
	}
	if q := quotas[email]; q != nil {
		if effPool == PoolClaude {
			if q.C7Rem != nil && *q.C7Rem <= 0.5 {
				return false, i18n.T("router.7d_full", vault.FmtLocalTime(q.C7Reset))
			}
			if q.C5Rem != nil && *q.C5Rem <= 0.5 {
				return false, i18n.T("router.5h_full", vault.FmtLocalTime(q.C5Reset))
			}
			return true, "ok"
		}
		if q.D7Rem != nil && *q.D7Rem <= 0.5 {
			return false, i18n.T("router.7d_full", vault.FmtLocalTime(q.D7Reset))
		}
		if q.H5Rem != nil && *q.H5Rem <= 0.5 {
			return false, i18n.T("router.5h_full", vault.FmtLocalTime(q.H5Reset))
		}
	}
	return true, "ok"
}

// AboveReserve reports whether an account has remaining Gemini 5h & 7d quota strictly above reservePct.
// Unknown (uncached) quotas are optimistically treated as above reserve.
func AboveReserve(q *vault.Quota, reservePct float64) bool {
	return AboveReserveForPool(q, PoolAny, reservePct)
}

// AboveReserveForPool reports whether an account has remaining 5h & 7d quota for pool strictly above reservePct.
func AboveReserveForPool(q *vault.Quota, pool Pool, reservePct float64) bool {
	if reservePct <= 0.5 || q == nil {
		return true
	}
	if pool == PoolClaude {
		if q.C7Rem != nil && *q.C7Rem <= reservePct {
			return false
		}
		if q.C5Rem != nil && *q.C5Rem <= reservePct {
			return false
		}
		return true
	}
	if q.D7Rem != nil && *q.D7Rem <= reservePct {
		return false
	}
	if q.H5Rem != nil && *q.H5Rem <= reservePct {
		return false
	}
	return true
}

const (
	MinCooldownSec = 15
	MaxCooldownSec = 14 * 24 * 3600
)

func clampCooldownSec(seconds int) int {
	if seconds < MinCooldownSec {
		return MinCooldownSec
	}
	if seconds > MaxCooldownSec {
		return MaxCooldownSec
	}
	return seconds
}

func MarkCooldown(st *vault.State, email string, seconds int, reason string, now float64) {
	if st == nil {
		return
	}
	seconds = clampCooldownSec(seconds)
	if st.Cooldowns == nil {
		st.Cooldowns = map[string]*vault.Cooldown{}
	}
	st.Cooldowns[email] = &vault.Cooldown{
		Until:  now + float64(seconds),
		Reason: reason,
		At:     now,
	}
}

// MarkPoolCooldown marks only the exhausted model bucket in cooldown when pool is known
// (e.g. Claude 429 leaves Gemini usable on the same account). Falls back to global cooldown when PoolAny.
func MarkPoolCooldown(st *vault.State, email string, pool Pool, seconds int, reason string, now float64) {
	if st == nil {
		return
	}
	if pool == PoolAny {
		MarkCooldown(st, email, seconds, reason, now)
		return
	}
	seconds = clampCooldownSec(seconds)
	if st.PoolCooldowns == nil {
		st.PoolCooldowns = map[string]map[string]*vault.Cooldown{}
	}
	if st.PoolCooldowns[email] == nil {
		st.PoolCooldowns[email] = map[string]*vault.Cooldown{}
	}
	st.PoolCooldowns[email][string(pool)] = &vault.Cooldown{
		Until:  now + float64(seconds),
		Reason: reason,
		At:     now,
		Pool:   string(pool),
	}
}

// ReconcileCooldownWithQuota clears any stale global or pool-specific cooldown for email when
// an explicit live quota probe confirms that bucket actually has usable quota again.
func ReconcileCooldownWithQuota(st *vault.State, email string, q *vault.Quota) bool {
	return reconcileCooldown(st, email, q, false)
}

// ReconcileCooldownWithPassiveQuota applies a stricter freshness guard for passively sniffed
// retrieveUserQuotaSummary snapshots so a lagging summary never cancels a fresh 429 cooldown.
func ReconcileCooldownWithPassiveQuota(st *vault.State, email string, q *vault.Quota) bool {
	return reconcileCooldown(st, email, q, true)
}

func reconcileCooldown(st *vault.State, email string, q *vault.Quota, passive bool) bool {
	if st == nil || q == nil || q.Error != "" {
		return false
	}
	canClear := func(cd *vault.Cooldown) bool {
		if cd == nil {
			return false
		}
		if !passive {
			return true
		}
		// Never let a passive summary clear a short burst/RPM cooldown (<=5m) or a cooldown newer than q.At-60s.
		if cd.At > 0 && cd.Until-cd.At <= 300 {
			return false
		}
		if q.At <= 0 || cd.At <= 0 {
			return false
		}
		return q.At > cd.At+60
	}
	cleared := false
	geminiOK := (q.H5Rem != nil || q.D7Rem != nil) &&
		(q.D7Rem == nil || *q.D7Rem > 0.5) &&
		(q.H5Rem == nil || *q.H5Rem > 0.5)
	claudeOK := (q.C5Rem != nil || q.C7Rem != nil) &&
		(q.C7Rem == nil || *q.C7Rem > 0.5) &&
		(q.C5Rem == nil || *q.C5Rem > 0.5)

	if st.PoolCooldowns != nil {
		if pm := st.PoolCooldowns[email]; pm != nil {
			if geminiOK && canClear(pm[string(PoolGemini)]) {
				delete(pm, string(PoolGemini))
				cleared = true
			}
			if claudeOK && canClear(pm[string(PoolClaude)]) {
				delete(pm, string(PoolClaude))
				cleared = true
			}
			if len(pm) == 0 {
				delete(st.PoolCooldowns, email)
			}
		}
	}

	if canClear(st.Cooldowns[email]) && geminiOK {
		if (q.C7Rem == nil || *q.C7Rem > 0.5) && (q.C5Rem == nil || *q.C5Rem > 0.5) {
			delete(st.Cooldowns, email)
			cleared = true
		}
	}
	return cleared
}

type balancedCandidate struct {
	email    string
	orderIdx int
	minRem   float64
	d7Rem    float64
	h5Rem    float64
	known    bool
}

func betterBalancedCandidate(a, b balancedCandidate) bool {
	if a.minRem != b.minRem {
		if a.minRem > b.minRem+1e-6 {
			return true
		}
		if b.minRem > a.minRem+1e-6 {
			return false
		}
	}
	if a.known != b.known {
		return a.known
	}
	if a.d7Rem != b.d7Rem {
		if a.d7Rem > b.d7Rem+1e-6 {
			return true
		}
		if b.d7Rem > a.d7Rem+1e-6 {
			return false
		}
	}
	if a.h5Rem != b.h5Rem {
		if a.h5Rem > b.h5Rem+1e-6 {
			return true
		}
		if b.h5Rem > a.h5Rem+1e-6 {
			return false
		}
	}
	return a.orderIdx < b.orderIdx
}

func pickBalancedPoolCandidate(
	order []string,
	currentEmail string,
	pool Pool,
	st *vault.State,
	quotas map[string]*vault.Quota,
	forceNext bool,
	reservePct float64,
	now float64,
) (string, string) {
	var aboveAll, anyAll []balancedCandidate
	var curAbove, curAny *balancedCandidate

	for i, e := range order {
		if ok, _ := AccountAvailabilityForPool(e, pool, st, quotas, now); !ok {
			continue
		}
		minR, d7R, h5R, known := RemainingForPool(quotas[e], pool)
		cand := balancedCandidate{
			email:    e,
			orderIdx: i,
			minRem:   minR,
			d7Rem:    d7R,
			h5Rem:    h5R,
			known:    known,
		}
		if AboveReserveForPool(quotas[e], pool, reservePct) {
			aboveAll = append(aboveAll, cand)
			if e == currentEmail {
				cp := cand
				curAbove = &cp
			}
		}
		anyAll = append(anyAll, cand)
		if e == currentEmail {
			cp := cand
			curAny = &cp
		}
	}

	chooseFrom := func(list []balancedCandidate, cur *balancedCandidate) (string, bool) {
		var best *balancedCandidate
		for i := range list {
			c := list[i]
			if forceNext && c.email == currentEmail {
				continue
			}
			if best == nil || betterBalancedCandidate(c, *best) {
				cp := c
				best = &cp
			}
		}
		if best == nil {
			return "", false
		}
		// Anti-thrash hysteresis when !forceNext: keep currentEmail if it is within 1% of the best.
		if !forceNext && cur != nil && best.email != cur.email {
			if best.minRem <= cur.minRem+1.0 {
				return cur.email, true
			}
		}
		return best.email, true
	}

	if reservePct > 0.5 && len(aboveAll) > 0 {
		if chosen, ok := chooseFrom(aboveAll, curAbove); ok {
			if chosen == currentEmail {
				return chosen, "balanced-current"
			}
			return chosen, "balanced-picked"
		}
	}
	if len(anyAll) > 0 {
		if chosen, ok := chooseFrom(anyAll, curAny); ok {
			if chosen == currentEmail {
				return chosen, "balanced-current"
			}
			return chosen, "balanced-picked"
		}
	}
	if forceNext && curAny != nil {
		return curAny.email, "only-available"
	}
	return "", "pool-exhausted"
}

// PickForPool selects the best account for a specific model bucket starting from currentEmail
// without mutating st.Active (ideal for per-request cross-pool routing in seamless proxy).
// Respects st.Strategy ("drain" by default, or "balanced" for highest-remaining-first).
func PickForPool(
	order []string,
	currentEmail string,
	pool Pool,
	st *vault.State,
	quotas map[string]*vault.Quota,
	forceNext bool,
	reservePct float64,
	now float64,
) (string, string) {
	PruneExpiredCooldowns(st, now)
	if len(order) == 0 {
		return "", "pool-empty"
	}
	if vault.EffectiveStrategy(st) == vault.StrategyBalanced {
		chosen, reason := pickBalancedPoolCandidate(order, currentEmail, pool, st, quotas, forceNext, reservePct, now)
		if reason == "only-available" {
			return chosen, "pool-only"
		}
		return chosen, reason
	}
	idx := -1
	for i, e := range order {
		if e == currentEmail {
			idx = i
			break
		}
	}
	if idx < 0 {
		idx = 0
		currentEmail = order[0]
	}

	if !forceNext {
		if ok, _ := AccountAvailabilityForPool(currentEmail, pool, st, quotas, now); ok {
			if AboveReserveForPool(quotas[currentEmail], pool, reservePct) {
				return currentEmail, "pool-current"
			}
			for step := 1; step < len(order); step++ {
				e := order[(idx+step)%len(order)]
				if ok2, _ := AccountAvailabilityForPool(e, pool, st, quotas, now); ok2 && AboveReserveForPool(quotas[e], pool, reservePct) {
					return e, "pool-reserve-advanced"
				}
			}
			return currentEmail, "pool-current"
		}
	}

	if reservePct > 0.5 {
		for step := 1; step < len(order); step++ {
			e := order[(idx+step)%len(order)]
			if ok, _ := AccountAvailabilityForPool(e, pool, st, quotas, now); ok && AboveReserveForPool(quotas[e], pool, reservePct) {
				return e, "pool-advanced"
			}
		}
	}
	for step := 1; step < len(order); step++ {
		e := order[(idx+step)%len(order)]
		if ok, _ := AccountAvailabilityForPool(e, pool, st, quotas, now); ok {
			return e, "pool-advanced"
		}
	}
	if forceNext {
		if ok, _ := AccountAvailabilityForPool(currentEmail, pool, st, quotas, now); ok {
			return currentEmail, "pool-only"
		}
	}
	return "", "pool-exhausted"
}

// NextStandby returns the next available account after currentEmail according to st.Strategy
// (highest-remaining non-current account under balanced, or cyclic next under drain).
func NextStandby(order []string, currentEmail string, st *vault.State, quotas map[string]*vault.Quota, now float64) string {
	if len(order) < 2 {
		return ""
	}
	if vault.EffectiveStrategy(st) == vault.StrategyBalanced {
		chosen, reason := pickBalancedPoolCandidate(order, currentEmail, PoolGemini, st, quotas, true, 0, now)
		if chosen != "" && chosen != currentEmail && reason != "only-available" {
			return chosen
		}
		return ""
	}
	idx := -1
	for i, e := range order {
		if e == currentEmail {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ""
	}
	for step := 1; step < len(order); step++ {
		e := order[(idx+step)%len(order)]
		if ok, _ := AccountAvailability(e, st, quotas, now); ok {
			return e
		}
	}
	return ""
}

// Pick selects the next account using the user's configured routing strategy (drain or balanced).
func Pick(
	order []string,
	st *vault.State,
	quotas map[string]*vault.Quota,
	forceNext bool,
	reservePct float64,
	now float64,
) (string, string) {
	if vault.EffectiveStrategy(st) == vault.StrategyBalanced {
		return PickBalancedWithReserve(order, st, quotas, forceNext, reservePct, now)
	}
	return PickDrainWithReserve(order, st, quotas, forceNext, reservePct, now)
}

// PickBalancedWithReserve selects the available account with the highest remaining Gemini quota
// (preferring accounts strictly above reservePct first) and updates st.Active / st.Order.
func PickBalancedWithReserve(
	order []string,
	st *vault.State,
	quotas map[string]*vault.Quota,
	forceNext bool,
	reservePct float64,
	now float64,
) (string, string) {
	PruneExpiredCooldowns(st, now)
	if len(order) == 0 {
		return "", i18n.T("router.pool_empty")
	}
	chosen, reason := pickBalancedPoolCandidate(order, st.Active, PoolGemini, st, quotas, forceNext, reservePct, now)
	if chosen != "" {
		st.Active = chosen
		st.Order = append([]string(nil), order...)
		return chosen, reason
	}
	return "", formatExhaustedMessage(order, st, quotas, now)
}

func formatExhaustedMessage(order []string, st *vault.State, quotas map[string]*vault.Quota, now float64) string {
	soonest := 0.0
	for _, e := range order {
		wait := 0.0
		if cd := st.Cooldowns[e]; cd != nil && cd.Until > now && cd.Until > wait {
			wait = cd.Until
		}
		if st.PoolCooldowns != nil {
			if cd := st.PoolCooldowns[e][string(PoolGemini)]; cd != nil && cd.Until > now && cd.Until > wait {
				wait = cd.Until
			}
		}
		if q := quotas[e]; q != nil {
			if q.H5Rem != nil && *q.H5Rem <= 0.5 && q.H5Reset > now && q.H5Reset > wait {
				wait = q.H5Reset
			}
			if q.D7Rem != nil && *q.D7Rem <= 0.5 && q.D7Reset > now && q.D7Reset > wait {
				wait = q.D7Reset
			}
		}
		if wait > 0 && (soonest == 0 || wait < soonest) {
			soonest = wait
		}
	}

	msg := i18n.T("router.all_exhausted", len(order))
	if soonest > now {
		msg += i18n.T("router.soonest", vault.FmtLocalTime(soonest), vault.FmtDuration(soonest-now))
	}
	return msg
}

// PickDrain selects the account to run under strict drain semantics.
// When reservePct > 0 (e.g. 10), if the current account's cached remaining quota is <= reservePct
// AND another account has quota > reservePct, it proactively advances before starting a new task
// to minimize mid-task quota walls. If all accounts are <= reservePct, it falls back cleanly to
// any available account (> 0.5%).
func PickDrain(
	order []string,
	st *vault.State,
	quotas map[string]*vault.Quota,
	forceNext bool,
	now float64,
) (string, string) {
	return PickDrainWithReserve(order, st, quotas, forceNext, 0, now)
}

func PickDrainWithReserve(
	order []string,
	st *vault.State,
	quotas map[string]*vault.Quota,
	forceNext bool,
	reservePct float64,
	now float64,
) (string, string) {
	PruneExpiredCooldowns(st, now)
	if len(order) == 0 {
		return "", i18n.T("router.pool_empty")
	}

	active := st.Active
	idx := -1
	for i, e := range order {
		if e == active {
			idx = i
			break
		}
	}

	if idx < 0 {
		active = order[0]
		idx = 0
		for i, e := range order {
			q := quotas[e]
			if q != nil && q.D7Used != nil && *q.D7Used > 0 && *q.D7Used < 99.5 {
				if ok, _ := AccountAvailability(e, st, quotas, now); ok && AboveReserve(q, reservePct) {
					active = e
					idx = i
					break
				}
			}
		}
	}

	if !forceNext {
		if ok, _ := AccountAvailability(active, st, quotas, now); ok {
			if AboveReserve(quotas[active], reservePct) {
				st.Active = active
				st.Order = append([]string(nil), order...)
				return active, "drain-current"
			}
			// Proactive low-quota switch: look for a fresher account strictly above reservePct
			for step := 1; step < len(order); step++ {
				e := order[(idx+step)%len(order)]
				if ok2, _ := AccountAvailability(e, st, quotas, now); ok2 && AboveReserve(quotas[e], reservePct) {
					st.Active = e
					st.Order = append([]string(nil), order...)
					return e, "reserve-advanced"
				}
			}
			// No account above reservePct -> keep draining current available account
			st.Active = active
			st.Order = append([]string(nil), order...)
			return active, "drain-current"
		}
	}

	// Prefer accounts above reservePct first when advancing
	if reservePct > 0.5 {
		for step := 1; step < len(order); step++ {
			e := order[(idx+step)%len(order)]
			if ok, _ := AccountAvailability(e, st, quotas, now); ok && AboveReserve(quotas[e], reservePct) {
				st.Active = e
				st.Order = append([]string(nil), order...)
				return e, "drain-advanced"
			}
		}
	}

	// Fallback: any available account (> 0.5%)
	for step := 1; step < len(order); step++ {
		e := order[(idx+step)%len(order)]
		if ok, _ := AccountAvailability(e, st, quotas, now); ok {
			st.Active = e
			st.Order = append([]string(nil), order...)
			return e, "drain-advanced"
		}
	}

	if forceNext {
		if ok, _ := AccountAvailability(active, st, quotas, now); ok {
			return active, "only-available"
		}
	}

	return "", formatExhaustedMessage(order, st, quotas, now)
}
