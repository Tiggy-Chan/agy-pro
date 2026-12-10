package updater

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const (
	DefaultRepo            = "Tiggy-Chan/agy-pro"
	DefaultAPIBase         = "https://api.github.com"
	DefaultWebBase         = "https://github.com"
	maxBinaryBytes         = 100 << 20 // 100 MiB safety cap
	defaultMetadataTimeout = 30 * time.Second
	defaultIdleTimeout     = 30 * time.Second
	defaultMetaRetries     = 3
	defaultDownloadRetries = 5
	defaultRetryDelay      = 800 * time.Millisecond
)

var (
	ErrNoRelease      = errors.New("no published GitHub release found yet")
	ErrChecksumFailed = errors.New("SHA-256 verification failed")
)

type ReleaseAsset struct {
	Name        string `json:"name"`
	DownloadURL string `json:"browser_download_url"`
	Size        int64  `json:"size"`
}

type ReleaseInfo struct {
	TagName string         `json:"tag_name"`
	HTMLURL string         `json:"html_url"`
	Assets  []ReleaseAsset `json:"assets"`
}

type DownloadProgress struct {
	Downloaded  int64
	Total       int64 // -1 if unknown
	BytesPerSec float64
	Attempt     int // 1-based attempt number
}

type Options struct {
	Repo        string
	APIBase     string
	WebBase     string
	HTTPClient  *http.Client
	IdleTimeout time.Duration          // per-read stall timeout during download (default 30s)
	MaxRetries  int                    // max attempts (defaults: 3 metadata, 5 binary download)
	RetryDelay  time.Duration          // base backoff between retries (default 800ms)
	OnProgress  func(DownloadProgress) // optional download progress callback
}

// AssetName returns the expected GitHub Release binary filename for goos/goarch.
func AssetName(goos, goarch string) (string, error) {
	switch goos {
	case "linux", "darwin":
		if goarch == "amd64" || goarch == "arm64" {
			return fmt.Sprintf("agy-pro-%s-%s", goos, goarch), nil
		}
	case "windows":
		if goarch == "amd64" || goarch == "arm64" {
			return fmt.Sprintf("agy-pro-windows-%s.exe", goarch), nil
		}
	}
	return "", fmt.Errorf("unsupported platform %s/%s", goos, goarch)
}

// CompareVersions compares two version strings (with optional leading 'v', 3+ dot segments, and pre-release suffix).
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareVersions(a, b string) int {
	pa, preA := parseSemver(a)
	pb, preB := parseSemver(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			va = pa[i]
		}
		if i < len(pb) {
			vb = pb[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	if preA == preB {
		return 0
	}
	// Release (empty prerelease) > prerelease (e.g. 0.1.0 > 0.1.0-dev)
	if preA == "" {
		return 1
	}
	if preB == "" {
		return -1
	}
	return strings.Compare(preA, preB)
}

func parseSemver(raw string) ([]int, string) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	nums := make([]int, len(parts))
	for i, p := range parts {
		n, _ := strconv.Atoi(p)
		nums[i] = n
	}
	return nums, pre
}

// DetectPackageManager checks if execPath lives inside a Homebrew Cellar or Scoop app folder.
func DetectPackageManager(execPath string) string {
	norm := strings.ToLower(strings.ReplaceAll(filepath.ToSlash(execPath), `\`, "/"))
	if strings.Contains(norm, "/cellar/agy-pro/") || strings.Contains(norm, "/homebrew/bin/agy-pro") {
		return "homebrew"
	}
	if strings.Contains(norm, "/scoop/apps/agy-pro/") || strings.Contains(norm, "/scoop/shims/agy-pro") {
		return "scoop"
	}
	return ""
}

func defaultTransport() *http.Transport {
	activeSeamless := strings.TrimSpace(os.Getenv(vault.SeamlessActiveProxyEnv))
	origProxy := strings.TrimSpace(os.Getenv(vault.SeamlessOrigProxyEnv))
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = true
	tr.DialContext = (&net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	tr.TLSHandshakeTimeout = 15 * time.Second
	tr.ResponseHeaderTimeout = defaultMetadataTimeout
	tr.Proxy = func(req *http.Request) (*url.URL, error) {
		u, err := http.ProxyFromEnvironment(req)
		if err != nil || u == nil {
			return u, err
		}
		// Never route updater traffic through a parent seamless proxy loopback listener
		if activeSeamless != "" && u.String() == activeSeamless {
			if origProxy != "" {
				return url.Parse(origProxy)
			}
			return nil, nil
		}
		return u, nil
	}
	return tr
}

func defaultHTTPClient() *http.Client {
	return &http.Client{Timeout: defaultMetadataTimeout, Transport: defaultTransport()}
}

func defaultDownloadHTTPClient() *http.Client {
	// No total Client.Timeout here: slow networks downloading a ~13MB binary can take >60s.
	// Stalls are caught by ResponseHeaderTimeout + per-chunk idleTimeoutReader instead.
	return &http.Client{Transport: defaultTransport()}
}

func (o Options) client() *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	return defaultHTTPClient()
}

func (o Options) downloadClient() *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	return defaultDownloadHTTPClient()
}

func (o Options) idleTimeout() time.Duration {
	if o.IdleTimeout > 0 {
		return o.IdleTimeout
	}
	return defaultIdleTimeout
}

func (o Options) metaRetries() int {
	if o.MaxRetries > 0 {
		return o.MaxRetries
	}
	return defaultMetaRetries
}

func (o Options) downloadRetries() int {
	if o.MaxRetries > 0 {
		return o.MaxRetries
	}
	return defaultDownloadRetries
}

func (o Options) retryDelay() time.Duration {
	if o.RetryDelay > 0 {
		return o.RetryDelay
	}
	return defaultRetryDelay
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func isRetryableStatus(code int) bool {
	return code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || (code >= 500 && code <= 599)
}

type idleTimeoutReader struct {
	r       io.Reader
	timeout time.Duration
	cancel  context.CancelFunc
	timer   *time.Timer
	mu      sync.Mutex
	fired   bool
}

func newIdleTimeoutReader(r io.Reader, timeout time.Duration, cancel context.CancelFunc) *idleTimeoutReader {
	ir := &idleTimeoutReader{r: r, timeout: timeout, cancel: cancel}
	if timeout > 0 && cancel != nil {
		ir.timer = time.AfterFunc(timeout, func() {
			ir.mu.Lock()
			ir.fired = true
			ir.mu.Unlock()
			cancel()
		})
	}
	return ir
}

func (ir *idleTimeoutReader) Read(p []byte) (int, error) {
	n, err := ir.r.Read(p)
	if n > 0 && ir.timer != nil {
		ir.timer.Reset(ir.timeout)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		ir.mu.Lock()
		timedOut := ir.fired
		ir.mu.Unlock()
		if timedOut {
			return n, fmt.Errorf("download stalled for %s: %w", ir.timeout, context.DeadlineExceeded)
		}
	}
	return n, err
}

func (ir *idleTimeoutReader) Stop() {
	if ir.timer != nil {
		ir.timer.Stop()
	}
}

func parseContentRange(hdr string) (start, end, total int64, ok bool) {
	// Format: "bytes <start>-<end>/<total>" or "bytes <start>-<end>/*"
	s := strings.TrimSpace(hdr)
	if !strings.HasPrefix(strings.ToLower(s), "bytes ") {
		return 0, 0, -1, false
	}
	rest := strings.TrimSpace(s[len("bytes "):])
	rangePart, totalPart, hasSlash := strings.Cut(rest, "/")
	if !hasSlash {
		return 0, 0, -1, false
	}
	startStr, endStr, hasDash := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !hasDash {
		return 0, 0, -1, false
	}
	st, err1 := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	en, err2 := strconv.ParseInt(strings.TrimSpace(endStr), 10, 64)
	if err1 != nil || err2 != nil || st < 0 || en < st {
		return 0, 0, -1, false
	}
	totalPart = strings.TrimSpace(totalPart)
	if totalPart == "*" {
		return st, en, -1, true
	}
	tot, err3 := strconv.ParseInt(totalPart, 10, 64)
	if err3 != nil || tot <= en {
		return 0, 0, -1, false
	}
	return st, en, tot, true
}

func (o Options) repo() string {
	if strings.TrimSpace(o.Repo) != "" {
		return strings.TrimSpace(o.Repo)
	}
	return DefaultRepo
}

func (o Options) apiBase() string {
	if strings.TrimSpace(o.APIBase) != "" {
		return strings.TrimRight(strings.TrimSpace(o.APIBase), "/")
	}
	return DefaultAPIBase
}

func (o Options) webBase() string {
	if strings.TrimSpace(o.WebBase) != "" {
		return strings.TrimRight(strings.TrimSpace(o.WebBase), "/")
	}
	return DefaultWebBase
}

func syntheticReleaseForTag(webBase, repo, tag string) *ReleaseInfo {
	t := strings.TrimSpace(tag)
	if !strings.HasPrefix(t, "v") {
		t = "v" + t
	}
	dlBase := fmt.Sprintf("%s/%s/releases/download/%s", webBase, repo, t)
	names := []string{
		"agy-pro-darwin-arm64",
		"agy-pro-darwin-amd64",
		"agy-pro-linux-arm64",
		"agy-pro-linux-amd64",
		"agy-pro-windows-amd64.exe",
		"agy-pro-windows-arm64.exe",
		"checksums.txt",
	}
	assets := make([]ReleaseAsset, 0, len(names))
	for _, n := range names {
		assets = append(assets, ReleaseAsset{Name: n, DownloadURL: dlBase + "/" + n})
	}
	return &ReleaseInfo{
		TagName: t,
		HTMLURL: fmt.Sprintf("%s/%s/releases/tag/%s", webBase, repo, t),
		Assets:  assets,
	}
}

// fetchReleaseViaWebRedirect resolves the latest release tag via github.com/releases/latest
// HTTP 302 redirect — completely immune to GitHub REST API unauthenticated rate limits (403/429).
func fetchReleaseViaWebRedirect(ctx context.Context, opts Options, tag string) (*ReleaseInfo, error) {
	if strings.TrimSpace(tag) != "" {
		return syntheticReleaseForTag(opts.webBase(), opts.repo(), tag), nil
	}
	baseClient := opts.client()
	if opts.HTTPClient == nil {
		if tr, ok := baseClient.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	}
	noRedirClient := &http.Client{
		Timeout:   baseClient.Timeout,
		Transport: baseClient.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	latestURL := fmt.Sprintf("%s/%s/releases/latest", opts.webBase(), opts.repo())
	maxAttempts := opts.metaRetries()
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			if err := sleepWithContext(ctx, opts.retryDelay()*time.Duration(attempt-1)); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "agy-pro/"+vault.Version)
		resp, err := noRedirClient.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, err
			}
			continue
		}
		_ = resp.Body.Close()

		loc := resp.Header.Get("Location")
		if resp.StatusCode >= 300 && resp.StatusCode < 400 && loc != "" {
			if idx := strings.LastIndex(loc, "/releases/tag/"); idx >= 0 {
				resolvedTag := strings.TrimSpace(loc[idx+len("/releases/tag/"):])
				if q := strings.IndexAny(resolvedTag, "?#"); q >= 0 {
					resolvedTag = resolvedTag[:q]
				}
				if resolvedTag != "" {
					return syntheticReleaseForTag(opts.webBase(), opts.repo(), resolvedTag), nil
				}
			}
			// Redirected to /releases (no published release exists yet)
			return nil, ErrNoRelease
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, ErrNoRelease
		}
		lastErr = fmt.Errorf("unexpected release redirect status HTTP %d", resp.StatusCode)
		if !isRetryableStatus(resp.StatusCode) {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// FetchRelease retrieves release metadata from GitHub Releases API (latest if tag == ""),
// automatically falling back to rate-limit-free github.com/releases/latest redirect on HTTP 403/429.
func FetchRelease(ctx context.Context, opts Options, tag string) (*ReleaseInfo, error) {
	var endpoint string
	if strings.TrimSpace(tag) == "" {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/latest", opts.apiBase(), opts.repo())
	} else {
		t := strings.TrimSpace(tag)
		if !strings.HasPrefix(t, "v") {
			t = "v" + t
		}
		endpoint = fmt.Sprintf("%s/repos/%s/releases/tags/%s", opts.apiBase(), opts.repo(), url.PathEscape(t))
	}

	client := opts.client()
	if opts.HTTPClient == nil {
		if tr, ok := client.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	}
	maxAttempts := opts.metaRetries()
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			if err := sleepWithContext(ctx, opts.retryDelay()*time.Duration(attempt-1)); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "agy-pro/"+vault.Version)
		if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		} else if tok := strings.TrimSpace(os.Getenv("GH_TOKEN")); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}

		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, err
			}
			continue
		}

		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			_ = resp.Body.Close()
			// Unauthenticated GitHub API rate limit exceeded (common on shared VPNs/NAT):
			// transparently resolve release via github.com 302 redirect (zero API quota!).
			return fetchReleaseViaWebRedirect(ctx, opts, tag)
		}
		if resp.StatusCode == http.StatusNotFound {
			_ = resp.Body.Close()
			return nil, ErrNoRelease
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("GitHub API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			if !isRetryableStatus(resp.StatusCode) {
				return nil, lastErr
			}
			continue
		}

		var info ReleaseInfo
		decErr := json.NewDecoder(resp.Body).Decode(&info)
		_ = resp.Body.Close()
		if decErr != nil {
			lastErr = fmt.Errorf("decode release metadata: %w", decErr)
			continue
		}
		if strings.TrimSpace(info.TagName) == "" {
			return nil, ErrNoRelease
		}
		return &info, nil
	}
	return nil, lastErr
}

// ParseChecksums parses sha256sum output (`<64-hex>  <filename>`) into a map[filename]sha256hex.
func ParseChecksums(raw string) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		fields := strings.Fields(strings.TrimSpace(sc.Text()))
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if len(hash) == 64 {
			out[name] = hash
		}
	}
	return out
}

func findAsset(rel *ReleaseInfo, name string) (ReleaseAsset, bool) {
	for _, a := range rel.Assets {
		if a.Name == name && a.DownloadURL != "" {
			return a, true
		}
	}
	return ReleaseAsset{}, false
}

// DownloadAndReplace downloads the target binary and checksums.txt from rel,
// verifies exact SHA-256 integrity, and atomically replaces targetExecPath.
func DownloadAndReplace(ctx context.Context, opts Options, rel *ReleaseInfo, goos, goarch, targetExecPath string) (string, error) {
	assetName, err := AssetName(goos, goarch)
	if err != nil {
		return "", err
	}
	binAsset, ok := findAsset(rel, assetName)
	if !ok {
		return "", fmt.Errorf("release %s does not contain asset %s", rel.TagName, assetName)
	}
	csAsset, ok := findAsset(rel, "checksums.txt")
	if !ok {
		return "", fmt.Errorf("release %s is missing checksums.txt (refusing unverified update)", rel.TagName)
	}

	// 1. Fetch and parse checksums.txt (with transient retry)
	metaClient := opts.client()
	if opts.HTTPClient == nil {
		if tr, ok := metaClient.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	}
	var csRaw []byte
	var csErr error
	metaMax := opts.metaRetries()
	for attempt := 1; attempt <= metaMax; attempt++ {
		if attempt > 1 {
			if err := sleepWithContext(ctx, opts.retryDelay()*time.Duration(attempt-1)); err != nil {
				return "", fmt.Errorf("download checksums.txt: %w", err)
			}
		}
		csReq, err := http.NewRequestWithContext(ctx, http.MethodGet, csAsset.DownloadURL, nil)
		if err != nil {
			return "", err
		}
		csReq.Header.Set("User-Agent", "agy-pro/"+vault.Version)
		csResp, err := metaClient.Do(csReq)
		if err != nil {
			csErr = fmt.Errorf("download checksums.txt: %w", err)
			if ctx.Err() != nil {
				return "", csErr
			}
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(csResp.Body, 256<<10))
		_ = csResp.Body.Close()
		if readErr == nil && csResp.StatusCode == http.StatusOK {
			csRaw = raw
			csErr = nil
			break
		}
		if readErr != nil {
			csErr = fmt.Errorf("download checksums.txt failed (HTTP %d): %w", csResp.StatusCode, readErr)
		} else {
			csErr = fmt.Errorf("download checksums.txt failed (HTTP %d)", csResp.StatusCode)
		}
		if readErr == nil && !isRetryableStatus(csResp.StatusCode) {
			return "", csErr
		}
	}
	if csErr != nil {
		return "", csErr
	}
	sums := ParseChecksums(string(csRaw))
	expectedHash := sums[assetName]
	if expectedHash == "" {
		return "", fmt.Errorf("checksums.txt has no SHA-256 entry for %s", assetName)
	}

	// 2. Download binary to same directory as targetExecPath so rename is atomic on same filesystem.
	// Uses per-read idle stall timeout + HTTP Range auto-resume so slow/flaky links never fail at 60s.
	dir := filepath.Dir(targetExecPath)
	tmpFile, err := os.CreateTemp(dir, ".agy-pro-update-*")
	if err != nil {
		return "", fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	tmpClosed := false
	closeTmp := func() error {
		if tmpClosed {
			return nil
		}
		tmpClosed = true
		return tmpFile.Close()
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = closeTmp()
			_ = os.Remove(tmpPath)
		}
	}()

	dlClient := opts.downloadClient()
	if opts.HTTPClient == nil {
		if tr, ok := dlClient.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	}
	idleTimeout := opts.idleTimeout()
	maxAttempts := opts.downloadRetries()
	totalSize := int64(-1)
	if binAsset.Size > 0 {
		totalSize = binAsset.Size
	}
	var (
		downloaded   int64
		etag         string
		startedAt    = time.Now()
		lastProgAt   time.Time
		lastErr      error
		completed    bool
		downloadBuf  = make([]byte, 32*1024)
	)

	emitProgress := func(attempt int, force bool) {
		if opts.OnProgress == nil {
			return
		}
		now := time.Now()
		if !force && !lastProgAt.IsZero() && now.Sub(lastProgAt) < 120*time.Millisecond {
			return
		}
		lastProgAt = now
		elapsed := now.Sub(startedAt).Seconds()
		speed := 0.0
		if elapsed > 0.05 {
			speed = float64(downloaded) / elapsed
		}
		opts.OnProgress(DownloadProgress{
			Downloaded:  downloaded,
			Total:       totalSize,
			BytesPerSec: speed,
			Attempt:     attempt,
		})
	}

	resetTmp := func() error {
		if err := tmpFile.Truncate(0); err != nil {
			return err
		}
		if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
			return err
		}
		downloaded = 0
		startedAt = time.Now()
		return nil
	}

	runAttempt := func(attempt int) (done bool, retryable bool, attemptErr error) {
		reqCtx, reqCancel := context.WithCancel(ctx)
		defer reqCancel()

		binReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, binAsset.DownloadURL, nil)
		if err != nil {
			return false, false, err
		}
		binReq.Header.Set("User-Agent", "agy-pro/"+vault.Version)
		if downloaded > 0 {
			binReq.Header.Set("Range", fmt.Sprintf("bytes=%d-", downloaded))
			// RFC 9110 §13.1.5 forbids weak ETags (W/"...") in If-Range.
			if etag != "" && !strings.HasPrefix(etag, "W/") && !strings.HasPrefix(etag, "w/") {
				binReq.Header.Set("If-Range", etag)
			}
		}

		// Guard header wait with idleTimeout as well (covers custom HTTPClients without ResponseHeaderTimeout).
		var hdrTimedOut bool
		var hdrDone bool
		var hdrMu sync.Mutex
		var hdrTimer *time.Timer
		if idleTimeout > 0 {
			hdrTimer = time.AfterFunc(idleTimeout, func() {
				hdrMu.Lock()
				if hdrDone {
					hdrMu.Unlock()
					return
				}
				hdrTimedOut = true
				hdrMu.Unlock()
				reqCancel()
			})
		}
		binResp, err := dlClient.Do(binReq)
		hdrMu.Lock()
		hdrDone = true
		stalledHdr := hdrTimedOut
		hdrMu.Unlock()
		if hdrTimer != nil {
			hdrTimer.Stop()
		}
		if stalledHdr {
			if binResp != nil && binResp.Body != nil {
				_ = binResp.Body.Close()
			}
			return false, ctx.Err() == nil, fmt.Errorf("download %s: awaiting response headers timed out after %s: %w", assetName, idleTimeout, context.DeadlineExceeded)
		}
		if err != nil {
			return false, ctx.Err() == nil, fmt.Errorf("download %s: %w", assetName, err)
		}
		defer binResp.Body.Close()

		switch binResp.StatusCode {
		case http.StatusRequestedRangeNotSatisfiable:
			if totalSize > 0 && downloaded == totalSize {
				return true, false, nil
			}
			if err := resetTmp(); err != nil {
				return false, false, err
			}
			etag = ""
			return false, true, fmt.Errorf("download %s: range not satisfiable (HTTP 416)", assetName)

		case http.StatusPartialContent:
			start, _, parsedTotal, ok := parseContentRange(binResp.Header.Get("Content-Range"))
			if !ok || start != downloaded {
				if err := resetTmp(); err != nil {
					return false, false, err
				}
				etag = ""
				return false, true, fmt.Errorf("download %s: unexpected Content-Range %q", assetName, binResp.Header.Get("Content-Range"))
			}
			if parsedTotal > 0 {
				totalSize = parsedTotal
			}
			if totalSize > maxBinaryBytes {
				return false, false, fmt.Errorf("download %s: binary size %d exceeds %d byte cap", assetName, totalSize, maxBinaryBytes)
			}

		case http.StatusOK:
			if downloaded > 0 {
				if err := resetTmp(); err != nil {
					return false, false, err
				}
			}
			if binResp.ContentLength >= 0 {
				totalSize = binResp.ContentLength
			}
			if totalSize > maxBinaryBytes {
				return false, false, fmt.Errorf("download %s: binary size %d exceeds %d byte cap", assetName, totalSize, maxBinaryBytes)
			}
			if et := strings.TrimSpace(binResp.Header.Get("ETag")); et != "" && !strings.HasPrefix(et, "W/") && !strings.HasPrefix(et, "w/") {
				etag = et
			} else if binResp.Header.Get("ETag") != "" {
				etag = ""
			}

		default:
			code := binResp.StatusCode
			return false, isRetryableStatus(code), fmt.Errorf("download %s failed (HTTP %d)", assetName, code)
		}

		idleReader := newIdleTimeoutReader(binResp.Body, idleTimeout, reqCancel)
		defer idleReader.Stop()

		var streamErr error
		for {
			n, rerr := idleReader.Read(downloadBuf)
			if n > 0 {
				if downloaded+int64(n) > maxBinaryBytes {
					return false, false, fmt.Errorf("write binary: binary exceeds %d byte safety cap", maxBinaryBytes)
				}
				if _, werr := tmpFile.Write(downloadBuf[:n]); werr != nil {
					return false, false, fmt.Errorf("write binary: %w", werr)
				}
				downloaded += int64(n)
				emitProgress(attempt, false)
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					streamErr = rerr
				}
				break
			}
		}

		if streamErr == nil && (totalSize <= 0 || downloaded >= totalSize) {
			emitProgress(attempt, true)
			return true, false, nil
		}
		if streamErr != nil {
			return false, ctx.Err() == nil, fmt.Errorf("write binary: %w", streamErr)
		}
		return false, ctx.Err() == nil, fmt.Errorf("write binary: unexpected EOF at %d/%d bytes", downloaded, totalSize)
	}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			emitProgress(attempt, true)
			if err := sleepWithContext(ctx, opts.retryDelay()*time.Duration(attempt-1)); err != nil {
				_ = closeTmp()
				return "", fmt.Errorf("download %s: %w", assetName, err)
			}
		}
		done, retryable, err := runAttempt(attempt)
		if done {
			completed = true
			break
		}
		lastErr = err
		if !retryable {
			_ = closeTmp()
			return "", lastErr
		}
	}

	if !completed {
		_ = closeTmp()
		if lastErr == nil {
			lastErr = fmt.Errorf("download %s failed after %d attempts", assetName, maxAttempts)
		}
		return "", lastErr
	}

	if err := tmpFile.Sync(); err != nil {
		_ = closeTmp()
		return "", err
	}

	// 3. Strict SHA-256 verification over full downloaded file before touching target binary
	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		_ = closeTmp()
		return "", err
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, tmpFile); err != nil {
		_ = closeTmp()
		return "", err
	}
	if err := closeTmp(); err != nil {
		return "", err
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if actualHash != expectedHash {
		return "", fmt.Errorf("%w: expected %s, got %s", ErrChecksumFailed, expectedHash, actualHash)
	}
	if goos != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return "", err
		}
	}

	// 4. Atomic swap (Windows moves running exe to .old before moving new exe into place)
	if err := atomicReplaceBinary(tmpPath, targetExecPath, goos); err != nil {
		return "", err
	}
	cleanupTmp = false
	return actualHash, nil
}

func atomicReplaceBinary(tmpPath, targetPath, goos string) error {
	if goos == "windows" || runtime.GOOS == "windows" {
		// Sweep any unlocked stale .old* files left behind by earlier updates.
		if matches, gErr := filepath.Glob(targetPath + ".old*"); gErr == nil {
			for _, m := range matches {
				_ = os.Remove(m)
			}
		}
		// Use a unique per-PID staging suffix so a still-locked .old from a running MCP/sidecar
		// never blocks a subsequent self-update.
		oldPath := fmt.Sprintf("%s.old.%d", targetPath, os.Getpid())
		_ = os.Remove(oldPath)
		if _, err := os.Stat(targetPath); err == nil {
			if err := os.Rename(targetPath, oldPath); err != nil {
				return fmt.Errorf("stage existing binary: %w", err)
			}
		}
		if err := os.Rename(tmpPath, targetPath); err != nil {
			// Roll back original executable on failure
			_ = os.Rename(oldPath, targetPath)
			return fmt.Errorf("install updated binary: %w", err)
		}
		_ = os.Remove(oldPath) // best-effort cleanup (Windows removes on next update if locked)
		return nil
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("replace binary %s: %w", targetPath, err)
	}
	return nil
}
