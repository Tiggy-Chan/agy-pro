package webagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const (
	webStateFileName   = "web-state.json"
	webGatewayFileName = "web-gateway.json"
	webBrowserFileName = "web-browser.json"
	webSnapshotsDir    = "web-snapshots"
	webProfileDir      = "web-browser-profile"
	webBinDir          = "bin"
)

// Store manages persisted Gemini Web multi-account pool state, live gateway discovery metadata,
// browser process tracking, isolated profile location, bundled tool binaries, and atomic patch snapshots.
type Store struct {
	StateDir string
	mu       sync.Mutex
}

func NewStore(stateDir string) *Store {
	if strings.TrimSpace(stateDir) == "" {
		stateDir = vault.DefaultStateDir()
	}
	return &Store{StateDir: stateDir}
}

func (s *Store) StatePath() string         { return filepath.Join(s.StateDir, webStateFileName) }
func (s *Store) GatewayPath() string       { return filepath.Join(s.StateDir, webGatewayFileName) }
func (s *Store) BrowserPath() string       { return filepath.Join(s.StateDir, webBrowserFileName) }
func (s *Store) SnapshotsDir() string      { return filepath.Join(s.StateDir, webSnapshotsDir) }
func (s *Store) BrowserProfileDir() string { return filepath.Join(s.StateDir, webProfileDir) }
func (s *Store) BinDir() string            { return filepath.Join(s.StateDir, webBinDir) }
func (s *Store) LogsDir() string           { return filepath.Join(s.StateDir, "logs") }

// HasBrowserProfile checks whether the isolated Chrome profile already has persisted session data
// (indicating the user completed initial sign-in at least once on macOS, Linux, or Windows).
func (s *Store) HasBrowserProfile() bool {
	prof := s.BrowserProfileDir()
	candidates := []string{
		filepath.Join(prof, "Default", "Cookies"),
		filepath.Join(prof, "Default", "Network", "Cookies"),
		filepath.Join(prof, "Local State"),
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Size() > 0 {
			return true
		}
	}
	return false
}

// LoadState reads <StateDir>/web-state.json. Missing or corrupt files return a fresh empty state.
func (s *Store) LoadState() *WebState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadStateLocked()
}

func (s *Store) loadStateLocked() *WebState {
	st := &WebState{}
	raw, err := os.ReadFile(s.StatePath())
	if err != nil {
		return st
	}
	if err := json.Unmarshal(raw, st); err != nil {
		return &WebState{}
	}
	// Migrate legacy single LastQuota cleanly into Accounts slice.
	if len(st.Accounts) == 0 && st.LastQuota != nil && (st.LastQuota.Account != "" || st.LastQuota.H5Rem != nil || st.LastQuota.D7Rem != nil) {
		cp := cloneWebQuota(st.LastQuota)
		st.Accounts = []*WebQuota{cp}
	}
	if st.Strategy == "" {
		st.Strategy = DefaultWebStrategy
	}
	if st.Policy == "" {
		st.Policy = DefaultWebPolicy
	}
	return st
}

// UpdateState performs an atomic read-modify-write cycle on web-state.json (0600).
func (s *Store) UpdateState(fn func(*WebState)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loadStateLocked()
	fn(st)
	if st.Strategy == "" {
		st.Strategy = DefaultWebStrategy
	}
	if st.Policy == "" {
		st.Policy = DefaultWebPolicy
	}
	if len(st.Tasks) > MaxTaskHistory {
		st.Tasks = st.Tasks[len(st.Tasks)-MaxTaskHistory:]
	}
	if len(st.Audit) > MaxAuditEntries {
		st.Audit = st.Audit[len(st.Audit)-MaxAuditEntries:]
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.StateDir, 0o700); err != nil {
		return err
	}
	return vault.AtomicWriteFile(s.StatePath(), append(raw, '\n'), 0o600)
}

func cloneWebQuota(q *WebQuota) *WebQuota {
	if q == nil {
		return nil
	}
	cp := *q
	if q.H5Rem != nil {
		cp.H5Rem = floatPtr(*q.H5Rem)
	}
	if q.H5Used != nil {
		cp.H5Used = floatPtr(*q.H5Used)
	}
	if q.D7Rem != nil {
		cp.D7Rem = floatPtr(*q.D7Rem)
	}
	if q.D7Used != nil {
		cp.D7Used = floatPtr(*q.D7Used)
	}
	if len(q.Buckets) > 0 {
		cp.Buckets = append([]QuotaBucket(nil), q.Buckets...)
	}
	return &cp
}

// RecordQuota upserts a single account quota snapshot into the multi-account pool and keeps LastQuota synced.
func (s *Store) RecordQuota(q *WebQuota) error {
	if q == nil {
		return nil
	}
	return s.UpdateState(func(st *WebState) {
		cp := cloneWebQuota(q)
		upsertAccountLocked(st, cp)
		st.LastQuota = cloneWebQuota(cp)
		if st.ActiveAccount == "" && cp.Account != "" {
			st.ActiveAccount = strings.ToLower(cp.Account)
		}
	})
}

// ReplaceAccounts updates the full discovered multi-account pool from a live /u/0..N sweep,
// preserving active cooldowns if the freshly probed page didn't clear them.
func (s *Store) ReplaceAccounts(fresh []*WebQuota) error {
	if len(fresh) == 0 {
		return nil
	}
	return s.UpdateState(func(st *WebState) {
		prevByKey := map[string]*WebQuota{}
		for _, a := range st.Accounts {
			if a != nil {
				prevByKey[accountKey(a)] = a
			}
		}
		now := nowUnix()
		next := make([]*WebQuota, 0, len(fresh))
		for _, f := range fresh {
			if f == nil {
				continue
			}
			cp := cloneWebQuota(f)
			// Preserve an unexpired passive cooldown if the fresh usage page didn't report positive remaining quota.
			if prev := prevByKey[accountKey(cp)]; prev != nil && prev.CooldownUntil > now {
				if cp.H5Rem == nil || *cp.H5Rem <= 0.5 || cp.ModelLimited {
					cp.CooldownUntil = prev.CooldownUntil
				}
			}
			next = append(next, cp)
		}
		sort.SliceStable(next, func(i, j int) bool {
			return next[i].AuthUser < next[j].AuthUser
		})
		st.Accounts = next
		// Ensure ActiveAccount stays valid if still present.
		foundActive := false
		for _, a := range next {
			if st.ActiveAccount != "" && strings.EqualFold(a.Account, st.ActiveAccount) {
				foundActive = true
				st.LastQuota = cloneWebQuota(a)
				break
			}
		}
		if !foundActive && len(next) > 0 {
			best := PickBestAccountFrom(next, "", st.Strategy, now)
			if best == nil {
				best = next[0]
			}
			if best.Account != "" {
				st.ActiveAccount = strings.ToLower(best.Account)
			}
			st.LastQuota = cloneWebQuota(best)
		}
	})
}

// MarkAccountLimited records a passive rate-limit banner and cooldown on one web account.
func (s *Store) MarkAccountLimited(email string, authUser int, banner string, cooldownSec float64) error {
	if cooldownSec <= 0 {
		cooldownSec = DefaultWebCooldownSec
	}
	now := nowUnix()
	return s.UpdateState(func(st *WebState) {
		var target *WebQuota
		for _, a := range st.Accounts {
			if a == nil {
				continue
			}
			if (email != "" && strings.EqualFold(a.Account, email)) || (email == "" && a.AuthUser == authUser) {
				target = a
				break
			}
		}
		if target == nil {
			target = &WebQuota{Account: email, AuthUser: authUser}
			st.Accounts = append(st.Accounts, target)
		}
		target.LimitBanner = banner
		target.ModelLimited = true
		target.CooldownUntil = now + cooldownSec
		target.Source = "passive_banner"
		target.At = now
		if st.LastQuota == nil || strings.EqualFold(st.LastQuota.Account, target.Account) || st.LastQuota.AuthUser == target.AuthUser {
			st.LastQuota = cloneWebQuota(target)
		}
	})
}

// SetActiveAccount sets the preferred Gemini Web account by email/substring or u:<n>.
func (s *Store) SetActiveAccount(query string) (*WebQuota, error) {
	var picked *WebQuota
	err := s.UpdateState(func(st *WebState) {
		q := strings.ToLower(strings.TrimSpace(query))
		for _, a := range st.Accounts {
			if a == nil {
				continue
			}
			if strings.ToLower(a.Account) == q || strings.Contains(strings.ToLower(a.Account), q) ||
				(strings.HasPrefix(q, "u:") && strings.TrimPrefix(q, "u:") == string(rune('0'+a.AuthUser))) {
				picked = cloneWebQuota(a)
				if a.Account != "" {
					st.ActiveAccount = strings.ToLower(a.Account)
				}
				st.LastQuota = cloneWebQuota(a)
				return
			}
		}
	})
	return picked, err
}

// SetStrategy configures web account pool routing ("balanced" or "drain").
func (s *Store) SetStrategy(strategy string) string {
	norm := WebStrategyBalanced
	if strings.EqualFold(strings.TrimSpace(strategy), WebStrategyDrain) {
		norm = WebStrategyDrain
	}
	_ = s.UpdateState(func(st *WebState) {
		st.Strategy = norm
	})
	return norm
}

// NormalizePolicy validates and normalizes a Gemini Web auto-delegation policy.
func NormalizePolicy(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "balanced", "default", "auto":
		return PolicyBalanced, true
	case "aggressive", "max", "drain-web":
		return PolicyAggressive, true
	case "quota-guard", "guard", "fallback", "low-quota":
		return PolicyQuotaGuard, true
	case "manual", "off", "explicit":
		return PolicyManual, true
	default:
		return "", false
	}
}

// EffectivePolicy returns the active auto-delegation policy (defaults to PolicyBalanced).
func EffectivePolicy(st *WebState) string {
	if st == nil {
		return DefaultWebPolicy
	}
	if p, ok := NormalizePolicy(st.Policy); ok && st.Policy != "" {
		return p
	}
	return DefaultWebPolicy
}

// SetPolicy persists the chosen auto-delegation policy.
func (s *Store) SetPolicy(raw string) (string, bool) {
	norm, ok := NormalizePolicy(raw)
	if !ok {
		return "", false
	}
	_ = s.UpdateState(func(st *WebState) {
		st.Policy = norm
	})
	return norm, true
}

// SummarizePool computes aggregate remaining capacity across all discovered Gemini Web accounts.
func SummarizePool(accounts []*WebQuota, now float64) PoolSummary {
	sum := PoolSummary{TotalAccounts: len(accounts)}
	for _, a := range accounts {
		if a == nil {
			continue
		}
		if a.IsPaidPlan() {
			sum.PaidAccounts++
		}
		ok, why := a.Available(now)
		if ok {
			sum.ReadyAccounts++
		} else if why == "cooling" || why == "limited" {
			sum.CoolingCount++
		}
		if a.H5Rem != nil || a.D7Rem != nil {
			sum.KnownCount++
			if a.H5Rem != nil {
				sum.H5Sum += *a.H5Rem
			}
			if a.D7Rem != nil {
				sum.D7Sum += *a.D7Rem
			}
		}
		if a.At > 0 && (sum.OldestAt == 0 || a.At < sum.OldestAt) {
			sum.OldestAt = a.At
		}
	}
	return sum
}

// PickBestAccountFrom chooses the best available Gemini Web account for a task.
// Supports explicit account match, drain (stick to activeAccount until unavailable), or balanced (highest remaining Pro/Ultra quota).
func PickBestAccountFrom(accounts []*WebQuota, activeAccount, strategy string, now float64) *WebQuota {
	if len(accounts) == 0 {
		return nil
	}
	if strings.EqualFold(strategy, WebStrategyDrain) && activeAccount != "" {
		for _, a := range accounts {
			if a != nil && strings.EqualFold(a.Account, activeAccount) {
				if ok, _ := a.Available(now); ok {
					return cloneWebQuota(a)
				}
			}
		}
	}
	var best *WebQuota
	bestScore := -2.0
	for _, a := range accounts {
		if a == nil {
			continue
		}
		sc := a.EffectiveScore(now)
		if sc > bestScore {
			bestScore = sc
			best = a
		}
	}
	if best == nil || bestScore < 0 {
		return nil
	}
	return cloneWebQuota(best)
}

// PickAccountForDispatch selects an account for a new unpinned request.
// Under "drain" strategy it sticks to the preferred active account until exhausted.
// Under "balanced" strategy (default), when multiple top-tier accounts are ready with healthy
// scores (within 25 points of the highest score), it round-robins across them using a tiny
// cross-process counter in StateDir so parallel `agy-pro web ask` scripts spread load across
// all Pro/Ultra accounts instead of piling onto a single slot.
func (s *Store) PickAccountForDispatch(accounts []*WebQuota, activeAccount, strategy string, now float64) *WebQuota {
	if len(accounts) == 0 {
		return nil
	}
	if strings.EqualFold(strategy, WebStrategyDrain) {
		return PickBestAccountFrom(accounts, activeAccount, strategy, now)
	}
	bestScore := -2.0
	type scored struct {
		q     *WebQuota
		score float64
	}
	var ready []scored
	for _, a := range accounts {
		if a == nil {
			continue
		}
		sc := a.EffectiveScore(now)
		if sc < 0 {
			continue
		}
		if sc > bestScore {
			bestScore = sc
		}
		ready = append(ready, scored{q: a, score: sc})
	}
	if len(ready) == 0 {
		return nil
	}
	var eligible []*WebQuota
	for _, r := range ready {
		if bestScore-r.score <= 25.0 {
			eligible = append(eligible, r.q)
		}
	}
	if len(eligible) <= 1 || s == nil {
		return PickBestAccountFrom(accounts, activeAccount, strategy, now)
	}
	idx := s.nextDispatchSlot(len(eligible))
	return cloneWebQuota(eligible[idx])
}

func (s *Store) nextDispatchSlot(n int) int {
	if n <= 1 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := filepath.Join(s.StateDir, "web-dispatch-rr")
	var cur int
	if raw, err := os.ReadFile(p); err == nil {
		if v, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && v >= 0 {
			cur = v
		}
	}
	slot := cur % n
	_ = os.MkdirAll(s.StateDir, 0o700)
	_ = vault.AtomicWriteFile(p, []byte(strconv.Itoa(cur+1)+"\n"), 0o600)
	return slot
}

// PickNextFallbackAccount picks the best available account excluding `excludeKey`.
func PickNextFallbackAccount(accounts []*WebQuota, excludeEmail string, excludeAuthUser int, now float64) *WebQuota {
	var best *WebQuota
	bestScore := -1.0
	for _, a := range accounts {
		if a == nil {
			continue
		}
		if (excludeEmail != "" && strings.EqualFold(a.Account, excludeEmail)) ||
			(excludeEmail == "" && a.AuthUser == excludeAuthUser) {
			continue
		}
		sc := a.EffectiveScore(now)
		if sc > bestScore {
			bestScore = sc
			best = a
		}
	}
	return cloneWebQuota(best)
}

func accountKey(q *WebQuota) string {
	if q == nil {
		return ""
	}
	if em := strings.ToLower(strings.TrimSpace(q.Account)); em != "" {
		return em
	}
	return "u:" + string(rune('0'+q.AuthUser))
}

func upsertAccountLocked(st *WebState, cp *WebQuota) {
	key := accountKey(cp)
	for i, existing := range st.Accounts {
		if existing != nil && (accountKey(existing) == key || (cp.Account == "" && existing.AuthUser == cp.AuthUser)) {
			st.Accounts[i] = cp
			return
		}
	}
	st.Accounts = append(st.Accounts, cp)
	sort.SliceStable(st.Accounts, func(i, j int) bool {
		return st.Accounts[i].AuthUser < st.Accounts[j].AuthUser
	})
}

// UpsertTask inserts or updates a delegated task record by ID.
func (s *Store) UpsertTask(t *DelegateTask) error {
	if t == nil || t.ID == "" {
		return nil
	}
	return s.UpdateState(func(st *WebState) {
		cp := *t
		if len(t.FilesChanged) > 0 {
			cp.FilesChanged = append([]string(nil), t.FilesChanged...)
		}
		if len(t.SavedImages) > 0 {
			cp.SavedImages = append([]string(nil), t.SavedImages...)
		}
		if len(t.SavedVideos) > 0 {
			cp.SavedVideos = append([]string(nil), t.SavedVideos...)
		}
		if len(t.SavedAudio) > 0 {
			cp.SavedAudio = append([]string(nil), t.SavedAudio...)
		}
		if len(t.Sources) > 0 {
			cp.Sources = append([]string(nil), t.Sources...)
		}
		if t.Report != nil {
			rcp := *t.Report
			if len(t.Report.FilesChanged) > 0 {
				rcp.FilesChanged = append([]string(nil), t.Report.FilesChanged...)
			}
			if len(t.Report.Warnings) > 0 {
				rcp.Warnings = append([]string(nil), t.Report.Warnings...)
			}
			cp.Report = &rcp
		}
		for i, existing := range st.Tasks {
			if existing != nil && existing.ID == cp.ID {
				st.Tasks[i] = &cp
				return
			}
		}
		st.Tasks = append(st.Tasks, &cp)
	})
}

// FindTask looks up a task by exact ID or unambiguous prefix.
func (s *Store) FindTask(idOrPrefix string) *DelegateTask {
	q := strings.TrimSpace(idOrPrefix)
	if q == "" {
		return nil
	}
	st := s.LoadState()
	var matched *DelegateTask
	for i := len(st.Tasks) - 1; i >= 0; i-- {
		t := st.Tasks[i]
		if t == nil {
			continue
		}
		if t.ID == q {
			return t
		}
		if strings.HasPrefix(t.ID, q) {
			if matched != nil {
				return nil
			}
			matched = t
		}
	}
	return matched
}

// AppendAudit records a sandboxed tool execution entry into persistent history.
func (s *Store) AppendAudit(entry AuditEntry) {
	_ = s.UpdateState(func(st *WebState) {
		st.Audit = append(st.Audit, entry)
	})
}

// WriteGatewayInfo atomically persists live gateway discovery metadata (0600).
func (s *Store) WriteGatewayInfo(info *GatewayInfo) error {
	if info == nil {
		return nil
	}
	if err := os.MkdirAll(s.StateDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return vault.AtomicWriteFile(s.GatewayPath(), append(raw, '\n'), 0o600)
}

// ClearGatewayInfo removes web-gateway.json only if it belongs to expectedPID (or always when expectedPID <= 0).
func (s *Store) ClearGatewayInfo(expectedPID int) {
	p := s.GatewayPath()
	if expectedPID > 0 {
		raw, err := os.ReadFile(p)
		if err != nil {
			return
		}
		var cur GatewayInfo
		if json.Unmarshal(raw, &cur) == nil && cur.PID != expectedPID {
			return
		}
	}
	_ = os.Remove(p)
}

// LoadLiveGateway reads <StateDir>/web-gateway.json and verifies the owning PID is still alive.
func (s *Store) LoadLiveGateway() (*GatewayInfo, error) {
	p := s.GatewayPath()
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var info GatewayInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	if info.PID <= 0 || !isPIDAlive(info.PID) {
		_ = os.Remove(p)
		return nil, nil
	}
	return &info, nil
}

// WriteBrowserProcess records a Chrome/Chromium process spawned directly by agy-pro.
func (s *Store) WriteBrowserProcess(bp *BrowserProcessInfo) error {
	if bp == nil {
		return nil
	}
	if err := os.MkdirAll(s.StateDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(bp, "", "  ")
	if err != nil {
		return err
	}
	return vault.AtomicWriteFile(s.BrowserPath(), append(raw, '\n'), 0o600)
}

// LoadOwnedBrowser returns metadata for a live Chrome/Chromium process spawned by agy-pro (or nil if stopped).
func (s *Store) LoadOwnedBrowser() *BrowserProcessInfo {
	raw, err := os.ReadFile(s.BrowserPath())
	if err != nil {
		return nil
	}
	var bp BrowserProcessInfo
	if json.Unmarshal(raw, &bp) != nil {
		return nil
	}
	if bp.PID <= 0 || !isPIDAlive(bp.PID) {
		_ = os.Remove(s.BrowserPath())
		return nil
	}
	return &bp
}

// StopOwnedBrowser gracefully stops ONLY the Chrome process tracked in web-browser.json (spawned by agy-pro).
func (s *Store) StopOwnedBrowser() bool {
	bp := s.LoadOwnedBrowser()
	if bp == nil {
		return false
	}
	terminateOwnedPID(bp.PID)
	_ = os.Remove(s.BrowserPath())
	return true
}

// DefaultBrowserIdleTimeout is how long an agy-pro-owned headless Chrome stays warm before auto-sleeping
// to reclaim RAM (~1.4 GB). Override with AGY_PRO_WEB_IDLE_MIN (0 disables auto-sleep).
const DefaultBrowserIdleTimeout = 15 * time.Minute

// BrowserIdleTimeout returns the effective idle sleep duration for owned headless Chrome.
func BrowserIdleTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("AGY_PRO_WEB_IDLE_MIN"))
	if raw == "" {
		return DefaultBrowserIdleTimeout
	}
	mins, err := strconv.Atoi(raw)
	if err != nil {
		return DefaultBrowserIdleTimeout
	}
	if mins <= 0 {
		return 0
	}
	return time.Duration(mins) * time.Minute
}

// TouchBrowserActivity updates LastActiveAt on web-browser.json so active sessions stay warm.
func (s *Store) TouchBrowserActivity() {
	bp := s.LoadOwnedBrowser()
	if bp == nil {
		return
	}
	bp.LastActiveAt = nowUnix()
	_ = s.WriteBrowserProcess(bp)
}

// SweepIdleBrowser stops the owned headless Chrome if it has been idle for at least idleTimeout
// and no delegated Gemini Web task is currently running. Never stops visible login windows.
func (s *Store) SweepIdleBrowser(idleTimeout time.Duration) bool {
	if idleTimeout <= 0 {
		return false
	}
	bp := s.LoadOwnedBrowser()
	if bp == nil || !bp.Headless {
		return false
	}
	now := nowUnix()
	last := bp.LastActiveAt
	if last <= 0 {
		last = bp.StartedAt
	}
	if last <= 0 || now-last < idleTimeout.Seconds() {
		return false
	}
	// Never stop Chrome while a task is actively running (recent <30m).
	st := s.LoadState()
	for _, t := range st.Tasks {
		if t != nil && t.Status == TaskRunning && now-t.UpdatedAt < 1800 {
			return false
		}
	}
	return s.StopOwnedBrowser()
}
