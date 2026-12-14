package webagent

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const (
	webCookiesFileName = "web-session-cookies.json"
	webCookieMaxAgeSec = 6 * 3600.0 // refresh snapshot from Chrome after 6h
	defaultDesktopUA   = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"
)

// WebCookieEntry stores a single browser cookie captured from the isolated Chrome profile.
type WebCookieEntry struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path,omitempty"`
	Expires  float64 `json:"expires,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	HTTPOnly bool    `json:"http_only,omitempty"`
}

// WebCookieBundle holds the cached Google/Gemini session cookies extracted via CDP.
type WebCookieBundle struct {
	UpdatedAt float64          `json:"updated_at"`
	UserAgent string           `json:"user_agent,omitempty"`
	Cookies   []WebCookieEntry `json:"cookies"`
}

// CookiesPath returns the path to the 0600-permissioned cookie snapshot file in StateDir.
func (s *Store) CookiesPath() string {
	return filepath.Join(s.StateDir, webCookiesFileName)
}

// LoadCookieBundle reads the persisted cookie snapshot if present and valid.
func (s *Store) LoadCookieBundle() *WebCookieBundle {
	if s == nil {
		return nil
	}
	raw, err := os.ReadFile(s.CookiesPath())
	if err != nil {
		return nil
	}
	var b WebCookieBundle
	if err := json.Unmarshal(raw, &b); err != nil || len(b.Cookies) == 0 {
		return nil
	}
	return &b
}

// SaveCookieBundle atomically writes the captured session cookies with 0600 permissions.
func (s *Store) SaveCookieBundle(b *WebCookieBundle) error {
	if s == nil || b == nil {
		return nil
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return vault.AtomicWriteFile(s.CookiesPath(), append(raw, '\n'), 0o600)
}

// HasAuthCookies reports whether the bundle contains the core Google session tokens
// required to authenticate direct HTTP calls against gemini.google.com.
func (b *WebCookieBundle) HasAuthCookies() bool {
	if b == nil || len(b.Cookies) == 0 {
		return false
	}
	hasPSID := false
	hasSAPISID := false
	for _, c := range b.Cookies {
		if c.Value == "" {
			continue
		}
		switch c.Name {
		case "__Secure-1PSID":
			hasPSID = true
		case "SAPISID", "__Secure-1PAPISID":
			hasSAPISID = true
		}
	}
	return hasPSID && hasSAPISID
}

// IsFresh reports whether the bundle is populated, authenticated, and within maxAgeSec.
func (b *WebCookieBundle) IsFresh(now float64, maxAgeSec float64) bool {
	if !b.HasAuthCookies() {
		return false
	}
	if maxAgeSec <= 0 {
		maxAgeSec = webCookieMaxAgeSec
	}
	return b.UpdatedAt > 0 && (now-b.UpdatedAt) < maxAgeSec
}

// CookieValue returns the first non-empty cookie matching name (preferring gemini.google.com scope).
func (b *WebCookieBundle) CookieValue(name string) string {
	if b == nil {
		return ""
	}
	fallback := ""
	for _, c := range b.Cookies {
		if c.Name != name || c.Value == "" {
			continue
		}
		if strings.Contains(strings.ToLower(c.Domain), "gemini.google.com") {
			return c.Value
		}
		if fallback == "" {
			fallback = c.Value
		}
	}
	return fallback
}

// EffectiveUserAgent returns the captured real Chrome UA (normalized out of HeadlessChrome)
// or a sensible desktop fallback.
func (b *WebCookieBundle) EffectiveUserAgent() string {
	if b != nil && strings.TrimSpace(b.UserAgent) != "" {
		return strings.ReplaceAll(strings.TrimSpace(b.UserAgent), "HeadlessChrome/", "Chrome/")
	}
	return defaultDesktopUA
}

// BuildHeader formats a domain-appropriate Cookie header for targetHost.
// For media/download hosts (googleusercontent.com / usercontent.google.com), host-scoped
// gemini/accounts cookies are excluded so Google's media edge does not reject with HTTP 403.
func (b *WebCookieBundle) BuildHeader(targetHost string) string {
	if b == nil || len(b.Cookies) == 0 {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(targetHost))
	isMediaEdge := strings.Contains(host, "googleusercontent.com") || strings.Contains(host, "usercontent.google.com")

	seen := make(map[string]bool, len(b.Cookies))
	parts := make([]string, 0, len(b.Cookies))
	for _, c := range b.Cookies {
		if c.Name == "" || c.Value == "" || seen[c.Name] {
			continue
		}
		dom := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if isMediaEdge {
			if !isMediaEdgeCookieName(c.Name) {
				continue
			}
		} else if dom != "" && host != "" {
			if host != dom && !strings.HasSuffix(host, "."+dom) {
				continue
			}
		}
		seen[c.Name] = true
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

func isMediaEdgeCookieName(name string) bool {
	switch name {
	case "SID", "HSID", "SSID", "APISID", "SAPISID", "NID", "SIDCC", "GOOGLE_ABUSE_EXEMPTION",
		"__Secure-1PSID", "__Secure-3PSID", "__Secure-1PAPISID", "__Secure-3PAPISID",
		"__Secure-1PSIDTS", "__Secure-3PSIDTS", "__Secure-1PSIDRTS", "__Secure-3PSIDRTS",
		"__Secure-1PSIDCC", "__Secure-3PSIDCC":
		return true
	default:
		return false
	}
}

// ComputeSAPISIDHash computes Google's standard SAPISIDHASH Authorization header value.
func ComputeSAPISIDHash(sapisid, origin string, ts int64) string {
	if strings.TrimSpace(sapisid) == "" {
		return ""
	}
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" {
		origin = "https://gemini.google.com"
	}
	sum := sha1.Sum([]byte(fmt.Sprintf("%d %s %s", ts, sapisid, origin)))
	return fmt.Sprintf("SAPISIDHASH %d_%s", ts, hex.EncodeToString(sum[:]))
}

// CaptureBrowserCookies reads active Google/Gemini cookies from an already-running CDP Chrome
// instance via Network.getAllCookies / Storage.getCookies and persists them into store.
func CaptureBrowserCookies(ctx context.Context, store *Store, cdpBaseURL string) (*WebCookieBundle, error) {
	ver, targets, err := DiscoverCDP(ctx, cdpBaseURL)
	if err != nil {
		return nil, err
	}

	wsURL := ""
	for _, t := range targets {
		if t.Type == "page" && t.WebSocketDebuggerURL != "" {
			wsURL = t.WebSocketDebuggerURL
			if strings.Contains(strings.ToLower(t.URL), "gemini.google.com") {
				break
			}
		}
	}
	if wsURL == "" && ver != nil {
		wsURL = ver.WebSocketDebuggerURL
	}
	if wsURL == "" {
		return nil, errors.New("no inspectable CDP target available to capture cookies")
	}

	sess, err := DialCDP(ctx, wsURL)
	if err != nil {
		return nil, err
	}
	defer sess.Close()

	var rawResp json.RawMessage
	rawResp, err = sess.Call(ctx, "Network.getAllCookies", nil)
	if err != nil {
		rawResp, err = sess.Call(ctx, "Storage.getCookies", nil)
		if err != nil {
			return nil, fmt.Errorf("fetch browser cookies via CDP: %w", err)
		}
	}

	var parsed struct {
		Cookies []struct {
			Name     string  `json:"name"`
			Value    string  `json:"value"`
			Domain   string  `json:"domain"`
			Path     string  `json:"path"`
			Expires  float64 `json:"expires"`
			Secure   bool    `json:"secure"`
			HTTPOnly bool    `json:"httpOnly"`
		} `json:"cookies"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return nil, fmt.Errorf("decode CDP cookies: %w", err)
	}

	kept := make([]WebCookieEntry, 0, 32)
	for _, c := range parsed.Cookies {
		dom := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if dom != "google.com" && !strings.HasSuffix(dom, ".google.com") && !strings.HasSuffix(dom, ".googleusercontent.com") {
			continue
		}
		if c.Name == "" || c.Value == "" {
			continue
		}
		kept = append(kept, WebCookieEntry{
			Name:     c.Name,
			Value:    c.Value,
			Domain:   c.Domain,
			Path:     c.Path,
			Expires:  c.Expires,
			Secure:   c.Secure,
			HTTPOnly: c.HTTPOnly,
		})
	}

	ua := defaultDesktopUA
	if ver != nil && strings.TrimSpace(ver.UserAgent) != "" {
		ua = strings.ReplaceAll(strings.TrimSpace(ver.UserAgent), "HeadlessChrome/", "Chrome/")
	}

	bundle := &WebCookieBundle{
		UpdatedAt: nowUnix(),
		UserAgent: ua,
		Cookies:   kept,
	}
	if !bundle.HasAuthCookies() {
		return bundle, ErrWebLoginRequired
	}
	if store != nil {
		_ = store.SaveCookieBundle(bundle)
	}
	return bundle, nil
}

// EnsureSessionCookies returns a ready WebCookieBundle from local cache, or transparently
// captures fresh cookies from the isolated Chrome profile via CDP when missing/stale.
func EnsureSessionCookies(ctx context.Context, store *Store, cdpBaseURL string, forceRefresh bool) (*WebCookieBundle, error) {
	if store == nil {
		store = NewStore("")
	}
	now := nowUnix()
	if !forceRefresh {
		if cached := store.LoadCookieBundle(); cached.IsFresh(now, webCookieMaxAgeSec) {
			return cached, nil
		}
	}
	if !store.HasBrowserProfile() && strings.TrimSpace(cdpBaseURL) == "" {
		return nil, ErrWebLoginRequired
	}
	cdpURL, _, err := EnsureCDP(ctx, store, cdpBaseURL)
	if err != nil {
		return nil, err
	}
	return CaptureBrowserCookies(ctx, store, cdpURL)
}

// applyStandardGeminiHeaders sets realistic browser headers and Google auth headers on an HTTP request.
func applyStandardGeminiHeaders(req *http.Request, bundle *WebCookieBundle, origin string, authUser int) {
	if origin == "" {
		origin = "https://gemini.google.com"
	}
	req.Header.Set("User-Agent", bundle.EffectiveUserAgent())
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	if cookieHdr := bundle.BuildHeader(req.URL.Hostname()); cookieHdr != "" {
		req.Header.Set("Cookie", cookieHdr)
	}
	if sapisid := bundle.CookieValue("SAPISID"); sapisid != "" {
		if auth := ComputeSAPISIDHash(sapisid, origin, time.Now().Unix()); auth != "" {
			req.Header.Set("Authorization", auth)
			req.Header.Set("X-Origin", origin)
		}
	}
	if authUser > 0 {
		req.Header.Set("X-Goog-AuthUser", fmt.Sprintf("%d", authUser))
	}
}
