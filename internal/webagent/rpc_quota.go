package webagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	directBootstrapTTL = 15 * time.Minute
	rpcUsageID         = "jSf9Qc"
)

// directSessionMeta caches lightweight page bootstrap tokens extracted from gemini.google.com/app.
type directSessionMeta struct {
	AuthUser     int
	XSRFToken    string   // SNlM0e
	BuildID      string   // cfb2h
	SessionID    string   // FdrFJe
	PushID       string   // upload push token if exposed in page HTML
	Email        string   // signed-in email hint if present in bootstrap HTML
	SmartModelID string   // account's highest unlocked smart/thinking model ID (e.g. 4 Neon / 4 Carbon)
	FastModelIDs []string // low-tier fast/hydrogen model IDs used to detect silent downgrades
	FetchedAt    time.Time
}

var (
	directMetaMu    sync.Mutex
	directMetaCache = map[int]*directSessionMeta{}
	directHTTP = &http.Client{
		Timeout:       45 * time.Second,
		CheckRedirect: checkDirectRedirect,
	}
	// directStreamHTTP relies strictly on request ctx deadlines (default 300s+) so deep
	// flagship reasoning turns (4 Neon / 4 Carbon) are never truncated by a fixed 90s cap.
	directStreamHTTP = &http.Client{
		Timeout:       0,
		CheckRedirect: checkDirectRedirect,
	}
)

func checkDirectRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 8 {
		return errors.New("too many redirects")
	}
	// Preserve cookies across google.com subdomain redirects (never leak to foreign domains).
	if len(via) > 0 {
		host := strings.ToLower(req.URL.Hostname())
		if strings.HasSuffix(host, ".google.com") || strings.HasSuffix(host, ".googleusercontent.com") {
			if ck := via[0].Header.Get("Cookie"); ck != "" && req.Header.Get("Cookie") == "" {
				req.Header.Set("Cookie", ck)
			}
		}
	}
	return nil
}

var (
	rePageSNlM0e = regexp.MustCompile(`"SNlM0e"\s*:\s*"([^"]+)"`)
	rePageBuild  = regexp.MustCompile(`"cfb2h"\s*:\s*"([^"]+)"`)
	rePageSID    = regexp.MustCompile(`"FdrFJe"\s*:\s*"([^"]+)"`)
	rePagePushID     = regexp.MustCompile(`"qKIAYe"\s*:\s*"(feeds/[^"]+)"`)
	rePageFeed       = regexp.MustCompile(`"(feeds/[a-zA-Z0-9_-]{8,})"`)
	rePageEmail      = regexp.MustCompile(`"oPEP7c"\s*:\s*"([a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,})"`)
	reModelThinkList = regexp.MustCompile(`thinking(?:\\+u003d|=)([a-f0-9,]+)`)
	reModelFastList  = regexp.MustCompile(`fast(?:\\+u003d|=)([a-f0-9,]+)`)
	reModelPrimary   = regexp.MustCompile(`"45737517"\s*:\s*"([a-f0-9]{12,24})"`)
	reModelFastOne   = regexp.MustCompile(`"45676041"\s*:\s*"([a-f0-9]{12,24})"`)
)

const (
	fallbackSmartModelID = "e6fa609c3fa255c0" // 4 Neon (Pro flagship)
	fallbackFastModelID  = "56fdd199312815e2" // 4 Hydrogen (low-tier fast)
)

// parseBootstrapModelCatalog extracts the live smartest unlocked model ID and low-tier fast
// model IDs directly from Gemini Web's /app HTML so model targeting stays current across rollouts.
func parseBootstrapModelCatalog(html string) (smartID string, fastIDs []string) {
	if m := reModelThinkList.FindStringSubmatch(html); len(m) > 1 {
		for _, part := range strings.Split(m[1], ",") {
			if id := strings.TrimSpace(part); len(id) >= 12 {
				smartID = id
				break
			}
		}
	}
	if smartID == "" {
		if m := reModelPrimary.FindStringSubmatch(html); len(m) > 1 {
			smartID = strings.TrimSpace(m[1])
		}
	}
	if smartID == "" {
		smartID = fallbackSmartModelID
	}

	seen := map[string]bool{}
	addFast := func(id string) {
		id = strings.TrimSpace(strings.ToLower(id))
		if len(id) >= 12 && id != strings.ToLower(smartID) && !seen[id] {
			seen[id] = true
			fastIDs = append(fastIDs, id)
		}
	}
	if m := reModelFastList.FindStringSubmatch(html); len(m) > 1 {
		for _, part := range strings.Split(m[1], ",") {
			addFast(part)
		}
	}
	if m := reModelFastOne.FindStringSubmatch(html); len(m) > 1 {
		addFast(m[1])
	}
	addFast(fallbackFastModelID)
	return smartID, fastIDs
}

func geminiBasePathForUser(authUser int) string {
	if authUser > 0 {
		return fmt.Sprintf("https://gemini.google.com/u/%d", authUser)
	}
	return "https://gemini.google.com"
}

func invalidateDirectMeta(authUser int) {
	directMetaMu.Lock()
	delete(directMetaCache, authUser)
	directMetaMu.Unlock()
}

// fetchDirectBootstrap retrieves page session tokens (XSRF, build label, session ID) for authUser
// using a single lightweight GET request against gemini.google.com[/u/N]/app.
func fetchDirectBootstrap(ctx context.Context, client *http.Client, bundle *WebCookieBundle, authUser int, force bool) (*directSessionMeta, error) {
	if client == nil {
		client = directHTTP
	}
	if !force {
		directMetaMu.Lock()
		if cached, ok := directMetaCache[authUser]; ok && cached != nil && time.Since(cached.FetchedAt) < directBootstrapTTL && cached.XSRFToken != "" {
			cp := *cached
			directMetaMu.Unlock()
			return &cp, nil
		}
		directMetaMu.Unlock()
	}

	pageURL := GeminiAppURLFor(authUser)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	applyStandardGeminiHeaders(req, bundle, "https://gemini.google.com", authUser)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Site", "none")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("bootstrap GET %s: %w", pageURL, err)
	}
	defer resp.Body.Close()

	finalURL := strings.ToLower(resp.Request.URL.String())
	if isHumanGateURL(finalURL) {
		return nil, ErrWebLoginRequired
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bootstrap HTTP %d from %s", resp.StatusCode, pageURL)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read bootstrap HTML: %w", err)
	}
	html := string(bodyBytes)

	meta := &directSessionMeta{
		AuthUser:  authUser,
		FetchedAt: time.Now(),
	}
	if m := rePageSNlM0e.FindStringSubmatch(html); len(m) > 1 {
		meta.XSRFToken = m[1]
	}
	if m := rePageBuild.FindStringSubmatch(html); len(m) > 1 {
		meta.BuildID = m[1]
	}
	if m := rePageSID.FindStringSubmatch(html); len(m) > 1 {
		meta.SessionID = m[1]
	}
	if m := rePageEmail.FindStringSubmatch(html); len(m) > 1 {
		meta.Email = strings.TrimSpace(m[1])
	}
	if m := rePagePushID.FindStringSubmatch(html); len(m) > 1 {
		meta.PushID = m[1]
	} else if m := rePageFeed.FindStringSubmatch(html); len(m) > 1 {
		meta.PushID = m[1]
	}
	if meta.XSRFToken == "" {
		return nil, errors.New("session not authenticated (missing XSRF token in /app response)")
	}
	meta.SmartModelID, meta.FastModelIDs = parseBootstrapModelCatalog(html)

	directMetaMu.Lock()
	cp := *meta
	directMetaCache[authUser] = &cp
	directMetaMu.Unlock()
	return meta, nil
}

// ProbeQuotaDirect fetches real-time structured quota metrics for a single authUser slot via
// Gemini Web's batchexecute usage RPC (sub-second, zero headless browser navigation).
func ProbeQuotaDirect(ctx context.Context, client *http.Client, bundle *WebCookieBundle, authUser int, knownEmail, knownPlan string) (*WebQuota, error) {
	if client == nil {
		client = directHTTP
	}
	meta, err := fetchDirectBootstrap(ctx, client, bundle, authUser, false)
	if err != nil {
		return nil, err
	}

	base := geminiBasePathForUser(authUser)
	qVals := url.Values{}
	qVals.Set("rpcids", rpcUsageID)
	if meta.BuildID != "" {
		qVals.Set("bl", meta.BuildID)
	}
	if meta.SessionID != "" {
		qVals.Set("f.sid", meta.SessionID)
	}
	qVals.Set("hl", "en")
	qVals.Set("rt", "c")
	endpoint := base + "/_/BardChatUi/data/batchexecute?" + qVals.Encode()

	form := url.Values{}
	form.Set("f.req", fmt.Sprintf(`[[[%q,"[]",null,"generic"]]]`, rpcUsageID))
	form.Set("at", meta.XSRFToken)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	applyStandardGeminiHeaders(req, bundle, "https://gemini.google.com", authUser)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	req.Header.Set("X-Same-Domain", "1")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("usage RPC request: %w", err)
	}
	defer resp.Body.Close()
	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return nil, fmt.Errorf("read usage RPC body: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		invalidateDirectMeta(authUser)
		return nil, fmt.Errorf("usage RPC rejected with HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("usage RPC returned HTTP %d", resp.StatusCode)
	}

	email := strings.TrimSpace(knownEmail)
	if email == "" {
		email = meta.Email
	}
	q, err := parseUsageRPCPayload(string(rawBytes), authUser, email, knownPlan, nowUnix())
	if err != nil {
		return nil, err
	}
	return q, nil
}

// extractRPCInnerPayload extracts the inner JSON string for a given rpcID from a batchexecute response.
func extractRPCInnerPayload(raw string, rpcID string) (string, error) {
	cleaned := strings.TrimPrefix(raw, ")]}'")
	for _, line := range strings.Split(cleaned, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[[") {
			continue
		}
		var outer []any
		if err := json.Unmarshal([]byte(line), &outer); err != nil {
			continue
		}
		for _, item := range outer {
			row, ok := item.([]any)
			if !ok || len(row) < 3 {
				continue
			}
			tag, _ := row[0].(string)
			id, _ := row[1].(string)
			payload, _ := row[2].(string)
			if tag == "wrb.fr" && (rpcID == "" || id == rpcID) && strings.TrimSpace(payload) != "" {
				return payload, nil
			}
		}
	}
	return "", fmt.Errorf("batchexecute response missing wrb.fr payload for %s", rpcID)
}

// parseUsageRPCPayload decodes the jSf9Qc JSON structure into agy-pro's native *WebQuota model.
// Expected inner shape: [tierInt, [[remainingVal, usedRatio, windowType, [[resetSec, resetNanos]], ...], ...], ...]
func parseUsageRPCPayload(raw string, authUser int, email, knownPlan string, now float64) (*WebQuota, error) {
	innerStr, err := extractRPCInnerPayload(raw, rpcUsageID)
	if err != nil {
		return nil, err
	}
	var root []any
	if err := json.Unmarshal([]byte(innerStr), &root); err != nil || len(root) == 0 {
		return nil, fmt.Errorf("decode usage RPC inner JSON: %w", err)
	}

	q := &WebQuota{
		Account:  strings.TrimSpace(email),
		AuthUser: authUser,
		Plan:     strings.TrimSpace(knownPlan),
		Source:   "direct_rpc",
		PageURL:  GeminiUsageURLFor(authUser),
		At:       now,
	}

	// Tier number: 1 = Free, >1 = paid (keep existing fine-grained label such as Ultra 5x/20x if known).
	if tierNum, ok := asFloat(root[0]); ok {
		tier := int(math.Round(tierNum))
		if q.Plan == "" {
			switch {
			case tier <= 1:
				q.Plan = "Free"
			case tier >= 6:
				q.Plan = "Google AI Ultra"
			default:
				q.Plan = "Google AI Pro"
			}
		}
	}

	if len(root) > 1 {
		if meters, ok := root[1].([]any); ok {
			for idx, mRaw := range meters {
				row, ok := mRaw.([]any)
				if !ok || len(row) < 2 {
					continue
				}
				usedRatio, hasRatio := asFloat(row[1])
				if !hasRatio {
					continue
				}
				var usedPct float64
				if usedRatio >= 0 && usedRatio <= 1.0001 {
					usedPct = math.Round(usedRatio * 100.0)
				} else {
					usedPct = clampPct(usedRatio)
				}
				remPct := clampPct(100.0 - usedPct)

				var resetAt float64
				if len(row) > 3 {
					resetAt = findResetEpochSec(row[3], now)
				}
				resetText := formatResetTimeLocal(resetAt)

				// Identify window bucket: either by reset horizon (>12h => weekly) or slot index.
				window := "5h"
				label := "5-Hour Window"
				if resetAt > now+12*3600 {
					window = "weekly"
					label = "Weekly Limit"
				} else if idx > 0 && q.H5Rem != nil && q.D7Rem == nil {
					window = "weekly"
					label = "Weekly Limit"
				}
				if len(row) > 2 {
					if wt, ok := asFloat(row[2]); ok {
						// Explicit window code fallback when reset timestamp isn't far out.
						if int(wt) == 2 && window == "5h" && q.H5Rem != nil {
							window = "weekly"
							label = "Weekly Limit"
						}
					}
				}

				uCopy, rCopy := usedPct, remPct
				bucket := QuotaBucket{
					Label:     label,
					Window:    window,
					RemPct:    &rCopy,
					UsedPct:   &uCopy,
					ResetText: resetText,
					ResetAt:   resetAt,
				}
				q.Buckets = append(q.Buckets, bucket)
				if window == "5h" && q.H5Rem == nil {
					q.H5Rem = &rCopy
					q.H5Used = &uCopy
					q.H5ResetText = resetText
					q.H5ResetAt = resetAt
				} else if window == "weekly" && q.D7Rem == nil {
					q.D7Rem = &rCopy
					q.D7Used = &uCopy
					q.D7ResetText = resetText
					q.D7ResetAt = resetAt
				}
			}
		}
	}

	if q.H5Rem == nil && q.D7Rem == nil && q.Plan == "" {
		return nil, errors.New("usage RPC payload contained no recognizable quota fields")
	}
	return q, nil
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// findResetEpochSec recursively walks a nested JSON fragment to locate a Unix epoch timestamp
// representing a future reset time (within 14 days of now).
func findResetEpochSec(v any, now float64) float64 {
	switch x := v.(type) {
	case float64:
		if x > now-3600 && x < now+14*86400 {
			return x
		}
	case []any:
		for _, item := range x {
			if ts := findResetEpochSec(item, now); ts > 0 {
				return ts
			}
		}
	}
	return 0
}

func formatResetTimeLocal(resetAt float64) string {
	if resetAt <= 0 {
		return ""
	}
	t := time.Unix(int64(resetAt), 0).Local()
	now := time.Now().Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return "Resets " + t.Format("15:04")
	}
	return "Resets " + t.Format("Jan 2 15:04")
}

// tryProbeAllQuotasDirect attempts a fast sub-second HTTP RPC quota sweep across already-known
// account slots before resorting to full CDP browser navigation.
func tryProbeAllQuotasDirect(ctx context.Context, opts QuotaProbeOptions) ([]*WebQuota, bool) {
	if webEngineMode() == "cdp" || opts.Store == nil || strings.TrimSpace(opts.CDPURL) != "" {
		return nil, false
	}
	st := opts.Store.LoadState()
	if len(st.Accounts) == 0 {
		return nil, false
	}
	bundle, err := EnsureSessionCookies(ctx, opts.Store, "", false)
	if err != nil || !bundle.HasAuthCookies() {
		return nil, false
	}

	targets := st.Accounts
	if opts.SingleSlot != nil {
		slot := *opts.SingleSlot
		var filtered []*WebQuota
		for _, a := range st.Accounts {
			if a != nil && a.AuthUser == slot {
				filtered = append(filtered, a)
				break
			}
		}
		if len(filtered) == 0 {
			filtered = []*WebQuota{{AuthUser: slot}}
		}
		targets = filtered
	}

	results := make([]*WebQuota, 0, len(targets))
	for _, existing := range targets {
		if existing == nil {
			continue
		}
		q, pErr := ProbeQuotaDirect(ctx, directHTTP, bundle, existing.AuthUser, existing.Account, existing.Plan)
		if pErr != nil {
			return nil, false
		}
		// Preserve existing active cooldown/banner metadata when still relevant.
		if q.Account == "" {
			q.Account = existing.Account
		}
		if q.Plan == "" {
			q.Plan = existing.Plan
		}
		results = append(results, q)
	}
	if len(results) == 0 {
		return nil, false
	}
	if opts.SingleSlot != nil {
		_ = opts.Store.RecordQuota(results[0])
	} else {
		_ = opts.Store.ReplaceAccounts(results)
	}
	return results, true
}
