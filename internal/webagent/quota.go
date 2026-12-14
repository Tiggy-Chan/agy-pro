package webagent

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const GeminiUsageURL = "https://gemini.google.com/usage"

// GeminiUsageURLFor returns the Google multi-account usage URL for slot index authUser (/u/0/usage, /u/1/usage...).
func GeminiUsageURLFor(authUser int) string {
	if authUser <= 0 {
		return "https://gemini.google.com/u/0/usage"
	}
	return fmt.Sprintf("https://gemini.google.com/u/%d/usage", authUser)
}

// GeminiAppURLFor returns the Gemini Web chat URL for slot index authUser.
func GeminiAppURLFor(authUser int) string {
	if authUser <= 0 {
		return GeminiAppURL
	}
	return fmt.Sprintf("https://gemini.google.com/u/%d/app", authUser)
}

// GeminiDevModeURLFor returns the Gemini Developer Mode URL for slot index authUser.
func GeminiDevModeURLFor(authUser int) string {
	if authUser <= 0 {
		return GeminiDevModeURL
	}
	return fmt.Sprintf("https://gemini.google.com/u/%d/devmode", authUser)
}

// NeedsAutoRefresh returns true when cached web quotas are missing or older than WebQuotaAutoStaleSec.
func NeedsAutoRefresh(st *WebState, now float64) bool {
	if st == nil || len(st.Accounts) == 0 {
		return true
	}
	sum := SummarizePool(st.Accounts, now)
	if sum.OldestAt <= 0 {
		return true
	}
	return now-sum.OldestAt >= WebQuotaAutoStaleSec
}

// QuotaProbeOptions configures a live Gemini Web quota probe over local Chrome CDP.
type QuotaProbeOptions struct {
	CDPURL      string
	Timeout     time.Duration
	Store       *Store
	MaxAccounts int // max /u/0..N slots to sweep (default MaxWebAuthUsers)
	SingleSlot  *int
}

type usageDOMSnapshot struct {
	URL           string        `json:"url"`
	Title         string        `json:"title"`
	Account       string        `json:"account"`
	PlanHint      string        `json:"plan_hint"`
	BodyText      string        `json:"body_text"`
	ProgressHints []progressDOM `json:"progress_hints"`
}

type progressDOM struct {
	Label    string  `json:"label"`
	ValueNow float64 `json:"value_now"`
	ValueMax float64 `json:"value_max"`
	HasValue bool    `json:"has_value"`
	WidthPct float64 `json:"width_pct"`
	HasWidth bool    `json:"has_width"`
}

const jsExtractUsagePage = `(function() {
  const url = location.href || "";
  const title = document.title || "";
  let account = "";
  const acctSelectors = [
    'a[aria-label*="@"]',
    'button[aria-label*="@"]',
    'img[alt*="@"]',
    '[data-email]'
  ];
  for (const sel of acctSelectors) {
    const el = document.querySelector(sel);
    if (!el) continue;
    const cand = el.getAttribute("data-email") || el.getAttribute("aria-label") || el.getAttribute("alt") || "";
    const m = cand.match(/[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/);
    if (m) { account = m[0]; break; }
  }
  const progress_hints = [];
  const bars = document.querySelectorAll('[role="progressbar"], progress, mat-progress-bar');
  for (const b of bars) {
    const container = b.closest('section, article, li, tr, div') || b.parentElement;
    const label = ((b.getAttribute("aria-label") || "") + " " + (container ? container.innerText || "" : "")).replace(/\s+/g, " ").trim().slice(0, 180);
    const rawNow = b.getAttribute("aria-valuenow") ?? b.getAttribute("value");
    const rawMax = b.getAttribute("aria-valuemax") ?? b.getAttribute("max") ?? "100";
    let hasValue = false, valNow = 0, valMax = 100;
    if (rawNow !== null && rawNow !== "" && !isNaN(Number(rawNow))) {
      hasValue = true;
      valNow = Number(rawNow);
      valMax = Number(rawMax) || 100;
    }
    let hasWidth = false, widthPct = 0;
    const styleW = (b.style && b.style.width) || "";
    const wm = styleW.match(/(\d+(?:\.\d+)?)%/);
    if (wm) { hasWidth = true; widthPct = Number(wm[1]); }
    progress_hints.push({ label, value_now: valNow, value_max: valMax, has_value: hasValue, width_pct: widthPct, has_width: hasWidth });
  }
  let plan_hint = "";
  const badgeEls = document.querySelectorAll('[data-test-id*="badge"], [class*="badge"], [class*="tier"], [class*="plan"], header span, header a');
  for (const el of badgeEls) {
    const t = (el.innerText || el.getAttribute("aria-label") || "").trim();
    if (/^(ultra(\s*(5x|20x))?|pro|ai\s+pro|ai\s+ultra(\s*(5x|20x))?)$/i.test(t)) {
      plan_hint = t;
      break;
    }
  }
  const body_text = (document.body ? document.body.innerText : "").slice(0, 16000);
  return { url, title, account, plan_hint, body_text, progress_hints };
})()`

// ProbeAllWebQuotas silently ensures a CDP session (reusing any open browser or launching a
// detached headless Chrome with the user's saved profile), sweeps Google multi-account slots
// /u/0/usage .. /u/N/usage until wrap-around or sign-out, and persists all discovered accounts.
func ProbeAllWebQuotas(ctx context.Context, opts QuotaProbeOptions) ([]*WebQuota, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 35 * time.Second
	}
	pCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Fast path: query structured usage RPC directly over HTTP when accounts & cookies are already cached.
	if directResults, ok := tryProbeAllQuotasDirect(pCtx, opts); ok && len(directResults) > 0 {
		return directResults, nil
	}

	cdpURL, _, err := EnsureCDP(pCtx, opts.Store, opts.CDPURL)
	if err != nil {
		return nil, err
	}

	maxSlots := opts.MaxAccounts
	if maxSlots <= 0 {
		maxSlots = MaxWebAuthUsers
	}
	if opts.SingleSlot != nil {
		maxSlots = 1
	}

	startSlot := 0
	if opts.SingleSlot != nil && *opts.SingleSlot >= 0 {
		startSlot = *opts.SingleSlot
	}
	firstURL := GeminiUsageURLFor(startSlot)

	target, created, err := FindOrOpenTarget(pCtx, cdpURL, func(u string) bool {
		return strings.Contains(strings.ToLower(u), "gemini.google.com") && strings.Contains(strings.ToLower(u), "/usage")
	}, firstURL)
	if err != nil {
		return nil, err
	}

	sess, err := DialCDP(pCtx, target.WebSocketDebuggerURL)
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	_, _ = sess.Call(pCtx, "Page.enable", nil)

	seenEmails := map[string]bool{}
	var results []*WebQuota

	for i := 0; i < maxSlots; i++ {
		slot := startSlot + i
		slotURL := GeminiUsageURLFor(slot)
		if i > 0 || !created {
			if err := sess.Navigate(pCtx, slotURL); err != nil {
				break
			}
		}

		snap, ok := waitForUsageSnapshot(pCtx, sess, slot, i == 0)
		if !ok {
			if i == 0 {
				q := &WebQuota{
					AuthUser: slot,
					Source:   "usage_page",
					PageURL:  snap.URL,
					At:       nowUnix(),
					Error:    "timed out loading gemini.google.com/usage",
				}
				results = append(results, q)
			}
			break
		}

		lowURL := strings.ToLower(snap.URL)
		if isHumanGateURL(lowURL) || isHumanGateText(snap.BodyText) {
			if i == 0 {
				q := &WebQuota{
					Account:    snap.Account,
					AuthUser:   slot,
					Source:     "usage_page",
					PageURL:    snap.URL,
					NeedsHuman: true,
					At:         nowUnix(),
					Error:      "sign in or complete verification via `agy-pro web login`, then retry",
				}
				if opts.Store != nil {
					_ = opts.Store.RecordQuota(q)
				}
				return []*WebQuota{q}, nil
			}
			// Slot N > 0 redirected to sign-in -> we've swept every signed-in Google account!
			break
		}

		// Google redirects out-of-range /u/N/usage back to /u/0/usage. Stop immediately on wrap-around.
		if i > 0 && redirectedToLowerSlot(lowURL, slot) {
			break
		}

		q := ParseUsagePageText(snap.BodyText, snap.URL, snap.Account, snap.ProgressHints, nowUnix())
		if q.Plan == "" && snap.PlanHint != "" {
			q.Plan = detectWebSubscriptionPlan(snap.PlanHint)
		}
		q.AuthUser = slot
		normEmail := strings.ToLower(strings.TrimSpace(q.Account))
		if i > 0 {
			if normEmail != "" && seenEmails[normEmail] {
				break
			}
			if normEmail == "" && len(results) > 0 && q.RawExcerpt == results[0].RawExcerpt {
				break
			}
		}
		if normEmail != "" {
			seenEmails[normEmail] = true
		}
		results = append(results, q)
	}

	if opts.Store != nil && len(results) > 0 {
		if opts.SingleSlot != nil {
			_ = opts.Store.RecordQuota(results[0])
		} else {
			_ = opts.Store.ReplaceAccounts(results)
		}
		// Refresh local cookie snapshot opportunistically while Chrome is already open.
		cCtx, cCancel := context.WithTimeout(context.Background(), 4*time.Second)
		_, _ = CaptureBrowserCookies(cCtx, opts.Store, cdpURL)
		cCancel()
	}
	return results, nil
}

// ProbeWebQuota probes all signed-in Gemini Web slots and returns the primary/active account snapshot.
func ProbeWebQuota(ctx context.Context, opts QuotaProbeOptions) (*WebQuota, error) {
	list, err := ProbeAllWebQuotas(ctx, opts)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("no Gemini Web account discovered")
	}
	return list[0], nil
}

func waitForUsageSnapshot(ctx context.Context, sess *CDPSession, expectedSlot int, firstLoad bool) (usageDOMSnapshot, bool) {
	waitDur := 8 * time.Second
	if firstLoad {
		waitDur = 12 * time.Second
	}
	started := time.Now()
	deadline := started.Add(waitDur)
	var snap usageDOMSnapshot
	for time.Now().Before(deadline) {
		if err := sess.EvalJSON(ctx, jsExtractUsagePage, &snap); err == nil {
			lowURL := strings.ToLower(snap.URL)
			if isHumanGateURL(lowURL) || isHumanGateText(snap.BodyText) {
				return snap, true
			}
			// Allow a brief grace period after Page.navigate so the previous /u/0/usage document
			// has time to unload before declaring out-of-range wrap-around on slot > 0.
			if expectedSlot > 0 && redirectedToLowerSlot(lowURL, expectedSlot) {
				if time.Since(started) >= 1500*time.Millisecond {
					return snap, true
				}
			} else if looksLikeLoadedUsagePage(snap.BodyText, snap.ProgressHints) {
				return snap, true
			}
		}
		select {
		case <-ctx.Done():
			return snap, snap.URL != ""
		case <-time.After(450 * time.Millisecond):
		}
	}
	return snap, snap.URL != "" || snap.BodyText != ""
}

var authUserPathRe = regexp.MustCompile(`/u/(\d+)/`)

func redirectedToLowerSlot(lowURL string, requestedSlot int) bool {
	if requestedSlot <= 0 {
		return false
	}
	if m := authUserPathRe.FindStringSubmatch(lowURL); len(m) == 2 {
		if got, err := strconv.Atoi(m[1]); err == nil && got != requestedSlot {
			return true
		}
	}
	// If Google stripped /u/N/ entirely back to bare /usage on slot > 0, that's slot 0.
	if strings.Contains(lowURL, "gemini.google.com/usage") && !strings.Contains(lowURL, "/u/") {
		return true
	}
	return false
}

func looksLikeLoadedUsagePage(body string, hints []progressDOM) bool {
	if len(strings.TrimSpace(body)) > 40 {
		for _, h := range hints {
			// Ignore indeterminate loading spinners/bars (e.g. mat-progress-bar with no value/width).
			if h.HasValue || h.HasWidth {
				return true
			}
		}
	}
	low := strings.ToLower(body)
	return (strings.Contains(low, "usage") || strings.Contains(body, "用量") || strings.Contains(body, "限额")) &&
		(strings.Contains(low, "5-hour") || strings.Contains(low, "5 hour") ||
			strings.Contains(low, "weekly") || strings.Contains(low, "limit") || strings.Contains(low, "%") ||
			strings.Contains(body, "小时") || strings.Contains(body, "每周"))
}

var (
	emailExtractRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	pctWithWordRe  = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*%\s*(remaining|left|available|used|consumed|剩余|可用|已用|已使用)?`)
	wordWithPctRe  = regexp.MustCompile(`(?i)(remaining|left|available|used|consumed|剩余|可用|已用|已使用)\s*[:：]?\s*(\d+(?:\.\d+)?)\s*%`)
	relDurationRe  = regexp.MustCompile(`(?i)(?:resets?\s+in|refreshes?\s+in|in)\s+(?:(\d+)\s*(?:d|day|days)\s*)?(?:(\d+)\s*(?:h|hr|hrs|hour|hours)\s*)?(?:(\d+)\s*(?:m|min|mins|minute|minutes))?`)
	zhRelDurRe     = regexp.MustCompile(`(?:(\d+)\s*天\s*)?(?:(\d+)\s*小时\s*)?(?:(\d+)\s*分钟)?\s*(?:后)?(?:重置|刷新|恢复)`)
	resetPhraseRe  = regexp.MustCompile(`(?i)((?:resets?|refreshes?|renews?|available again|重置|刷新|恢复)[^\n\r]{0,60})`)
)

// ParseUsagePageText parses real-time Gemini Web usage metrics from rendered text and
// DOM progressbar hints across English and Chinese UI locales.
func ParseUsagePageText(bodyText, pageURL, accountHint string, hints []progressDOM, now float64) *WebQuota {
	q := &WebQuota{
		Account: strings.TrimSpace(accountHint),
		Source:  "usage_page",
		PageURL: pageURL,
		At:      now,
	}
	if q.Account == "" {
		if m := emailExtractRe.FindString(bodyText); m != "" {
			q.Account = m
		}
	}

	q.Plan = detectWebSubscriptionPlan(bodyText)

	if banner := ParseLimitBanner(bodyText); banner != "" {
		q.LimitBanner = banner
		q.ModelLimited = true
	}

	rawLines := strings.Split(strings.ReplaceAll(bodyText, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, ln := range rawLines {
		t := strings.TrimSpace(ln)
		if t != "" {
			lines = append(lines, t)
		}
	}

	assignWindow := func(win string, remPct float64, resetText string, resetAt float64, label string) {
		rem := math.Round(clampPct(remPct)*10) / 10
		used := math.Round((100.0-rem)*10) / 10
		b := QuotaBucket{
			Label:     label,
			Window:    win,
			RemPct:    floatPtr(rem),
			UsedPct:   floatPtr(used),
			ResetText: resetText,
			ResetAt:   resetAt,
		}
		q.Buckets = appendUniqueBucket(q.Buckets, b)
		switch win {
		case "5h":
			if q.H5Rem == nil {
				q.H5Rem = floatPtr(rem)
				q.H5Used = floatPtr(used)
				q.H5ResetText = resetText
				q.H5ResetAt = resetAt
			}
		case "weekly":
			if q.D7Rem == nil {
				q.D7Rem = floatPtr(rem)
				q.D7Used = floatPtr(used)
				q.D7ResetText = resetText
				q.D7ResetAt = resetAt
			}
		}
	}

	for i := 0; i < len(lines); i++ {
		win, label := classifyQuotaWindow(lines[i])
		if win == "" {
			continue
		}
		var chunkParts []string
		chunkParts = append(chunkParts, lines[i])
		for j := i + 1; j < len(lines) && j <= i+3; j++ {
			if nextWin, _ := classifyQuotaWindow(lines[j]); nextWin != "" && nextWin != win {
				break
			}
			chunkParts = append(chunkParts, lines[j])
		}
		chunk := strings.Join(chunkParts, " | ")
		remPct, hasPct := extractRemainingPct(chunk)
		resetText, resetAt := extractResetInfo(chunk, now)
		if hasPct {
			assignWindow(win, remPct, resetText, resetAt, label)
		} else if resetText != "" {
			if win == "5h" && q.H5ResetText == "" {
				q.H5ResetText = resetText
				q.H5ResetAt = resetAt
			} else if win == "weekly" && q.D7ResetText == "" {
				q.D7ResetText = resetText
				q.D7ResetAt = resetAt
			}
		}
	}

	for _, h := range hints {
		var pct float64
		var ok bool
		if h.HasValue && h.ValueMax > 0 {
			pct = (h.ValueNow / h.ValueMax) * 100.0
			ok = true
		} else if h.HasWidth {
			pct = h.WidthPct
			ok = true
		}
		if !ok {
			continue
		}
		win, label := classifyQuotaWindow(h.Label)
		if win == "" {
			if q.H5Rem == nil {
				win, label = "5h", "5-Hour Window"
			} else if q.D7Rem == nil {
				win, label = "weekly", "Weekly Limit"
			} else {
				continue
			}
		}
		rem := pct
		lowLbl := strings.ToLower(h.Label)
		if strings.Contains(lowLbl, "used") || strings.Contains(lowLbl, "consumed") || strings.Contains(h.Label, "已用") || strings.Contains(h.Label, "已使用") {
			rem = 100.0 - pct
		}
		resetText, resetAt := extractResetInfo(h.Label, now)
		if win == "5h" && resetText == "" {
			resetText, resetAt = q.H5ResetText, q.H5ResetAt
		} else if win == "weekly" && resetText == "" {
			resetText, resetAt = q.D7ResetText, q.D7ResetAt
		}
		assignWindow(win, rem, resetText, resetAt, label)
	}

	excerpt := strings.Join(lines, " · ")
	q.RawExcerpt = truncateStr(excerpt, 360)

	if q.H5Rem == nil && q.D7Rem == nil && len(q.Buckets) == 0 {
		if q.ModelLimited {
			q.H5Rem = floatPtr(0)
			q.H5Used = floatPtr(100)
		} else if strings.TrimSpace(bodyText) == "" {
			q.Error = "usage page returned empty content (check Chrome session)"
		} else {
			q.Error = "could not parse percentage meters from gemini.google.com/usage (see raw_excerpt)"
		}
	}
	return q
}

var (
	ultra20xRe = regexp.MustCompile(`(?i)\bultra\b[^\n]{0,20}\b20x\b|\b20x\b[^\n]{0,20}\bultra\b`)
	ultra5xRe  = regexp.MustCompile(`(?i)\bultra\b[^\n]{0,20}\b5x\b|\b5x\b[^\n]{0,20}\bultra\b`)
	proBadgeRe = regexp.MustCompile(`(?im)^\s*(?:google\s+ai\s+pro|ai\s+pro|pro|gemini\s+advanced|专业版)\s*$`)
	ultraWordRe = regexp.MustCompile(`(?im)^\s*(?:google\s+ai\s+ultra|ai\s+ultra|ultra)\s*$`)
)

// detectWebSubscriptionPlan distinguishes Google AI subscription tiers
// (Pro, Ultra, Ultra 5x, Ultra 20x, Free) independently of chat model selection.
// Standalone badge lines take precedence over body text so promotional upsell copy
// (e.g. "使用 AI Ultra，用量限额更高" or "Upgrade to Google AI Ultra") never misclassifies Pro accounts.
func detectWebSubscriptionPlan(text string) string {
	// 1. Check standalone badge lines first (highest confidence).
	if ultra20xRe.MatchString(text) && !isUpsellOnlyMatch(text, ultra20xRe) {
		return "Google AI Ultra 20x"
	}
	if ultra5xRe.MatchString(text) && !isUpsellOnlyMatch(text, ultra5xRe) {
		return "Google AI Ultra 5x"
	}
	if ultraWordRe.MatchString(text) {
		return "Google AI Ultra"
	}
	if proBadgeRe.MatchString(text) {
		return "Google AI Pro"
	}

	// 2. Strip promotional upsell lines before falling back to substring matching.
	filtered := stripUpsellLines(text)
	low := strings.ToLower(filtered)
	switch {
	case ultra20xRe.MatchString(filtered):
		return "Google AI Ultra 20x"
	case ultra5xRe.MatchString(filtered):
		return "Google AI Ultra 5x"
	case strings.Contains(low, "google ai ultra") || strings.Contains(low, "ai ultra") || strings.Contains(low, "gemini ultra"):
		return "Google AI Ultra"
	case strings.Contains(low, "google ai pro") || strings.Contains(low, "ai pro") || strings.Contains(low, "gemini advanced") || strings.Contains(filtered, "专业版"):
		return "Google AI Pro"
	case strings.Contains(low, "free plan") || strings.Contains(filtered, "免费版"):
		return "Free"
	default:
		return ""
	}
}

func isUpsellLine(line string) bool {
	low := strings.ToLower(strings.TrimSpace(line))
	if low == "" {
		return false
	}
	return strings.Contains(low, "upgrade") ||
		strings.Contains(low, "get google ai") ||
		strings.Contains(low, "try google ai") ||
		strings.Contains(low, "unlock higher") ||
		strings.Contains(line, "升级") ||
		strings.Contains(line, "使用 AI Ultra") ||
		strings.Contains(line, "使用 ai ultra") ||
		strings.Contains(line, "获取更") ||
		strings.Contains(line, "解锁更")
}

func isUpsellOnlyMatch(text string, re *regexp.Regexp) bool {
	matched := false
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if re.MatchString(raw) {
			matched = true
			if !isUpsellLine(raw) {
				return false
			}
		}
	}
	return matched
}

func stripUpsellLines(text string) string {
	var kept []string
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if isUpsellLine(raw) {
			continue
		}
		kept = append(kept, raw)
	}
	return strings.Join(kept, "\n")
}

// IsDowngradeBanner reports whether a page notice or reply excerpt indicates Gemini Web
// silently fell back / downgraded from a flagship Pro/Neon model to a lower-tier fast model
// due to server congestion or quota exhaustion.
func IsDowngradeBanner(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	low := strings.ToLower(text)
	for _, pat := range []string{
		"switched to flash",
		"switched to hydrogen",
		"switched to fast",
		"using a faster model",
		"temporarily using flash",
		"temporarily using hydrogen",
		"temporarily using a faster",
		"fell back to flash",
		"fell back to fast",
		"due to high demand",
		"experiencing high demand",
		"high demand right now",
		"已切换至快速",
		"已切换到快速",
		"已切换至 hydrogen",
		"已切换至 flash",
		"已自动切换",
		"暂时使用较快",
		"因流量较高",
		"因需求较高",
		"模型拥堵",
		"当前使用人数较多",
	} {
		if strings.Contains(low, pat) || strings.Contains(text, pat) {
			return true
		}
	}
	return false
}

// ParseLimitBanner detects Gemini Web rate-limit or model-fallback banners passively from page text.
func ParseLimitBanner(text string) string {
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		ln := strings.TrimSpace(raw)
		if ln == "" || len(ln) > 220 {
			continue
		}
		low := strings.ToLower(ln)
		if strings.Contains(low, "reached your limit") ||
			strings.Contains(low, "usage limit reached") ||
			strings.Contains(low, "you've hit your limit") ||
			strings.Contains(low, "limit for gemini") ||
			IsDowngradeBanner(ln) ||
			strings.Contains(ln, "已达到上限") ||
			strings.Contains(ln, "已达使用限额") ||
			strings.Contains(ln, "达到限额") {
			return ln
		}
	}
	return ""
}

func classifyQuotaWindow(line string) (win string, label string) {
	low := strings.ToLower(line)
	switch {
	case strings.Contains(low, "5-hour") || strings.Contains(low, "5 hour") || strings.Contains(low, "five hour") ||
		strings.Contains(low, "current window") || strings.Contains(low, "current usage") ||
		strings.Contains(line, "5 小时") || strings.Contains(line, "5小时") || strings.Contains(line, "当前窗口") || strings.Contains(line, "当前用量"):
		return "5h", "5-Hour Window"
	case strings.Contains(low, "weekly") || strings.Contains(low, "7-day") || strings.Contains(low, "7 day") ||
		strings.Contains(line, "每周") || strings.Contains(line, "周限额") || strings.Contains(line, "本周"):
		return "weekly", "Weekly Limit"
	case strings.Contains(low, "daily") || strings.Contains(low, "24-hour") || strings.Contains(line, "每日"):
		return "daily", "Daily Limit"
	case strings.Contains(low, "deep research") && strings.Contains(line, "%"):
		return "other", "Deep Research"
	case (strings.Contains(low, "gemini pro") || strings.Contains(low, "thinking")) && strings.Contains(line, "%"):
		return "other", strings.TrimSpace(truncateStr(line, 40))
	default:
		return "", ""
	}
}

func extractRemainingPct(text string) (float64, bool) {
	if m := wordWithPctRe.FindStringSubmatch(text); len(m) == 3 {
		v, err := strconv.ParseFloat(m[2], 64)
		if err == nil && v >= 0 && v <= 100 {
			w := strings.ToLower(m[1])
			if isUsedWord(w) {
				return 100.0 - v, true
			}
			return v, true
		}
	}
	if m := pctWithWordRe.FindStringSubmatch(text); len(m) >= 2 {
		v, err := strconv.ParseFloat(m[1], 64)
		if err == nil && v >= 0 && v <= 100 {
			w := strings.ToLower(strings.TrimSpace(m[2]))
			if isUsedWord(w) {
				return 100.0 - v, true
			}
			if w == "" {
				low := strings.ToLower(text)
				if (strings.Contains(low, "used") || strings.Contains(low, "consumed") || strings.Contains(text, "已用") || strings.Contains(text, "已使用")) &&
					!(strings.Contains(low, "remaining") || strings.Contains(low, "left") || strings.Contains(text, "剩余")) {
					return 100.0 - v, true
				}
			}
			return v, true
		}
	}
	return 0, false
}

func isUsedWord(w string) bool {
	switch w {
	case "used", "consumed", "已用", "已使用":
		return true
	default:
		return false
	}
}

func extractResetInfo(text string, now float64) (string, float64) {
	resetText := ""
	if m := resetPhraseRe.FindStringSubmatch(text); len(m) >= 2 {
		resetText = strings.TrimSpace(strings.Split(m[1], "|")[0])
	}
	var dur time.Duration
	if m := relDurationRe.FindStringSubmatch(text); len(m) == 4 {
		dur = parseDHM(m[1], m[2], m[3])
	} else if m := zhRelDurRe.FindStringSubmatch(text); len(m) == 4 {
		dur = parseDHM(m[1], m[2], m[3])
	}
	var resetAt float64
	if dur > 0 {
		resetAt = now + dur.Seconds()
		if resetText == "" {
			resetText = fmt.Sprintf("in %s", dur.Round(time.Minute))
		}
	}
	return resetText, resetAt
}

func parseDHM(dStr, hStr, mStr string) time.Duration {
	var total time.Duration
	if d, err := strconv.Atoi(dStr); err == nil && d > 0 {
		total += time.Duration(d) * 24 * time.Hour
	}
	if h, err := strconv.Atoi(hStr); err == nil && h > 0 {
		total += time.Duration(h) * time.Hour
	}
	if m, err := strconv.Atoi(mStr); err == nil && m > 0 {
		total += time.Duration(m) * time.Minute
	}
	return total
}

func appendUniqueBucket(buckets []QuotaBucket, b QuotaBucket) []QuotaBucket {
	for i := range buckets {
		if buckets[i].Window == b.Window && buckets[i].Label == b.Label {
			return buckets
		}
	}
	return append(buckets, b)
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func isHumanGateURL(lowURL string) bool {
	return strings.Contains(lowURL, "accounts.google.com") ||
		strings.Contains(lowURL, "signin") ||
		strings.Contains(lowURL, "servicelogin") ||
		strings.Contains(lowURL, "consent.google.com") ||
		strings.Contains(lowURL, "sorry/index")
}

func isHumanGateText(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "verify it's you") ||
		strings.Contains(low, "unusual traffic") ||
		strings.Contains(low, "i'm not a robot") ||
		strings.Contains(low, "sign in to continue") ||
		strings.Contains(text, "验证您的身份") ||
		strings.Contains(text, "异常流量")
}
