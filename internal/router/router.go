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

// StatusKind returns a stable, language-independent availability code: "ok", "cooling", "7d", or "5h".
func StatusKind(email string, st *vault.State, quotas map[string]*vault.Quota, now float64) string {
	if cd := st.Cooldowns[email]; cd != nil && cd.Until > now {
		return "cooling"
	}
	if q := quotas[email]; q != nil {
		if q.D7Rem != nil && *q.D7Rem <= 0.5 {
			return "7d"
		}
		if q.H5Rem != nil && *q.H5Rem <= 0.5 {
			return "5h"
		}
	}
	return "ok"
}

func AccountAvailability(email string, st *vault.State, quotas map[string]*vault.Quota, now float64) (bool, string) {
	return AccountAvailabilityForPool(email, PoolAny, st, quotas, now)
}

// AccountAvailabilityForPool checks whether email has usable quota and no active cooldown
// for the specific model bucket (PoolClaude checks 3p C5/C7 + claude cooldown; PoolGemini/PoolAny
// checks Gemini H5/D7 + gemini cooldown). Global cooldowns block all pools.
func AccountAvailabilityForPool(email string, pool Pool, st *vault.State, quotas map[string]*vault.Quota, now float64) (bool, string) {
	if st != nil {
		if cd := st.Cooldowns[email]; cd != nil && cd.Until > now {
			return false, i18n.T("router.cooling", vault.FmtDuration(cd.Until-now))
		}
		if pool != PoolAny && st.PoolCooldowns != nil {
			if cd := st.PoolCooldowns[email][string(pool)]; cd != nil && cd.Until > now {
				return false, i18n.T("router.cooling", vault.FmtDuration(cd.Until-now))
			}
		}
	}
	if q := quotas[email]; q != nil {
		if pool == PoolClaude {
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

func MarkCooldown(st *vault.State, email string, seconds int, reason string, now float64) {
	if seconds < 60 {
		seconds = 60
	}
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
	if pool == PoolAny {
		MarkCooldown(st, email, seconds, reason, now)
		return
	}
	if seconds < 60 {
		seconds = 60
	}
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
// a live quota snapshot confirms that bucket actually has usable quota again.
func ReconcileCooldownWithQuota(st *vault.State, email string, q *vault.Quota) bool {
	if st == nil || q == nil || q.Error != "" {
		return false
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
			if geminiOK && pm[string(PoolGemini)] != nil {
				delete(pm, string(PoolGemini))
				cleared = true
			}
			if claudeOK && pm[string(PoolClaude)] != nil {
				delete(pm, string(PoolClaude))
				cleared = true
			}
			if len(pm) == 0 {
				delete(st.PoolCooldowns, email)
			}
		}
	}

	if st.Cooldowns[email] != nil && geminiOK {
		if (q.C7Rem == nil || *q.C7Rem > 0.5) && (q.C5Rem == nil || *q.C5Rem > 0.5) {
			delete(st.Cooldowns, email)
			cleared = true
		}
	}
	return cleared
}

// PickForPool selects the best account for a specific model bucket starting from currentEmail
// without mutating st.Active (ideal for per-request cross-pool routing in seamless proxy).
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

// NextStandby returns the next available account after currentEmail in cyclic drain order.
func NextStandby(order []string, currentEmail string, st *vault.State, quotas map[string]*vault.Quota, now float64) string {
	idx := -1
	for i, e := range order {
		if e == currentEmail {
			idx = i
			break
		}
	}
	if idx < 0 || len(order) < 2 {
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

	soonest := 0.0
	for _, e := range order {
		wait := 0.0
		if cd := st.Cooldowns[e]; cd != nil && cd.Until > now && cd.Until > wait {
			wait = cd.Until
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
	return "", msg
}
