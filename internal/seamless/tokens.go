package seamless

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// TokenProvider supplies active OAuth bearer tokens and performs thread-safe seamless failover.
type TokenProvider interface {
	Current() (email string, accessToken string, err error)
	Refresh(email string) (accessToken string, ok bool)
	Failover(failedEmail string, reason string) (nextEmail string, nextToken string, ok bool)
	MaxAttempts() int
}

// PoolTokenProvider optionally extends TokenProvider with model-bucket-aware selection
// (Gemini vs Claude/GPT), pool-scoped 429 cooldowns, and zero-request passive quota sync.
type PoolTokenProvider interface {
	TokenProvider
	CurrentForPool(pool router.Pool) (email string, accessToken string, err error)
	FailoverForPool(failedEmail string, pool router.Pool, reason string) (nextEmail string, nextToken string, ok bool)
	ObserveQuota(email string, q *vault.Quota)
}

// CooldownTokenProvider optionally extends PoolTokenProvider so the seamless proxy can pass
// exact parsed 429 retry/reset durations instead of relying on the default 30-minute fallback.
type CooldownTokenProvider interface {
	FailoverForPoolWithCooldown(failedEmail string, pool router.Pool, cooldownSec int, reason string) (nextEmail string, nextToken string, ok bool)
	RecordPoolCooldown(failedEmail string, pool router.Pool, cooldownSec int, reason string)
}

// SwitchableTokenProvider optionally extends TokenProvider with live in-session account hot-swap
// and manual pin/lock controls (used by /next, Desktop Workbench UI, and MCP switch_account).
type SwitchableTokenProvider interface {
	SwitchNext(targetKeyword string, pool router.Pool, reason string) (oldEmail, newEmail string, locked bool, err error)
	Unpin() (activeEmail string)
	PinnedEmail() (email string, locked bool)
	SwitchCount() int
}

var probeAccountCLIFn = quota.ProbeAccountCLI

// VaultTokenProvider manages live multi-account OAuth tokens backed by *vault.Vault.
type VaultTokenProvider struct {
	vault      *vault.Vault
	agyBin     string
	reservePct float64
	autoSwitch bool
	onSwitch   func(oldEmail, newEmail, reason string)

	mu              sync.Mutex
	currentEmail    string
	pinnedEmail     string
	locked          bool
	switchCount     int
	accounts        map[string]*vault.Account
	order           []string
	cachedState     *vault.State
	cachedStateAt   time.Time
	cachedTokens      map[string]cachedTok
	lastRefreshAt     map[string]time.Time
	lastRefreshFailAt map[string]time.Time
	refreshInFlight   map[string]chan struct{}
	prewarmWg         sync.WaitGroup
}

type cachedTok struct {
	token  string
	expiry float64
}

func NewVaultTokenProvider(
	v *vault.Vault,
	agyBin string,
	initialEmail string,
	reservePct float64,
	autoSwitch bool,
	onSwitch func(oldEmail, newEmail, reason string),
) *VaultTokenProvider {
	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)
	p := &VaultTokenProvider{
		vault:           v,
		agyBin:          agyBin,
		reservePct:      reservePct,
		autoSwitch:      autoSwitch,
		onSwitch:        onSwitch,
		currentEmail:    initialEmail,
		accounts:        accounts,
		order:           order,
		cachedState:     st,
		cachedStateAt:   time.Now(),
		cachedTokens:    make(map[string]cachedTok),
		lastRefreshAt:   make(map[string]time.Time),
		refreshInFlight: make(map[string]chan struct{}),
	}
	p.prewarmNextStandbyAsync(initialEmail)
	return p
}

// prewarmNextStandbyAsync quietly refreshes the next standby account's OAuth token in the
// background so mid-turn 429 failover completes in <1ms with zero refresh latency.
func (p *VaultTokenProvider) prewarmNextStandbyAsync(curEmail string) {
	if !p.autoSwitch {
		return
	}
	p.prewarmWg.Add(1)
	go func() {
		defer p.prewarmWg.Done()
		now := float64(time.Now().UnixNano()) / 1e9
		st := p.vault.LoadState()
		quotas := quota.Effective(st, now)
		p.mu.Lock()
		order := append([]string(nil), p.order...)
		accounts := p.accounts
		p.mu.Unlock()

		standby := router.NextStandby(order, curEmail, st, quotas, now)
		if standby == "" {
			return
		}
		acct := accounts[standby]
		if acct == nil {
			return
		}
		if tok, exp := readBestTokenFromDisk(acct); tok != "" && (exp == 0 || exp > now+180) {
			p.mu.Lock()
			p.cachedTokens[standby] = cachedTok{token: tok, expiry: exp}
			p.mu.Unlock()
			return
		}
		_, _ = p.ensureFreshToken(acct, true)
	}()
}

func (p *VaultTokenProvider) waitPrewarm() {
	p.prewarmWg.Wait()
}

func (p *VaultTokenProvider) MaxAttempts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.autoSwitch || len(p.order) < 1 {
		return 1
	}
	return len(p.order)
}

func (p *VaultTokenProvider) CurrentEmail() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.currentEmail
}

// PinCurrent pins the active account in-memory so balanced routing or reserve thresholds
// do not bounce requests away from a user-selected account (auto-clears on 429 failover or Unpin).
func (p *VaultTokenProvider) PinCurrent(email string, lock bool) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return
	}
	p.mu.Lock()
	p.currentEmail = email
	p.pinnedEmail = email
	p.locked = lock
	p.mu.Unlock()
}

// PinnedEmail returns the currently pinned account email and whether it was explicitly locked.
func (p *VaultTokenProvider) PinnedEmail() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pinnedEmail, p.locked
}

// SwitchCount returns the number of live switches performed in this session.
func (p *VaultTokenProvider) SwitchCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.switchCount
}

// Unpin clears any manual account lock/pin and resumes automatic routing immediately.
func (p *VaultTokenProvider) Unpin() string {
	p.mu.Lock()
	p.pinnedEmail = ""
	p.locked = false
	cur := p.currentEmail
	p.mu.Unlock()
	return cur
}

// SwitchTo manually hot-swaps and locks the active serving account in-place without restarting
// the child CLI or Desktop App process, warming the target token before activating.
func (p *VaultTokenProvider) SwitchTo(targetEmail, reason string) (string, error) {
	targetEmail = strings.ToLower(strings.TrimSpace(targetEmail))
	p.mu.Lock()
	p.accounts = p.vault.ListAccounts()
	st := p.vault.LoadState()
	p.order = p.vault.OrderedEmails(p.accounts, st)
	acct := p.accounts[targetEmail]
	if acct == nil {
		p.mu.Unlock()
		return "", errors.New("target account not found in vault: " + targetEmail)
	}
	p.mu.Unlock()

	tok, err := p.ensureFreshToken(acct, false)
	if err != nil || tok == "" {
		if err == nil {
			err = errors.New("no valid access token for " + targetEmail)
		}
		return "", err
	}

	p.mu.Lock()
	oldEmail := p.currentEmail
	p.currentEmail = targetEmail
	p.pinnedEmail = targetEmail
	p.locked = true
	if oldEmail != targetEmail {
		p.switchCount++
	}
	orderCopy := append([]string(nil), p.order...)
	cb := p.onSwitch
	p.mu.Unlock()

	_ = p.vault.UpdateState(func(s *vault.State) {
		s.Active = targetEmail
		s.Order = orderCopy
		delete(s.Cooldowns, targetEmail)
		delete(s.PoolCooldowns, targetEmail)
	})
	p.mu.Lock()
	p.cachedState = nil
	p.mu.Unlock()
	_ = p.vault.ActivateToken(acct)
	if cb != nil && oldEmail != targetEmail {
		cb(oldEmail, targetEmail, reason)
	}
	p.prewarmNextStandbyAsync(targetEmail)
	return targetEmail, nil
}

// SwitchNext performs an explicit in-session account switch (triggered by `/next`, `/next <keyword>`,
// or Desktop Workbench lock/switch).
//   - Empty targetKeyword: advances to the next eligible account for `pool` strictly respecting
//     the current routing strategy and reserve threshold (soft-pinned so balanced strategy does not
//     bounce back on the next turn; clears any prior manual lock).
//   - Non-empty targetKeyword: matches exact email or unique substring, clears target cooldowns,
//     and explicitly locks onto that account until Unpin, /next, or 429 failover.
func (p *VaultTokenProvider) SwitchNext(targetKeyword string, pool router.Pool, reason string) (string, string, bool, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "manual-slash-next"
	}
	p.mu.Lock()
	oldEmail := p.currentEmail
	p.accounts = p.vault.ListAccounts()
	st := p.vault.LoadState()
	p.order = p.vault.OrderedEmails(p.accounts, st)
	if len(p.order) == 0 {
		p.mu.Unlock()
		return oldEmail, "", false, errors.New("account pool is empty")
	}

	now := float64(time.Now().UnixNano()) / 1e9
	quotas := quota.Effective(st, now)
	kw := strings.ToLower(strings.TrimSpace(targetKeyword))
	var nextEmail string
	explicitLock := false

	if kw == "" {
		effPool := pool
		if effPool == router.PoolAny {
			effPool = router.PoolGemini
		}
		stCopy := cloneStateForRouting(st)
		picked, why := router.PickForPool(p.order, oldEmail, effPool, stCopy, quotas, true, p.reservePct, now)
		if picked == "" {
			p.mu.Unlock()
			return oldEmail, "", p.locked, errors.New("no available account in pool (" + why + ")")
		}
		if picked == oldEmail {
			p.mu.Unlock()
			return oldEmail, oldEmail, p.locked, errors.New("no other available account in pool")
		}
		nextEmail = picked
	} else {
		var hits []string
		for _, e := range p.order {
			if e == kw {
				hits = []string{e}
				break
			}
			if strings.Contains(e, kw) {
				hits = append(hits, e)
			}
		}
		if len(hits) == 0 {
			p.mu.Unlock()
			return oldEmail, "", p.locked, fmt.Errorf("no account matched %q", targetKeyword)
		}
		if len(hits) > 1 {
			p.mu.Unlock()
			return oldEmail, "", p.locked, fmt.Errorf("multiple accounts matched %q: %s", targetKeyword, strings.Join(hits, ", "))
		}
		nextEmail = hits[0]
		explicitLock = true
	}

	nextAcct := p.accounts[nextEmail]
	if nextAcct == nil {
		p.mu.Unlock()
		return oldEmail, "", p.locked, fmt.Errorf("account %s not found in vault", nextEmail)
	}
	orderCopy := append([]string(nil), p.order...)
	p.mu.Unlock()

	if tok, err := p.ensureFreshToken(nextAcct, false); err != nil || tok == "" {
		if err == nil {
			err = errors.New("empty access token")
		}
		return oldEmail, "", false, fmt.Errorf("failed to obtain access token for %s: %w", nextEmail, err)
	}

	p.mu.Lock()
	p.currentEmail = nextEmail
	p.pinnedEmail = nextEmail
	p.locked = explicitLock
	if nextEmail != oldEmail {
		p.switchCount++
	}
	p.cachedState = nil
	cb := p.onSwitch
	p.mu.Unlock()

	_ = p.vault.UpdateState(func(s *vault.State) {
		s.Active = nextEmail
		s.Order = orderCopy
		if explicitLock {
			delete(s.Cooldowns, nextEmail)
			delete(s.PoolCooldowns, nextEmail)
		}
	})
	_ = p.vault.ActivateToken(nextAcct)
	if cb != nil && nextEmail != oldEmail {
		cb(oldEmail, nextEmail, reason)
	}
	p.prewarmNextStandbyAsync(nextEmail)
	return oldEmail, nextEmail, explicitLock, nil
}

func (p *VaultTokenProvider) Current() (string, string, error) {
	p.mu.Lock()
	email := p.currentEmail
	acct := p.accounts[email]
	p.mu.Unlock()
	if acct == nil {
		return "", "", errors.New("active account not found in vault")
	}
	tok, err := p.ensureFreshToken(acct, false)
	if err != nil {
		return email, "", err
	}
	return email, tok, nil
}

// cloneStateForRouting returns a safe copy of st with independent Order/Cooldowns/PoolCooldowns
// maps so callers invoking router.PruneExpiredCooldowns concurrently never race on shared maps.
func cloneStateForRouting(st *vault.State) *vault.State {
	if st == nil {
		return nil
	}
	cp := *st
	cp.Order = append([]string(nil), st.Order...)
	cp.Cooldowns = make(map[string]*vault.Cooldown, len(st.Cooldowns))
	for k, v := range st.Cooldowns {
		if v != nil {
			vc := *v
			cp.Cooldowns[k] = &vc
		}
	}
	cp.PoolCooldowns = make(map[string]map[string]*vault.Cooldown, len(st.PoolCooldowns))
	for email, pm := range st.PoolCooldowns {
		inner := make(map[string]*vault.Cooldown, len(pm))
		for pk, v := range pm {
			if v != nil {
				vc := *v
				inner[pk] = &vc
			}
		}
		cp.PoolCooldowns[email] = inner
	}
	return &cp
}

// snapshotStateLocked returns an isolated clone of vault state (reloading from disk at most every
// 500ms or when forceReload is true) so concurrent multi-model requests never race on shared maps.
func (p *VaultTokenProvider) snapshotStateLocked(forceReload bool) *vault.State {
	if forceReload || p.cachedState == nil || time.Since(p.cachedStateAt) >= 500*time.Millisecond {
		p.accounts = p.vault.ListAccounts()
		st := p.vault.LoadState()
		p.order = p.vault.OrderedEmails(p.accounts, st)
		p.cachedState = st
		p.cachedStateAt = time.Now()
	}
	return cloneStateForRouting(p.cachedState)
}

// CurrentForPool picks an account with usable quota/no cooldown for the requested model pool
// (e.g. proactively routing Claude requests to an account with 3p quota when the active account
// only has Gemini quota left, without disturbing Gemini on the active account).
func (p *VaultTokenProvider) CurrentForPool(pool router.Pool) (string, string, error) {
	if !p.autoSwitch || pool == router.PoolAny {
		return p.Current()
	}
	now := float64(time.Now().UnixNano()) / 1e9
	p.mu.Lock()
	curEmail := p.currentEmail
	pinned := p.pinnedEmail
	st := p.snapshotStateLocked(false)
	quotas := quota.Effective(st, now)
	var chosen string
	if pinned != "" {
		if ok, _ := router.AccountAvailabilityForPool(pinned, pool, st, quotas, now); ok && p.accounts[pinned] != nil {
			chosen = pinned
		}
	}
	if chosen == "" {
		chosen, _ = router.PickForPool(p.order, curEmail, pool, st, quotas, false, p.reservePct, now)
	}
	if chosen == "" {
		chosen = curEmail
	}
	acct := p.accounts[chosen]
	p.mu.Unlock()
	if acct == nil {
		return p.Current()
	}
	tok, err := p.ensureFreshToken(acct, false)
	if err != nil {
		return chosen, "", err
	}
	return chosen, tok, nil
}

// FailoverForPool marks only the exhausted model bucket in cooldown (preserving the other
// model pool on failedEmail) and picks the next available account for that bucket.
func (p *VaultTokenProvider) FailoverForPool(failedEmail string, pool router.Pool, reason string) (string, string, bool) {
	return p.FailoverForPoolWithCooldown(failedEmail, pool, DefaultFailoverCooldownSec, reason)
}

// FailoverForPoolWithCooldown marks only the exhausted model bucket (or global account when PoolAny)
// in cooldown for the exact parsed cooldownSec duration and picks the next healthy account whose
// token refreshes cleanly BEFORE committing state.json / ActiveTokenFile.
func (p *VaultTokenProvider) FailoverForPoolWithCooldown(failedEmail string, pool router.Pool, cooldownSec int, reason string) (string, string, bool) {
	if !p.autoSwitch {
		return "", "", false
	}
	if cooldownSec <= 0 {
		cooldownSec = DefaultFailoverCooldownSec
	}
	if pool == router.PoolAny {
		return p.failoverGlobalWithCooldown(failedEmail, cooldownSec, reason)
	}

	p.mu.Lock()
	now := float64(time.Now().UnixNano()) / 1e9
	alreadyCooling := false
	_ = p.vault.UpdateState(func(s *vault.State) {
		if rem, _ := router.PoolCooldownRemaining(failedEmail, pool, s, now); rem > 0 {
			alreadyCooling = true
		}
		if !alreadyCooling || float64(cooldownSec) > existingPoolCooldownRem(s, failedEmail, pool, now) {
			router.MarkPoolCooldown(s, failedEmail, pool, cooldownSec, "seamless 429 ("+string(pool)+": "+reason+")", now)
		}
	})

	st := p.snapshotStateLocked(true)
	orderCopy := append([]string(nil), p.order...)
	acctsCopy := make(map[string]*vault.Account, len(p.accounts))
	for k, a := range p.accounts {
		acctsCopy[k] = a
	}
	p.mu.Unlock()

	quotas := quota.Effective(st, now)
	// Try candidate accounts in policy order until one yields a valid access token; never commit
	// Active / ActiveTokenFile to an account whose token refresh fails.
	remainingOrder := make([]string, 0, len(orderCopy))
	remainingOrder = append(remainingOrder, orderCopy...)
	var chosenEmail, chosenTok string
	var chosenAcct *vault.Account
	for len(remainingOrder) > 0 {
		cand, _ := router.PickForPool(remainingOrder, failedEmail, pool, st, quotas, true, p.reservePct, now)
		if cand == "" || cand == failedEmail {
			break
		}
		acct := acctsCopy[cand]
		if acct != nil {
			if tok, err := p.ensureFreshToken(acct, false); err == nil && tok != "" {
				chosenEmail, chosenTok, chosenAcct = cand, tok, acct
				break
			}
		}
		// Exclude broken candidate and try next healthy account
		filtered := remainingOrder[:0]
		for _, e := range remainingOrder {
			if e != cand {
				filtered = append(filtered, e)
			}
		}
		remainingOrder = filtered
	}
	if chosenEmail == "" || chosenAcct == nil {
		return "", "", false
	}

	// Only advance the global session active account (and notify Desktop/CLI active-account listeners)
	// when the primary Gemini bucket failed on currentEmail; Claude-only failover leaves Gemini
	// pinned on currentEmail so Desktop LiveState.ActiveEmail is not corrupted.
	var cb func(oldEmail, newEmail, reason string)
	p.mu.Lock()
	if failedEmail == p.pinnedEmail && pool == router.PoolGemini {
		p.pinnedEmail = ""
		p.locked = false
	}
	if failedEmail == p.currentEmail && pool == router.PoolGemini {
		p.currentEmail = chosenEmail
		p.switchCount++
		p.cachedState = nil
		_ = p.vault.UpdateState(func(s *vault.State) {
			s.Active = chosenEmail
			s.Order = orderCopy
		})
		_ = p.vault.ActivateToken(chosenAcct)
		cb = p.onSwitch
	}
	p.mu.Unlock()

	if cb != nil {
		cb(failedEmail, chosenEmail, string(pool)+": "+reason)
	}
	p.prewarmNextStandbyAsync(chosenEmail)
	return chosenEmail, chosenTok, true
}

func existingPoolCooldownRem(s *vault.State, email string, pool router.Pool, now float64) float64 {
	if s == nil || s.PoolCooldowns == nil {
		return 0
	}
	if cd := s.PoolCooldowns[email][string(pool)]; cd != nil && cd.Until > now {
		return cd.Until - now
	}
	return 0
}

// RecordPoolCooldown persists a parsed 429 cooldown even when no alternative account remains
// for failover (e.g., last attempt in pool), ensuring status/routing sees the true reset window.
func (p *VaultTokenProvider) RecordPoolCooldown(failedEmail string, pool router.Pool, cooldownSec int, reason string) {
	if failedEmail == "" {
		return
	}
	if cooldownSec <= 0 {
		cooldownSec = DefaultFailoverCooldownSec
	}
	now := float64(time.Now().UnixNano()) / 1e9
	_ = p.vault.UpdateState(func(s *vault.State) {
		if pool == router.PoolAny {
			router.MarkCooldown(s, failedEmail, cooldownSec, "seamless 429 ("+reason+")", now)
			return
		}
		if float64(cooldownSec) > existingPoolCooldownRem(s, failedEmail, pool, now) {
			router.MarkPoolCooldown(s, failedEmail, pool, cooldownSec, "seamless 429 ("+string(pool)+": "+reason+")", now)
		}
	})
	p.mu.Lock()
	p.cachedState = nil
	p.mu.Unlock()
}

// ObserveQuota persists a passively sniffed quota snapshot from official `agy` / Desktop
// retrieveUserQuotaSummary 200 responses with zero extra outbound API requests.
func (p *VaultTokenProvider) ObserveQuota(email string, q *vault.Quota) {
	if email == "" || q == nil || q.Error != "" {
		return
	}
	_ = p.vault.UpdateState(func(s *vault.State) {
		merged := quota.MergeQuotaSnapshots(s.Quotas[email], q)
		s.Quotas[email] = merged
		// Reconcile strictly against the newly observed unmerged snapshot `q` so a partial summary
		// (e.g. Claude-only) never clears a fresh Gemini cooldown using stale merged percentages.
		router.ReconcileCooldownWithPassiveQuota(s, email, q)
	})
	p.mu.Lock()
	p.cachedState = nil
	p.mu.Unlock()
}

func (p *VaultTokenProvider) Refresh(email string) (string, bool) {
	p.mu.Lock()
	acct := p.accounts[email]
	p.mu.Unlock()
	if acct == nil {
		return "", false
	}
	tok, err := p.ensureFreshToken(acct, true)
	if err != nil || tok == "" {
		return "", false
	}
	return tok, true
}

func (p *VaultTokenProvider) Failover(failedEmail, reason string) (string, string, bool) {
	return p.failoverGlobalWithCooldown(failedEmail, DefaultFailoverCooldownSec, reason)
}

func (p *VaultTokenProvider) failoverGlobalWithCooldown(failedEmail string, cooldownSec int, reason string) (string, string, bool) {
	if !p.autoSwitch {
		return "", "", false
	}
	if cooldownSec <= 0 {
		cooldownSec = DefaultFailoverCooldownSec
	}

	p.mu.Lock()
	// Concurrent 429 guard: if another request already switched away from failedEmail,
	// reuse the newly active account instead of skipping it!
	if p.currentEmail != "" && p.currentEmail != failedEmail {
		cur := p.currentEmail
		acct := p.accounts[cur]
		p.mu.Unlock()
		if acct == nil {
			return "", "", false
		}
		tok, err := p.ensureFreshToken(acct, false)
		if err != nil || tok == "" {
			return "", "", false
		}
		return cur, tok, true
	}

	now := float64(time.Now().UnixNano()) / 1e9
	_ = p.vault.UpdateState(func(s *vault.State) {
		router.MarkCooldown(s, failedEmail, cooldownSec, "seamless 429 ("+reason+")", now)
	})

	st := p.snapshotStateLocked(true)
	orderCopy := append([]string(nil), p.order...)
	acctsCopy := make(map[string]*vault.Account, len(p.accounts))
	for k, a := range p.accounts {
		acctsCopy[k] = a
	}
	p.mu.Unlock()

	quotas := quota.Effective(st, now)
	remainingOrder := make([]string, 0, len(orderCopy))
	remainingOrder = append(remainingOrder, orderCopy...)
	var chosenEmail, chosenTok string
	var chosenAcct *vault.Account
	for len(remainingOrder) > 0 {
		stCopy := cloneStateForRouting(st)
		stCopy.Active = failedEmail
		cand, _ := router.Pick(remainingOrder, stCopy, quotas, true, p.reservePct, now)
		if cand == "" || cand == failedEmail {
			break
		}
		acct := acctsCopy[cand]
		if acct != nil {
			if tok, err := p.ensureFreshToken(acct, false); err == nil && tok != "" {
				chosenEmail, chosenTok, chosenAcct = cand, tok, acct
				break
			}
		}
		filtered := remainingOrder[:0]
		for _, e := range remainingOrder {
			if e != cand {
				filtered = append(filtered, e)
			}
		}
		remainingOrder = filtered
	}
	if chosenEmail == "" || chosenAcct == nil {
		return "", "", false
	}

	p.mu.Lock()
	p.currentEmail = chosenEmail
	if failedEmail == p.pinnedEmail {
		p.pinnedEmail = ""
		p.locked = false
	}
	p.switchCount++
	p.cachedState = nil
	_ = p.vault.UpdateState(func(s *vault.State) {
		s.Active = chosenEmail
		s.Order = orderCopy
	})
	_ = p.vault.ActivateToken(chosenAcct)
	cb := p.onSwitch
	p.mu.Unlock()

	if cb != nil {
		cb(failedEmail, chosenEmail, reason)
	}
	p.prewarmNextStandbyAsync(chosenEmail)
	return chosenEmail, chosenTok, true
}

func (p *VaultTokenProvider) ensureFreshToken(acct *vault.Account, forceRefresh bool) (string, error) {
	now := float64(time.Now().UnixNano()) / 1e9

	if !forceRefresh {
		p.mu.Lock()
		if ct, ok := p.cachedTokens[acct.Email]; ok && ct.token != "" && (ct.expiry == 0 || ct.expiry > now+30) {
			p.mu.Unlock()
			return ct.token, nil
		}
		p.mu.Unlock()

		if tok, exp := readBestTokenFromDisk(acct); tok != "" && (exp == 0 || exp > now+30) {
			p.mu.Lock()
			p.cachedTokens[acct.Email] = cachedTok{token: tok, expiry: exp}
			p.mu.Unlock()
			return tok, nil
		}
	}

	// Singleflight coalescing per account: if multiple concurrent RPCs hit HTTP 401 at once,
	// only one official CLI refresh runs while peers wait for the brand-new token instead of
	// replaying the expired token in a 401 burst.
	p.mu.Lock()
	if p.refreshInFlight == nil {
		p.refreshInFlight = make(map[string]chan struct{})
	}
	if waitCh, busy := p.refreshInFlight[acct.Email]; busy {
		p.mu.Unlock()
		<-waitCh
		p.mu.Lock()
		ct := p.cachedTokens[acct.Email]
		p.mu.Unlock()
		if ct.token != "" {
			return ct.token, nil
		}
		if tok, exp := readBestTokenFromDisk(acct); tok != "" {
			p.mu.Lock()
			p.cachedTokens[acct.Email] = cachedTok{token: tok, expiry: exp}
			p.mu.Unlock()
			return tok, nil
		}
		return "", errors.New("no fresh access_token available after coalesced refresh")
	}

	// If another process or native agy already wrote a newer, distinct token to disk, adopt it without spawning CLI.
	prevTok := p.cachedTokens[acct.Email].token
	if tok, exp := readBestTokenFromDisk(acct); tok != "" && tok != prevTok && (exp == 0 || exp > now+30) {
		p.cachedTokens[acct.Email] = cachedTok{token: tok, expiry: exp}
		p.mu.Unlock()
		return tok, nil
	}

	// Rate-limit completed successful CLI refreshes to at most once every 15s per account.
	// Failed/timed-out refreshes use a short backoff instead so they never lock out a subsequent 401 retry.
	if time.Since(p.lastRefreshAt[acct.Email]) < 15*time.Second {
		ct := p.cachedTokens[acct.Email]
		p.mu.Unlock()
		if ct.token != "" && (ct.expiry == 0 || ct.expiry > now+15) {
			return ct.token, nil
		}
		return "", errors.New("token refresh throttled")
	}
	if !forceRefresh && p.lastRefreshFailAt != nil && time.Since(p.lastRefreshFailAt[acct.Email]) < 2*time.Second {
		p.mu.Unlock()
		return "", errors.New("token refresh recently failed")
	}

	waitCh := make(chan struct{})
	p.refreshInFlight[acct.Email] = waitCh
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		delete(p.refreshInFlight, acct.Email)
		close(waitCh)
		p.mu.Unlock()
	}()

	// Trigger official silent OAuth refresh via detached `agy --print /usage` in isolated acct.HomeDir
	_ = probeAccountCLIFn(acct, p.agyBin, 25*time.Second)
	tok, exp := readBestTokenFromDisk(acct)
	nowAfter := float64(time.Now().UnixNano()) / 1e9
	stillExpired := exp > 0 && exp <= nowAfter+15
	unchangedForced := forceRefresh && prevTok != "" && tok == prevTok

	p.mu.Lock()
	if p.lastRefreshFailAt == nil {
		p.lastRefreshFailAt = make(map[string]time.Time)
	}
	if tok == "" || stillExpired || unchangedForced {
		p.lastRefreshFailAt[acct.Email] = time.Now()
		p.mu.Unlock()
		if tok == "" {
			return "", errors.New("no fresh access_token available after refresh")
		}
		if stillExpired {
			return "", errors.New("access_token remained expired after refresh")
		}
		return tok, nil
	}
	p.lastRefreshAt[acct.Email] = time.Now()
	delete(p.lastRefreshFailAt, acct.Email)
	p.cachedTokens[acct.Email] = cachedTok{token: tok, expiry: exp}
	p.mu.Unlock()
	return tok, nil
}

func readBestTokenFromDisk(acct *vault.Account) (string, float64) {
	var bestTok string
	var bestExp float64
	if meta, err := vault.ReadTokenMeta(acct.TokenFile); err == nil && meta.AccessToken != "" {
		bestTok = meta.AccessToken
		bestExp = meta.Expiry
	}
	if activeMeta, err := vault.ReadTokenMeta(vault.ActiveTokenFile()); err == nil &&
		activeMeta.Email == acct.Email && activeMeta.AccessToken != "" && activeMeta.Expiry > bestExp {
		bestTok = activeMeta.AccessToken
		bestExp = activeMeta.Expiry
	}
	return bestTok, bestExp
}
