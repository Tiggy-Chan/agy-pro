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
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const (
	DefaultRepo    = "Tiggy-Chan/agy-pro"
	DefaultAPIBase = "https://api.github.com"
	DefaultWebBase = "https://github.com"
	maxBinaryBytes = 100 << 20 // 100 MiB safety cap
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

type Options struct {
	Repo       string
	APIBase    string
	WebBase    string
	HTTPClient *http.Client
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

// CompareVersions compares two semver strings (with optional leading 'v' and pre-release suffix).
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareVersions(a, b string) int {
	pa, preA := parseSemver(a)
	pb, preB := parseSemver(b)
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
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

func parseSemver(raw string) ([3]int, string) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	var nums [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, _ := strconv.Atoi(parts[i])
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

func defaultHTTPClient() *http.Client {
	activeSeamless := strings.TrimSpace(os.Getenv(vault.SeamlessActiveProxyEnv))
	origProxy := strings.TrimSpace(os.Getenv(vault.SeamlessOrigProxyEnv))
	tr := &http.Transport{
		Proxy: func(req *http.Request) (*url.URL, error) {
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
		},
	}
	return &http.Client{Timeout: 60 * time.Second, Transport: tr}
}

func (o Options) client() *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	return defaultHTTPClient()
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
	noRedirClient := &http.Client{
		Timeout:   baseClient.Timeout,
		Transport: baseClient.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	latestURL := fmt.Sprintf("%s/%s/releases/latest", opts.webBase(), opts.repo())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "agy-pro/"+vault.Version)
	resp, err := noRedirClient.Do(req)
	if err != nil {
		return nil, err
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
	return nil, fmt.Errorf("unexpected release redirect status HTTP %d", resp.StatusCode)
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

	resp, err := opts.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		// Unauthenticated GitHub API rate limit exceeded (common on shared VPNs/NAT):
		// transparently resolve release via github.com 302 redirect (zero API quota!).
		return fetchReleaseViaWebRedirect(ctx, opts, tag)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoRelease
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GitHub API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var info ReleaseInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, fmt.Errorf("decode release metadata: %w", err)
	}
	if strings.TrimSpace(info.TagName) == "" {
		return nil, ErrNoRelease
	}
	return &info, nil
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

	// 1. Fetch and parse checksums.txt
	csReq, err := http.NewRequestWithContext(ctx, http.MethodGet, csAsset.DownloadURL, nil)
	if err != nil {
		return "", err
	}
	csReq.Header.Set("User-Agent", "agy-pro/"+vault.Version)
	csResp, err := opts.client().Do(csReq)
	if err != nil {
		return "", fmt.Errorf("download checksums.txt: %w", err)
	}
	csRaw, err := io.ReadAll(io.LimitReader(csResp.Body, 256<<10))
	_ = csResp.Body.Close()
	if err != nil || csResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download checksums.txt failed (HTTP %d): %v", csResp.StatusCode, err)
	}
	sums := ParseChecksums(string(csRaw))
	expectedHash := sums[assetName]
	if expectedHash == "" {
		return "", fmt.Errorf("checksums.txt has no SHA-256 entry for %s", assetName)
	}

	// 2. Download binary to same directory as targetExecPath so rename is atomic on same filesystem
	dir := filepath.Dir(targetExecPath)
	tmpFile, err := os.CreateTemp(dir, ".agy-pro-update-*")
	if err != nil {
		return "", fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	binReq, err := http.NewRequestWithContext(ctx, http.MethodGet, binAsset.DownloadURL, nil)
	if err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	binReq.Header.Set("User-Agent", "agy-pro/"+vault.Version)
	binResp, err := opts.client().Do(binReq)
	if err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("download %s: %w", assetName, err)
	}
	defer binResp.Body.Close()
	if binResp.StatusCode != http.StatusOK {
		_ = tmpFile.Close()
		return "", fmt.Errorf("download %s failed (HTTP %d)", assetName, binResp.StatusCode)
	}

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, hasher), io.LimitReader(binResp.Body, maxBinaryBytes)); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("write binary: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}

	// 3. Strict SHA-256 verification before touching target binary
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
		oldPath := targetPath + ".old"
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
		_ = os.Remove(oldPath) // best-effort cleanup (Windows removes on next launch if locked)
		return nil
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("replace binary %s: %w", targetPath, err)
	}
	return nil
}
