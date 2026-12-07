package colab

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

var (
	ErrTooManyAssignments = errors.New("too many active Colab runtimes (HTTP 412); stop an existing runtime first")
	ErrUnauthorized       = errors.New("Colab authentication rejected (HTTP 401/403)")

	// DefaultAssignAttemptTimeout bounds each POST /tun/m/assign attempt so busy GPU pools
	// fail fast and reconcile/fallback instead of stalling for 2+ minutes.
	DefaultAssignAttemptTimeout = 40 * time.Second

	// DefaultProbeMaxWorkers caps concurrent multi-account Colab probes to avoid burst patterns.
	DefaultProbeMaxWorkers = 2

	// ProbeJitterMax adds mild randomized spacing between multi-account Colab probes (0 disables in tests).
	ProbeJitterMax = 450 * time.Millisecond
)

// AssignOptions tunes retries, per-attempt deadlines, and live progress reporting for allocation.
type AssignOptions struct {
	MaxAttempts    int
	AttemptTimeout time.Duration
	RetryBackoff   time.Duration
	OnStatus       func(msg string)
}

func resolveAssignAttemptTimeout(override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	for _, key := range []string{"AGY_PRO_COLAB_ASSIGN_TIMEOUT", "COLAB_CLI_REQUEST_TIMEOUT"} {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			continue
		}
		if d, err := time.ParseDuration(raw); err == nil && d >= 5*time.Second {
			return d
		}
		if sec, err := strconv.ParseFloat(raw, 64); err == nil && sec >= 5 {
			return time.Duration(sec * float64(time.Second))
		}
	}
	return DefaultAssignAttemptTimeout
}

// APIError captures a structured HTTP error from the Colab backend.
type APIError struct {
	Method     string
	URL        string
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	snippet := strings.TrimSpace(e.Body)
	if len(snippet) > 220 {
		snippet = snippet[:220] + "..."
	}
	if snippet == "" {
		return fmt.Sprintf("Colab %s %s failed (HTTP %d)", e.Method, e.URL, e.StatusCode)
	}
	return fmt.Sprintf("Colab %s %s failed (HTTP %d): %s", e.Method, e.URL, e.StatusCode, snippet)
}

// TokenProvider returns a fresh OAuth access token for a vault account email.
type TokenProvider func(ctx context.Context, email string, forceRefresh bool) (string, error)

// VaultTokenProvider reuses agy-pro's existing per-account OAuth tokens without
// requiring a separate Google Colab login, silently refreshing expired tokens via
// detached `agy --print /usage` in the account's isolated home directory.
type VaultTokenProvider struct {
	vault  *vault.Vault
	agyBin string

	mu            sync.Mutex
	lastRefreshAt map[string]time.Time
}

func NewVaultTokenProvider(v *vault.Vault, agyBin string) *VaultTokenProvider {
	if agyBin == "" {
		agyBin = vault.FindAgyBinary()
	}
	return &VaultTokenProvider{
		vault:         v,
		agyBin:        agyBin,
		lastRefreshAt: map[string]time.Time{},
	}
}

func (p *VaultTokenProvider) Token(ctx context.Context, email string, forceRefresh bool) (string, error) {
	accts := p.vault.ListAccounts()
	acct := accts[strings.ToLower(strings.TrimSpace(email))]
	if acct == nil {
		return "", fmt.Errorf("account %q not found in vault", email)
	}
	now := float64(time.Now().UnixNano()) / 1e9
	if !forceRefresh {
		if tok, exp := readBestVaultToken(acct); tok != "" && (exp == 0 || exp > now+45) {
			return tok, nil
		}
	}

	p.mu.Lock()
	if time.Since(p.lastRefreshAt[acct.Email]) < 15*time.Second {
		p.mu.Unlock()
		if tok, _ := readBestVaultToken(acct); tok != "" {
			return tok, nil
		}
		return "", errors.New("token refresh throttled")
	}
	p.lastRefreshAt[acct.Email] = time.Now()
	p.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return "", err
	}
	_ = quota.ProbeAccountCLI(acct, p.agyBin, 25*time.Second)
	tok, _ := readBestVaultToken(acct)
	if tok == "" {
		return "", fmt.Errorf("no valid access token for %s; re-login with `agy-pro auth login`", acct.Email)
	}
	return tok, nil
}

func readBestVaultToken(acct *vault.Account) (string, float64) {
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

// Client talks directly to Google Colab's official tunnel backend (/tun/m/...),
// Jupyter Kernel API, Jupyter Contents API, and /colab/ssh WebSocket endpoint.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
}

func colabProxyFunc(req *http.Request) (*url.URL, error) {
	// Never route Colab traffic through a parent agy-pro --seamless loopback proxy;
	// restore the user's original upstream proxy when running inside an agy-pro session.
	activeSeamless := strings.TrimSpace(os.Getenv(vault.SeamlessActiveProxyEnv))
	pURL, err := http.ProxyFromEnvironment(req)
	if err != nil {
		return nil, err
	}
	if activeSeamless != "" && pURL != nil && strings.TrimSpace(pURL.String()) == activeSeamless {
		if orig := strings.TrimSpace(os.Getenv(vault.SeamlessOrigProxyEnv)); orig != "" {
			return url.Parse(orig)
		}
		return nil, nil
	}
	return pURL, nil
}

func NewClient() *Client {
	// Build a fresh HTTP/1.1 Transport (do NOT clone http.DefaultTransport, which
	// already carries pre-wired h2 ALPN hooks): Google Colab's /tun/m/assign POST
	// stalls on reused Go HTTP/2 streams, whereas official google-colab-cli uses HTTP/1.1.
	tr := &http.Transport{
		Proxy: colabProxyFunc,
		DialContext: (&net.Dialer{
			Timeout:   20 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     false,
		TLSClientConfig:       &tls.Config{NextProtos: []string{"http/1.1"}},
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	return &Client{
		BaseURL:    DefaultColabDomain,
		HTTPClient: &http.Client{Transport: tr},
	}
}

// StripXSSI removes Google's anti-XSSI prefix (`)]}'\n` or `)]}'\r\n`) from JSON bodies.
func StripXSSI(raw []byte) []byte {
	b := bytes.TrimSpace(raw)
	if bytes.HasPrefix(b, []byte(XSSIPrefix)) {
		b = b[len(XSSIPrefix):]
		b = bytes.TrimLeft(b, "\r\n")
	}
	return b
}

// UUIDToNBH converts a standard UUID into Google Colab's 44-char web-safe notebook hash.
func UUIDToNBH(id uuid.UUID) string {
	s := strings.ReplaceAll(id.String(), "-", "_")
	if len(s) < 44 {
		s += strings.Repeat(".", 44-len(s))
	}
	return s
}

// WebURL builds the official Colab browser attach URL for an existing VM endpoint.
func (c *Client) WebURL(endpoint string) string {
	host := strings.TrimRight(c.BaseURL, "/")
	if host == "" {
		host = DefaultColabDomain
	}
	backendPath := fmt.Sprintf("%s/%s", TunnelPrefix, endpoint)
	return fmt.Sprintf(
		"%s/notebooks/empty.ipynb?dbu=%s#datalabBackendUrl=%s%s",
		host,
		url.QueryEscape(backendPath),
		host,
		backendPath,
	)
}

func (c *Client) doTunnelJSON(
	ctx context.Context,
	method string,
	path string,
	query url.Values,
	token string,
	extraHeaders map[string]string,
	dst any,
) error {
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = DefaultColabDomain
	}
	q := url.Values{}
	for k, vals := range query {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	q.Set("authuser", "0")
	fullURL := base + path + "?" + q.Encode()

	maxAttempts := 1
	if strings.EqualFold(method, http.MethodGet) {
		maxAttempts = 3
	}
	var resp *http.Response
	var raw []byte
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 600 * time.Millisecond):
			}
		}
		var bodyReader io.Reader
		if strings.EqualFold(method, http.MethodPost) {
			// Google edges reject body-less POSTs with 411 Length Required.
			bodyReader = strings.NewReader("{}")
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Colab-Client-Agent", ClientAgentValue)
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}

		resp, err = c.HTTPClient.Do(req)
		if err != nil {
			if attempt < maxAttempts-1 && ctx.Err() == nil {
				continue
			}
			return err
		}
		raw, err = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if err != nil {
			if attempt < maxAttempts-1 && ctx.Err() == nil {
				continue
			}
			return err
		}
		break
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{
			Method:     method,
			URL:        path,
			StatusCode: resp.StatusCode,
			Body:       string(StripXSSI(raw)),
		}
		if resp.StatusCode == http.StatusPreconditionFailed {
			return fmt.Errorf("%w (%s)", ErrTooManyAssignments, apiErr.Error())
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("%w: %s", ErrUnauthorized, apiErr.Error())
		}
		if (resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout) && strings.Contains(path, "/assign") {
			return fmt.Errorf("%w (hint: GPU capacity may be temporarily busy, or open https://colab.research.google.com/ once in a browser to accept Colab Terms of Service on a first-time account)", apiErr)
		}
		return apiErr
	}

	if dst == nil {
		return nil
	}
	clean := StripXSSI(raw)
	if len(clean) == 0 {
		return nil
	}
	if err := json.Unmarshal(clean, dst); err != nil {
		return fmt.Errorf("decode Colab response from %s: %w", path, err)
	}
	return nil
}

// GetCCUInfo fetches compute unit balance, burn rate, active count, and eligible accelerators.
func (c *Client) GetCCUInfo(ctx context.Context, token string) (*CCUInfo, error) {
	var info CCUInfo
	if err := c.doTunnelJSON(ctx, http.MethodGet, TunnelPrefix+"/ccu-info", nil, token, nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ListAssignments returns all active Colab VM assignments for the token's account.
func (c *Client) ListAssignments(ctx context.Context, token string) ([]Assignment, error) {
	var resp struct {
		Assignments []Assignment `json:"assignments"`
	}
	if err := c.doTunnelJSON(ctx, http.MethodGet, TunnelPrefix+"/assignments", nil, token, nil, &resp); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for i := range resp.Assignments {
		if sec := resp.Assignments[i].Proxy.TokenExpiresInSeconds; sec > 0 {
			resp.Assignments[i].Proxy.ExpiresAt = now.Add(time.Duration(sec) * time.Second)
		}
	}
	return resp.Assignments, nil
}

// Assign allocates a new Colab VM via Google's 2-step XSRF tunnel handshake using default options.
func (c *Client) Assign(
	ctx context.Context,
	token string,
	variant Variant,
	accelerator string,
	shape Shape,
) (*Assignment, error) {
	return c.AssignWithOptions(ctx, token, variant, accelerator, shape, AssignOptions{})
}

// AssignWithOptions allocates a new Colab VM via Google's 2-step XSRF tunnel handshake,
// bounding each POST attempt (default 40s) and reconciling via GET before retrying or failing
// so late server allocations are adopted instead of leaked.
func (c *Client) AssignWithOptions(
	ctx context.Context,
	token string,
	variant Variant,
	accelerator string,
	shape Shape,
	opts AssignOptions,
) (*Assignment, error) {
	maxAttempts := opts.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	attemptTimeout := resolveAssignAttemptTimeout(opts.AttemptTimeout)
	backoff := opts.RetryBackoff
	if backoff <= 0 {
		backoff = 3 * time.Second
	}

	nbh := UUIDToNBH(uuid.New())
	q := url.Values{}
	q.Set("nbh", nbh)
	if variant != "" {
		q.Set("variant", string(variant))
	}
	if accelerator != "" {
		q.Set("accelerator", accelerator)
	}
	if shape == ShapeHighRAM {
		q.Set("shape", "hm")
	}

	// Step 1: GET /tun/m/assign -> returns XSRF token (or existing Assignment if already bound).
	// Note: GET returns "variant" as string ("DEFAULT"/"GPU"/"TPU") whereas POST/assignments return int (0/1/2).
	type assignCheckResp struct {
		Token            string           `json:"token"`
		Endpoint         string           `json:"endpoint"`
		Accelerator      string           `json:"accelerator"`
		Variant          json.RawMessage  `json:"variant"`
		RuntimeProxyInfo RuntimeProxyInfo `json:"runtimeProxyInfo"`
	}
	reconcile := func() (*Assignment, string) {
		rCtx, rCancel := context.WithTimeout(ctx, 15*time.Second)
		defer rCancel()
		var check assignCheckResp
		if err := c.doTunnelJSON(rCtx, http.MethodGet, TunnelPrefix+"/assign", q, token, nil, &check); err == nil {
			if check.Endpoint != "" && check.RuntimeProxyInfo.URL != "" {
				acc := check.Accelerator
				if acc == "" {
					acc = accelerator
				}
				return finalizeAssignment(check.Endpoint, acc, parseAssignVariant(check.Variant), shape, check.RuntimeProxyInfo), ""
			}
			return nil, check.Token
		}
		return nil, ""
	}

	var step1 assignCheckResp
	if err := c.doTunnelJSON(ctx, http.MethodGet, TunnelPrefix+"/assign", q, token, nil, &step1); err != nil {
		return nil, err
	}
	if step1.Endpoint != "" && step1.RuntimeProxyInfo.URL != "" {
		acc := step1.Accelerator
		if acc == "" {
			acc = accelerator
		}
		return finalizeAssignment(step1.Endpoint, acc, parseAssignVariant(step1.Variant), shape, step1.RuntimeProxyInfo), nil
	}
	if step1.Token == "" {
		return nil, errors.New("Colab /tun/m/assign did not return an XSRF token")
	}

	// Step 2: POST /tun/m/assign with X-Goog-Colab-Token (bounded per attempt + reconcile on retry/timeout)
	xsrf := step1.Token
	hwLabel := HardwareLabel(accelerator)
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			wait := time.Duration(attempt) * backoff
			if opts.OnStatus != nil {
				opts.OnStatus(fmt.Sprintf("%s %s · %d/%d", hwLabel, shortAssignErr(lastErr), attempt+1, maxAttempts))
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
			if adopted, nextXSRF := reconcile(); adopted != nil {
				return adopted, nil
			} else if nextXSRF != "" {
				xsrf = nextXSRF
			}
		}

		postCtx, postCancel := context.WithTimeout(ctx, attemptTimeout)
		var postResp struct {
			Outcome          int              `json:"outcome"`
			Accelerator      string           `json:"accelerator"`
			Endpoint         string           `json:"endpoint"`
			Variant          json.RawMessage  `json:"variant"`
			RuntimeProxyInfo RuntimeProxyInfo `json:"runtimeProxyInfo"`
		}
		err := c.doTunnelJSON(
			postCtx,
			http.MethodPost,
			TunnelPrefix+"/assign",
			q,
			token,
			map[string]string{"X-Goog-Colab-Token": xsrf},
			&postResp,
		)
		postCancel()
		if err == nil {
			if postResp.Endpoint == "" || postResp.RuntimeProxyInfo.URL == "" {
				if postResp.Outcome != 0 {
					return nil, fmt.Errorf("Colab refused %s allocation (outcome=%d; check quota or accelerator availability)", hwLabel, postResp.Outcome)
				}
				return nil, fmt.Errorf("Colab returned empty runtime endpoint for %s allocation", hwLabel)
			}
			acc := postResp.Accelerator
			if acc == "" {
				acc = accelerator
			}
			return finalizeAssignment(postResp.Endpoint, acc, parseAssignVariant(postResp.Variant), shape, postResp.RuntimeProxyInfo), nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrTooManyAssignments) || errors.Is(err, ErrUnauthorized) {
			return nil, err
		}

		retryable := false
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == 502 || apiErr.StatusCode == 503 || apiErr.StatusCode == 504) {
			retryable = true
		} else if errors.Is(err, context.DeadlineExceeded) || isTransientNetErr(err) {
			retryable = true
		}
		if !retryable {
			return nil, err
		}
	}

	// Final reconcile after the last timed-out/5xx attempt so a late backend allocation is never orphaned!
	var finalAPIErr *APIError
	final5xx := errors.As(lastErr, &finalAPIErr) && (finalAPIErr.StatusCode == 502 || finalAPIErr.StatusCode == 503 || finalAPIErr.StatusCode == 504)
	if ctx.Err() == nil && (final5xx || errors.Is(lastErr, context.DeadlineExceeded) || isTransientNetErr(lastErr)) {
		if adopted, _ := reconcile(); adopted != nil {
			return adopted, nil
		}
	}
	return nil, lastErr
}

func shortAssignErr(err error) string {
	if err == nil {
		return "retrying"
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("HTTP %d", apiErr.StatusCode)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "network retry"
}

func isTransientNetErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "timeout awaiting response headers") ||
		strings.Contains(low, "unexpected eof") ||
		strings.Contains(low, "connection reset") ||
		strings.Contains(low, "broken pipe")
}

func parseAssignVariant(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch strings.ToUpper(strings.TrimSpace(s)) {
		case "GPU":
			return 1
		case "TPU":
			return 2
		}
	}
	return 0
}

func finalizeAssignment(endpoint, accel string, variant int, shape Shape, proxy RuntimeProxyInfo) *Assignment {
	if proxy.TokenExpiresInSeconds > 0 {
		proxy.ExpiresAt = time.Now().UTC().Add(time.Duration(proxy.TokenExpiresInSeconds) * time.Second)
	}
	return &Assignment{
		Endpoint:     endpoint,
		Accelerator:  HardwareLabel(accel),
		Variant:      variant,
		MachineShape: shape,
		Proxy:        proxy,
	}
}

// Unassign terminates and releases a Colab VM via 2-step XSRF handshake.
func (c *Client) Unassign(ctx context.Context, token, endpoint string) error {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return errors.New("endpoint required")
	}
	path := fmt.Sprintf("%s/unassign/%s", TunnelPrefix, url.PathEscape(ep))
	var step1 struct {
		Token string `json:"token"`
	}
	if err := c.doTunnelJSON(ctx, http.MethodGet, path, nil, token, nil, &step1); err != nil {
		return err
	}
	if step1.Token == "" {
		return fmt.Errorf("Colab unassign did not return XSRF token for %s", ep)
	}
	return c.doTunnelJSON(
		ctx,
		http.MethodPost,
		path,
		nil,
		token,
		map[string]string{"X-Goog-Colab-Token": step1.Token},
		nil,
	)
}

// KeepAlive sends a Tunnel Frontend (TFE) HTTP ping to prevent idle VM pruning during long runs.
// Per google-colab-cli v0.6.0, a timeout on this path is expected and treated as success.
func (c *Client) KeepAlive(ctx context.Context, token, endpoint string) error {
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = DefaultColabDomain
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	fullURL := fmt.Sprintf("%s%s/%s/keep-alive/?authuser=0", base, TunnelPrefix, url.PathEscape(endpoint))
	req, err := http.NewRequestWithContext(pingCtx, http.MethodGet, fullURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Colab-Client-Agent", ClientAgentValue)
	req.Header.Set("X-Colab-Tunnel", "Google")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil
		}
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("keep-alive HTTP %d", resp.StatusCode)
	}
	return nil
}

// ProbeAccount queries CCU info and active assignments for a single account,
// automatically retrying once with a forced token refresh on HTTP 401/403.
func (c *Client) ProbeAccount(
	ctx context.Context,
	email string,
	tokFn TokenProvider,
	store *Store,
) *AccountStatus {
	now := float64(time.Now().UnixNano()) / 1e9
	st := &AccountStatus{
		Email:     email,
		FetchedAt: now,
	}

	runWithToken := func(force bool) (*CCUInfo, []Assignment, bool, error) {
		tok, err := tokFn(ctx, email, force)
		if err != nil {
			return nil, nil, false, err
		}
		ccu, err := c.GetCCUInfo(ctx, tok)
		if err != nil {
			return nil, nil, false, err
		}
		assigns, aErr := c.ListAssignments(ctx, tok)
		if aErr != nil {
			if errors.Is(aErr, ErrUnauthorized) {
				return nil, nil, false, aErr
			}
			// Return CCU without pruning local sessions when assignment listing fails transiently
			return ccu, nil, false, nil
		}
		return ccu, assigns, true, nil
	}

	ccu, assigns, listOK, err := runWithToken(false)
	if err != nil && errors.Is(err, ErrUnauthorized) {
		ccu, assigns, listOK, err = runWithToken(true)
	}
	if err != nil {
		st.Error = err.Error()
		return st
	}

	st.CCU = ccu
	st.Assignments = assigns

	if store != nil {
		if listOK {
			store.ReconcileAccount(email, assigns)
		}
		today := time.Now()
		_ = store.UpdateState(func(ps *PersistedState) {
			b := ps.Billing[email]
			if b == nil {
				b = &AccountBilling{}
				ps.Billing[email] = b
			}
			ObserveBalance(b, ccu.CurrentBalance, today)
			st.Expiry = ComputeExpiryInfo(b, ccu.CurrentBalance, today)
			st.Renewal = ComputeRenewalInfo(b, today)
			cp := *st
			ps.Snapshots[email] = &cp
		})
	}
	return st
}

// ActiveWatchEmails returns only the accounts in order that have locally tracked active
// Colab sessions or cached snapshots indicating active burn, ensuring background guards
// make zero network requests when no VMs are running.
func ActiveWatchEmails(store *Store, order []string) []string {
	if store == nil || len(order) == 0 {
		return nil
	}
	activeSet := make(map[string]bool)
	for _, rec := range store.ListSessionsSorted("") {
		if rec != nil && strings.TrimSpace(rec.Email) != "" {
			activeSet[strings.ToLower(strings.TrimSpace(rec.Email))] = true
		}
	}
	ps := store.LoadState()
	for email, snap := range ps.Snapshots {
		if snap != nil && (snap.ActiveCount() > 0 || snap.BurnRate() > 0.001) {
			activeSet[strings.ToLower(strings.TrimSpace(email))] = true
		}
	}
	if len(activeSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(activeSet))
	for _, e := range order {
		if activeSet[strings.ToLower(strings.TrimSpace(e))] {
			out = append(out, e)
		}
	}
	return out
}

// ProbeAll probes all given emails concurrently (bounded by maxWorkers) and invokes onProgress after each.
func (c *Client) ProbeAll(
	ctx context.Context,
	emails []string,
	tokFn TokenProvider,
	store *Store,
	maxWorkers int,
	onProgress func(done, total int, email string, st *AccountStatus),
) map[string]*AccountStatus {
	if maxWorkers <= 0 {
		maxWorkers = DefaultProbeMaxWorkers
	}
	if maxWorkers > len(emails) {
		maxWorkers = len(emails)
	}
	if maxWorkers < 1 {
		return map[string]*AccountStatus{}
	}

	results := make(map[string]*AccountStatus, len(emails))
	jobs := make(chan string, len(emails))
	for _, e := range emails {
		jobs <- e
	}
	close(jobs)

	var started atomic.Int32
	jitterMax := ProbeJitterMax
	var mu sync.Mutex
	doneCount := 0
	var wg sync.WaitGroup
	for w := 0; w < maxWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range jobs {
				if len(emails) > 1 && jitterMax > 0 && started.Add(1) > 1 {
					minDelay := jitterMax / 3
					span := jitterMax - minDelay
					delay := minDelay
					if span > 0 {
						delay += time.Duration(rand.Int64N(int64(span)))
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(delay):
					}
				}
				pCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				res := c.ProbeAccount(pCtx, e, tokFn, store)
				cancel()
				mu.Lock()
				results[e] = res
				doneCount++
				d := doneCount
				mu.Unlock()
				if onProgress != nil {
					onProgress(d, len(emails), e, res)
				}
			}
		}()
	}
	wg.Wait()
	return results
}

// PickAccountForCandidates selects the best paid account supporting the highest-priority
// requested hardware candidate, returning the account email plus eligible filtered candidates.
func PickAccountForCandidates(
	order []string,
	activeEmail string,
	statuses map[string]*AccountStatus,
	candidates []HardwareCandidate,
) (string, []HardwareCandidate, string) {
	if len(candidates) == 0 {
		return "", nil, "no hardware candidates provided"
	}
	for _, cand := range candidates {
		chosen, _ := PickAccountForWork(order, activeEmail, statuses, cand.Label())
		if chosen == "" {
			continue
		}
		st := statuses[chosen]
		filtered := make([]HardwareCandidate, 0, len(candidates))
		for _, c := range candidates {
			if accountEligibleForAccel(st, c.Label()) {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) == 0 {
			filtered = []HardwareCandidate{cand}
		}
		return chosen, filtered, ""
	}
	labels := make([]string, 0, len(candidates))
	for _, c := range candidates {
		labels = append(labels, c.Label())
	}
	return "", nil, fmt.Sprintf("no account with paid CU balance & entitlement for [%s] found (use --account to target a specific account)", strings.Join(labels, ","))
}

func accountEligibleForAccel(st *AccountStatus, accel string) bool {
	if st == nil || st.CCU == nil || st.Error != "" {
		return false
	}
	want := strings.ToUpper(strings.TrimSpace(accel))
	if want == "" || want == "CPU" || want == "NONE" {
		return true
	}
	for _, g := range st.CCU.EligibleGPUs {
		if strings.EqualFold(g, want) {
			return true
		}
	}
	for _, t := range st.CCU.EligibleTPUs {
		if strings.EqualFold(t, want) {
			return true
		}
	}
	return false
}

// PickAccountForWork selects the best account for allocating a Colab runtime without
// ever auto-rotating free 0-CU accounts:
// 1. If explicitEmail is set, returns it directly.
// 2. Otherwise checks activeEmail first if it has CU > 0 (and supports requested GPU if any).
// 3. Otherwise picks the account with the highest CU balance that supports the requested GPU.
func PickAccountForWork(
	order []string,
	activeEmail string,
	statuses map[string]*AccountStatus,
	wantAccel string,
) (string, string) {
	want := strings.ToUpper(strings.TrimSpace(wantAccel))
	if want == "" {
		want = "CPU"
	}
	eligible := func(st *AccountStatus) bool {
		if st == nil || st.CCU == nil || st.Error != "" {
			return false
		}
		if want == "CPU" || want == "NONE" {
			return true
		}
		for _, g := range st.CCU.EligibleGPUs {
			if strings.EqualFold(g, want) {
				return true
			}
		}
		for _, t := range st.CCU.EligibleTPUs {
			if strings.EqualFold(t, want) {
				return true
			}
		}
		return false
	}

	if activeEmail != "" {
		if st := statuses[activeEmail]; eligible(st) && st.CCU.CurrentBalance > 0.05 {
			return activeEmail, ""
		}
	}

	bestEmail := ""
	bestCU := -1.0
	for _, e := range order {
		st := statuses[e]
		if !eligible(st) {
			continue
		}
		if st.CCU.CurrentBalance > 0.05 && st.CCU.CurrentBalance > bestCU {
			bestCU = st.CCU.CurrentBalance
			bestEmail = e
		}
	}
	if bestEmail != "" {
		return bestEmail, ""
	}
	// If requesting CPU or T4 and no account has paid CU > 0, allow active account explicitly
	if (want == "CPU" || want == "NONE") && activeEmail != "" {
		return activeEmail, "no paid CU balance found; falling back to active account"
	}
	return "", fmt.Sprintf("no account with paid CU balance & %s entitlement found (use --account to target a specific account)", want)
}
