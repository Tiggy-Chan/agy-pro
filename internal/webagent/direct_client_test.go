package webagent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWebCookieBundleHeaderScopingAndSAPISIDHash(t *testing.T) {
	b := &WebCookieBundle{
		UpdatedAt: nowUnix(),
		UserAgent: "Mozilla/5.0 HeadlessChrome/136.0.0.0 Safari/537.36",
		Cookies: []WebCookieEntry{
			{Name: "__Secure-1PSID", Value: "psid-val", Domain: ".google.com"},
			{Name: "SAPISID", Value: "sapi-val", Domain: ".google.com"},
			{Name: "OSID", Value: "osid-val", Domain: "gemini.google.com"},
			{Name: "__Host-1PLSID", Value: "host-val", Domain: "accounts.google.com"},
		},
	}
	if !b.HasAuthCookies() || !b.IsFresh(nowUnix(), 3600) {
		t.Fatalf("expected bundle to be authenticated and fresh")
	}
	if strings.Contains(b.EffectiveUserAgent(), "HeadlessChrome") {
		t.Fatalf("expected HeadlessChrome normalized out of UA: %q", b.EffectiveUserAgent())
	}

	geminiHdr := b.BuildHeader("gemini.google.com")
	if !strings.Contains(geminiHdr, "OSID=osid-val") || !strings.Contains(geminiHdr, "__Secure-1PSID=psid-val") {
		t.Fatalf("expected gemini header to include OSID and __Secure-1PSID, got %q", geminiHdr)
	}
	if strings.Contains(geminiHdr, "__Host-1PLSID") {
		t.Fatalf("expected accounts-only cookie excluded from gemini header, got %q", geminiHdr)
	}

	mediaHdr := b.BuildHeader("lh3.googleusercontent.com")
	if strings.Contains(mediaHdr, "OSID=") || strings.Contains(mediaHdr, "__Host-1PLSID") {
		t.Fatalf("expected host-scoped cookies excluded from media edge header, got %q", mediaHdr)
	}
	if !strings.Contains(mediaHdr, "SAPISID=sapi-val") || !strings.Contains(mediaHdr, "__Secure-1PSID=psid-val") {
		t.Fatalf("expected core google cookies preserved for media edge, got %q", mediaHdr)
	}

	hash := ComputeSAPISIDHash("sapi-val", "https://gemini.google.com", 1700000000)
	if !strings.HasPrefix(hash, "SAPISIDHASH 1700000000_") || len(hash) != len("SAPISIDHASH 1700000000_")+40 {
		t.Fatalf("unexpected SAPISIDHASH format: %q", hash)
	}
}

func TestParseUsageRPCPayload(t *testing.T) {
	now := float64(time.Now().Unix())
	h5Reset := now + 3*3600
	d7Reset := now + 4*86400

	innerPayload, _ := json.Marshal([]any{
		2, // paid Pro tier
		[]any{
			[]any{97, 0.03, 1, []any{[]any{h5Reset, 0}}},
			[]any{89, 0.11, 2, []any{[]any{d7Reset, 0}}},
		},
		false,
	})
	outerLine, _ := json.Marshal([]any{
		[]any{"wrb.fr", rpcUsageID, string(innerPayload)},
	})
	raw := ")]}'\n\n123\n" + string(outerLine) + "\n"

	q, err := parseUsageRPCPayload(raw, 0, "alice@gmail.com", "", now)
	if err != nil {
		t.Fatalf("parseUsageRPCPayload failed: %v", err)
	}
	if q.Plan != "Google AI Pro" || q.Source != "direct_rpc" {
		t.Fatalf("unexpected plan/source: plan=%q source=%q", q.Plan, q.Source)
	}
	if q.H5Rem == nil || *q.H5Rem != 97 || q.D7Rem == nil || *q.D7Rem != 89 {
		t.Fatalf("expected H5=97 D7=89, got H5=%v D7=%v", q.H5Rem, q.D7Rem)
	}
	if q.H5ResetAt != h5Reset || q.D7ResetAt != d7Reset {
		t.Fatalf("expected exact reset epochs preserved, got h5=%v d7=%v", q.H5ResetAt, q.D7ResetAt)
	}
}

func TestParseDirectStreamBodyNormalAndFailureFrame(t *testing.T) {
	// 1. Normal frame with conversation IDs, citation cleanup, and external source URL.
	innerOK := make([]any, 35)
	innerOK[1] = []any{"c_abcdef123456", "r_998877"}
	innerOK[4] = []any{
		[]any{"rc_112233", []any{"Paris is the capital of France.[cite: 1]\n```\nkeep[cite: 2]\n```"}},
	}
	innerOK[10] = []any{"https://example.org/france-facts"}
	innerOKBytes, _ := json.Marshal(innerOK)
	outerOK, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(innerOKBytes)}})
	resOK := parseDirectStreamBody(")]}'\n\n" + string(outerOK) + "\n")
	if resOK.ServerFailed || resOK.RateLimited {
		t.Fatalf("expected clean success frame, got %+v", resOK)
	}
	if resOK.ConvID != "c_abcdef123456" || resOK.RespID != "r_998877" || resOK.ChoiceID != "rc_112233" {
		t.Fatalf("unexpected conv tuple: %+v", resOK)
	}
	if strings.Contains(resOK.Text, "[cite: 1]") || !strings.Contains(resOK.Text, "keep[cite: 2]") {
		t.Fatalf("unexpected citation cleanup result: %q", resOK.Text)
	}
	if len(resOK.Sources) != 1 || resOK.Sources[0] != "https://example.org/france-facts" {
		t.Fatalf("expected external source extracted, got %v", resOK.Sources)
	}
	if gotURL := directConvPageURL(resOK.ConvID, 1); gotURL != "https://gemini.google.com/u/1/app/abcdef123456" {
		t.Fatalf("unexpected directConvPageURL: %q", gotURL)
	}

	// 2. Server failure frame with slot 31 set -> must flag ServerFailed even before text inspection.
	innerFail := make([]any, 35)
	innerFail[4] = []any{[]any{"rc_fail", []any{"我无法提供这方面的帮助，因为我只是一个语言模型。"}}}
	innerFail[31] = true
	innerFailBytes, _ := json.Marshal(innerFail)
	outerFail, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(innerFailBytes)}})
	resFail := parseDirectStreamBody(")]}'\n\n" + string(outerFail) + "\n")
	if !resFail.ServerFailed {
		t.Fatalf("expected ServerFailed=true when slot 31 is set, got %+v", resFail)
	}
}

func TestSmartestModelCatalogAndAntiDowngradeGuard(t *testing.T) {
	html := `{"45734007":"[[\"thinking\\u003de6fa609c3fa255c0,9d8ca3786ebdfbea\",\"fast\\u003d56fdd199312815e2,fbb127bbb056c959\"]]"}`
	smartID, fastIDs := parseBootstrapModelCatalog(html)
	if smartID != "e6fa609c3fa255c0" {
		t.Fatalf("expected smartID e6fa609c3fa255c0, got %q", smartID)
	}
	if len(fastIDs) < 2 || fastIDs[0] != "56fdd199312815e2" {
		t.Fatalf("expected fastIDs starting with 56fdd199312815e2, got %v", fastIDs)
	}

	meta := &directSessionMeta{SmartModelID: smartID, FastModelIDs: fastIDs}
	// Default (empty) and "pro"/"thinking" MUST resolve to smartest model header, never fast.
	for _, reqModel := range []string{"", "pro", "thinking"} {
		mid, hdr, wantSmart := resolveDirectModelHeader(meta, reqModel)
		if !wantSmart || mid != smartID || !strings.Contains(hdr, smartID) {
			t.Fatalf("resolveDirectModelHeader(%q) = (%q, %q, %v), want smart %q", reqModel, mid, hdr, wantSmart, smartID)
		}
	}
	// Explicit "fast" opts into low-tier fast model.
	fMid, _, fWantSmart := resolveDirectModelHeader(meta, "fast")
	if fWantSmart || fMid != "56fdd199312815e2" {
		t.Fatalf("expected explicit fast to pick fast model, got (%q, %v)", fMid, fWantSmart)
	}

	// 1. Genuine 4 Neon reply -> NOT downgraded.
	okInner := make([]any, 45)
	okInner[4] = []any{[]any{"rc_1", []any{"OK"}}}
	okInner[39] = "e6fa609c3fa255c0"
	okInner[42] = "4 Neon"
	okBytes, _ := json.Marshal(okInner)
	okOuter, _ := json.Marshal([]any{[]any{"wrb.fr", nil, string(okBytes)}})
	okParsed := parseDirectStreamBody(")]}'\n\n" + string(okOuter) + "\n")
	if okParsed.ServedModelID != "e6fa609c3fa255c0" || okParsed.ServedModelName != "4 Neon" {
		t.Fatalf("expected served model 4 Neon parsed, got id=%q name=%q", okParsed.ServedModelID, okParsed.ServedModelName)
	}
	if dg, reason := detectDirectModelDowngrade(smartID, fastIDs, okParsed); dg {
		t.Fatalf("did not expect downgrade for genuine 4 Neon reply, got: %s", reason)
	}

	// 2. Sneaky silent downgrade where display label says "4 Neon" but served ID is Hydrogen (56fdd199312815e2) -> MUST REJECT.
	sneaky := &directStreamReply{ServedModelID: "56fdd199312815e2", ServedModelName: "4 Neon", Text: "OK"}
	if dg, _ := detectDirectModelDowngrade(smartID, fastIDs, sneaky); !dg {
		t.Fatalf("expected downgrade rejection when served_id is Hydrogen even if label claims 4 Neon")
	}

	// 3. Name-based downgrade ("4 Hydrogen" with empty served ID) -> MUST REJECT.
	byName := &directStreamReply{ServedModelName: "4 Hydrogen", Text: "OK"}
	if dg, _ := detectDirectModelDowngrade(smartID, fastIDs, byName); !dg {
		t.Fatalf("expected downgrade rejection when served_name is 4 Hydrogen")
	}

	// 4. Congestion / fallback notice -> MUST REJECT.
	if !IsDowngradeBanner("Due to high demand, Gemini temporarily switched to a faster model.") ||
		!IsDowngradeBanner("因流量较高，已切换至快速模型") {
		t.Fatalf("expected IsDowngradeBanner to detect English & Chinese congestion notices")
	}
}

func TestPickAccountForDispatchSpreadsParallelBalancedCalls(t *testing.T) {
	store := NewStore(t.TempDir())
	now := nowUnix()
	accts := []*WebQuota{
		{Account: "pro0@gmail.com", AuthUser: 0, Plan: "Google AI Pro", H5Rem: floatPtr(100), D7Rem: floatPtr(89), At: now},
		{Account: "pro1@gmail.com", AuthUser: 1, Plan: "Google AI Pro", H5Rem: floatPtr(100), D7Rem: floatPtr(100), At: now},
	}
	p1 := store.PickAccountForDispatch(accts, "pro0@gmail.com", WebStrategyBalanced, now)
	p2 := store.PickAccountForDispatch(accts, "pro0@gmail.com", WebStrategyBalanced, now)
	if p1 == nil || p2 == nil || p1.Account == p2.Account {
		t.Fatalf("expected balanced dispatch to round-robin across ready Pro accounts, got p1=%v p2=%v", p1, p2)
	}
	// Drain strategy must keep sticking to active account while healthy.
	d1 := store.PickAccountForDispatch(accts, "pro0@gmail.com", WebStrategyDrain, now)
	d2 := store.PickAccountForDispatch(accts, "pro0@gmail.com", WebStrategyDrain, now)
	if d1 == nil || d2 == nil || d1.Account != "pro0@gmail.com" || d2.Account != "pro0@gmail.com" {
		t.Fatalf("expected drain dispatch to stick to pro0@gmail.com, got d1=%v d2=%v", d1, d2)
	}
}
