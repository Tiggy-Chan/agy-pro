package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/runner"
	"github.com/Tiggy-Chan/agy-pro/internal/seamless"
	"github.com/Tiggy-Chan/agy-pro/internal/usage"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const (
	liveStateFileName = "desktop-live.json"
	liveLockFileName  = "desktop-live.lock"
)

// ErrNoManagedSession is returned when no `agy-pro app` supervisor is running.
var ErrNoManagedSession = errors.New("no running `agy-pro app` managed Desktop session found")

var loopbackHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
	},
}

// SwitchEvent records a single automatic or manual Desktop App account hot-swap.
type SwitchEvent struct {
	At     float64 `json:"at"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Reason string  `json:"reason"`
}

// LiveState is persisted to <StateDir>/desktop-live.json (0o600) while `agy-pro app`
// supervises an Antigravity Desktop App instance behind the seamless 429 hot-swap proxy.
type LiveState struct {
	PID              int           `json:"pid"`
	AppPID           int           `json:"app_pid"`
	AppBin           string        `json:"app_bin"`
	ProxyAddr        string        `json:"proxy_addr"`
	ControlURL       string        `json:"control_url"`
	ControlToken     string        `json:"control_token,omitempty"`
	ActiveEmail      string        `json:"active_email"`
	PinnedEmail      string        `json:"pinned_email,omitempty"`
	Locked           bool          `json:"locked,omitempty"`
	FailoverCount    int           `json:"failover_count"`
	LastSwitchAt     float64       `json:"last_switch_at,omitempty"`
	LastSwitchReason string        `json:"last_switch_reason,omitempty"`
	History          []SwitchEvent `json:"history,omitempty"`
	StartedAt        float64       `json:"started_at"`
}

// PublicCopy returns a copy with ControlToken cleared, safe for display/MCP/JSON output.
func (s *LiveState) PublicCopy() *LiveState {
	if s == nil {
		return nil
	}
	cp := *s
	cp.ControlToken = ""
	if len(s.History) > 0 {
		cp.History = append([]SwitchEvent(nil), s.History...)
	}
	return &cp
}

func LiveStatePath(stateDir string) string {
	if stateDir == "" {
		stateDir = vault.DefaultStateDir()
	}
	return filepath.Join(stateDir, liveStateFileName)
}

// LoadLiveState reads <StateDir>/desktop-live.json and verifies the supervisor PID is still alive.
// Returns (nil, nil) if no managed desktop session is running.
func LoadLiveState(stateDir string) (*LiveState, error) {
	p := LiveStatePath(stateDir)
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var st LiveState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	if st.PID <= 0 || !isPIDAlive(st.PID) {
		_ = os.Remove(p)
		return nil, nil
	}
	return &st, nil
}

// RequestLiveSwitch asks a running `agy-pro app` supervisor to hot-swap and lock the Desktop App
// to targetEmail immediately via its authenticated loopback control API.
func RequestLiveSwitch(ctx context.Context, stateDir, targetEmail, reason string) (*LiveState, error) {
	return requestLiveControl(ctx, stateDir, map[string]any{
		"email":  targetEmail,
		"reason": reason,
	})
}

// RequestLiveNext asks a running `agy-pro app` supervisor to hot-swap the Desktop App to the next
// eligible account (or a matched keyword) for the specified model pool.
func RequestLiveNext(ctx context.Context, stateDir, targetKeyword string, pool router.Pool, reason string) (*LiveState, error) {
	return requestLiveControl(ctx, stateDir, map[string]any{
		"target": targetKeyword,
		"pool":   string(pool),
		"reason": reason,
	})
}

// RequestLiveUnpin releases any manual account lock on a running `agy-pro app` supervisor.
func RequestLiveUnpin(ctx context.Context, stateDir string) (*LiveState, error) {
	return requestLiveControl(ctx, stateDir, map[string]any{
		"unpin": true,
	})
}

func requestLiveControl(ctx context.Context, stateDir string, payload map[string]any) (*LiveState, error) {
	st, err := LoadLiveState(stateDir)
	if err != nil {
		return nil, err
	}
	if st == nil || st.ControlURL == "" || st.ControlToken == "" {
		return nil, ErrNoManagedSession
	}
	body, _ := json.Marshal(payload)
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(st.ControlURL, "/")+"/switch", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+st.ControlToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := loopbackHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("contact agy-pro app control server: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("desktop hot-swap failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var updated LiveState
	if err := json.Unmarshal(raw, &updated); err != nil {
		return nil, err
	}
	return updated.PublicCopy(), nil
}

// QueryLiveStatus polls the running `agy-pro app` control server for freshest status.
func QueryLiveStatus(ctx context.Context, stateDir string) (*LiveState, error) {
	st, err := LoadLiveState(stateDir)
	if err != nil || st == nil {
		return st, err
	}
	if st.ControlURL == "" || st.ControlToken == "" {
		return st.PublicCopy(), nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(st.ControlURL, "/")+"/status", nil)
	if err != nil {
		return st.PublicCopy(), nil
	}
	req.Header.Set("Authorization", "Bearer "+st.ControlToken)
	resp, err := loopbackHTTPClient.Do(req)
	if err != nil {
		return st.PublicCopy(), nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return st.PublicCopy(), nil
	}
	var live LiveState
	if json.Unmarshal(raw, &live) == nil {
		return live.PublicCopy(), nil
	}
	return st.PublicCopy(), nil
}

// ControlServer exposes authenticated loopback GET /status and POST /switch for a live Desktop session.
type ControlServer struct {
	statePath string
	token     string
	provider  *seamless.VaultTokenProvider
	ln        net.Listener
	srv       *http.Server

	mu    sync.Mutex
	state LiveState
}

func StartControlServer(
	stateDir string,
	provider *seamless.VaultTokenProvider,
	initial LiveState,
) (*ControlServer, error) {
	var tokBytes [32]byte
	if _, err := rand.Read(tokBytes[:]); err != nil {
		return nil, err
	}
	tok := hex.EncodeToString(tokBytes[:])

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	initial.ControlURL = "http://" + ln.Addr().String()
	initial.ControlToken = tok

	cs := &ControlServer{
		statePath: LiveStatePath(stateDir),
		token:     tok,
		provider:  provider,
		ln:        ln,
		state:     initial,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/status", cs.handleStatus)
	mux.HandleFunc("/switch", cs.handleSwitch)
	cs.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}

	if err := cs.persistLocked(); err != nil {
		_ = ln.Close()
		return nil, err
	}
	go func() { _ = cs.srv.Serve(ln) }()
	return cs, nil
}

func (cs *ControlServer) URL() string {
	return "http://" + cs.ln.Addr().String()
}

func (cs *ControlServer) Token() string {
	return cs.token
}

func (cs *ControlServer) syncProviderLocked() {
	if cs.provider == nil {
		return
	}
	if cur := cs.provider.CurrentEmail(); cur != "" {
		cs.state.ActiveEmail = cur
	}
	pinned, locked := cs.provider.PinnedEmail()
	cs.state.PinnedEmail = pinned
	cs.state.Locked = locked
}

func (cs *ControlServer) RecordSwitch(oldEmail, newEmail, reason string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	now := float64(time.Now().UnixNano()) / 1e9
	cs.state.ActiveEmail = newEmail
	cs.syncProviderLocked()
	cs.state.FailoverCount++
	cs.state.LastSwitchAt = now
	cs.state.LastSwitchReason = reason
	cs.state.History = append(cs.state.History, SwitchEvent{
		At:     now,
		From:   oldEmail,
		To:     newEmail,
		Reason: reason,
	})
	if len(cs.state.History) > 20 {
		cs.state.History = cs.state.History[len(cs.state.History)-20:]
	}
	_ = cs.persistLocked()
}

func (cs *ControlServer) SetAppPID(pid int) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.state.AppPID = pid
	_ = cs.persistLocked()
}

func (cs *ControlServer) Snapshot() *LiveState {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.syncProviderLocked()
	return cs.state.PublicCopy()
}

func (cs *ControlServer) persistLocked() error {
	raw, err := json.MarshalIndent(&cs.state, "", "  ")
	if err != nil {
		return err
	}
	return vault.AtomicWriteFile(cs.statePath, raw, 0o600)
}

func (cs *ControlServer) authorize(r *http.Request) bool {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		return false
	}
	got := auth[len(prefix):]
	return subtle.ConstantTimeCompare([]byte(got), []byte(cs.token)) == 1
}

func (cs *ControlServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !cs.authorize(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(cs.Snapshot())
}

func (cs *ControlServer) handleSwitch(w http.ResponseWriter, r *http.Request) {
	if !cs.authorize(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Email  string `json:"email"`
		Target string `json:"target"`
		Pool   string `json:"pool"`
		Reason string `json:"reason"`
		Unpin  bool   `json:"unpin"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if cs.provider == nil {
		http.Error(w, "token provider unavailable", http.StatusServiceUnavailable)
		return
	}
	if req.Unpin {
		cs.provider.Unpin()
		cs.mu.Lock()
		cs.syncProviderLocked()
		_ = cs.persistLocked()
		snap := cs.state.PublicCopy()
		cs.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "manual hot-swap"
	}
	target := strings.TrimSpace(req.Email)
	if target == "" {
		target = strings.TrimSpace(req.Target)
	}
	if _, _, _, err := cs.provider.SwitchNext(target, router.Pool(strings.ToLower(strings.TrimSpace(req.Pool))), reason); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cs.mu.Lock()
	cs.syncProviderLocked()
	_ = cs.persistLocked()
	snap := cs.state.PublicCopy()
	cs.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snap)
}

func (cs *ControlServer) Close() {
	if cs == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = cs.srv.Shutdown(ctx)
	_ = cs.srv.Close()
	// Remove desktop-live.json only if this supervisor still owns it (prevents --restart clobber).
	if raw, err := os.ReadFile(cs.statePath); err == nil {
		var disk LiveState
		if json.Unmarshal(raw, &disk) == nil && disk.PID == cs.state.PID && disk.ControlToken == cs.token {
			_ = os.Remove(cs.statePath)
		}
	}
}

// WaitSupervisorExit waits for an existing `agy-pro app` supervisor PID (if any) to exit cleanly.
func WaitSupervisorExit(stateDir string, timeout time.Duration) {
	st, _ := LoadLiveState(stateDir)
	if st == nil || st.PID <= 0 || st.PID == os.Getpid() {
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isPIDAlive(st.PID) {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// LaunchOptions configures supervising Antigravity Desktop App behind agy-pro's seamless proxy.
type LaunchOptions struct {
	Vault        *vault.Vault
	AgyBin       string
	AppBin       string
	InitialEmail string
	ReservePct   float64
	AutoSwitch   bool
	Notify       bool
	ExtraArgs    []string
	OnSwitch     func(oldEmail, newEmail, reason string)
}

// LaunchDesktop supervises Antigravity Desktop App behind an ephemeral loopback seamless proxy
// + authenticated control API until the Desktop App exits or ctx is cancelled.
func LaunchDesktop(ctx context.Context, opts LaunchOptions) (int, error) {
	if opts.Vault == nil {
		return 1, errors.New("vault required")
	}
	appBin := opts.AppBin
	if appBin == "" {
		appBin = FindDesktopBinary()
	}
	if appBin == "" {
		return 1, errors.New("Antigravity Desktop App not found (set AGY_PRO_DESKTOP_BIN to its path)")
	}

	if err := os.MkdirAll(opts.Vault.StateDir, 0o700); err != nil {
		return 1, err
	}
	lockPath := filepath.Join(opts.Vault.StateDir, liveLockFileName)
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 1, fmt.Errorf("open desktop lock: %w", err)
	}
	if err := vault.TryLockFileExclusive(lockFile); err != nil {
		_ = lockFile.Close()
		return 1, errors.New("another `agy-pro app` supervisor is already running")
	}
	defer func() {
		_ = vault.UnlockFile(lockFile)
		_ = lockFile.Close()
	}()

	notifier := runner.NewNotifier(opts.Notify, runner.DefaultNotifyMinDuration)
	var ctrlPtr atomic.Pointer[ControlServer]

	prov := seamless.NewVaultTokenProvider(
		opts.Vault,
		opts.AgyBin,
		opts.InitialEmail,
		opts.ReservePct,
		opts.AutoSwitch,
		func(oldEmail, newEmail, reason string) {
			if c := ctrlPtr.Load(); c != nil {
				c.RecordSwitch(oldEmail, newEmail, reason)
			}
			if reason != "manual-slash-next" && !strings.HasPrefix(reason, "mcp ") {
				notifier.NotifyFailover(oldEmail, newEmail, "Antigravity Desktop")
			}
			if opts.OnSwitch != nil {
				opts.OnSwitch(oldEmail, newEmail, reason)
			}
		},
	)

	logPath := filepath.Join(opts.Vault.LogsDir, fmt.Sprintf("desktop-seamless-%d.log", time.Now().Unix()))
	stateDir := opts.Vault.StateDir
	proxy, err := seamless.Start(seamless.Options{
		Provider: prov,
		LogPath:  logPath,
		TempDir:  stateDir,
		OnDispatch: func(email, pool, model string) {
			usage.AppendDispatchEvent(stateDir, usage.DispatchEvent{
				Email: email,
				Pool:  pool,
				Model: model,
			})
		},
	})
	if err != nil {
		return 1, fmt.Errorf("start desktop seamless proxy: %w", err)
	}
	defer proxy.Close()

	ctrl, err := StartControlServer(opts.Vault.StateDir, prov, LiveState{
		PID:         os.Getpid(),
		AppBin:      appBin,
		ProxyAddr:   proxy.Addr(),
		ActiveEmail: opts.InitialEmail,
		StartedAt:   float64(time.Now().UnixNano()) / 1e9,
	})
	if err != nil {
		return 1, fmt.Errorf("start desktop control server: %w", err)
	}
	ctrlPtr.Store(ctrl)
	defer ctrl.Close()

	cmd := exec.CommandContext(ctx, appBin, opts.ExtraArgs...)
	cmd.Env = proxy.ChildEnv(os.Environ())
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error {
		return cancelDesktopProcess(cmd.Process)
	}
	cmd.WaitDelay = 5 * time.Second

	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("launch Antigravity Desktop (%s): %w", appBin, err)
	}
	ctrl.SetAppPID(cmd.Process.Pid)

	waitErr := cmd.Wait()
	if waitErr != nil {
		if ctx.Err() != nil {
			return 0, nil
		}
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			return ee.ExitCode(), nil
		}
		return 1, waitErr
	}
	return 0, nil
}
