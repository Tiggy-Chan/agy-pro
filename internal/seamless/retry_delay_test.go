package seamless

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func pbVarint(v uint64) []byte {
	var out []byte
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func pbBytes(fieldNum uint64, payload []byte) []byte {
	out := pbVarint((fieldNum << 3) | 2)
	out = append(out, pbVarint(uint64(len(payload)))...)
	return append(out, payload...)
}

func pbVarintField(fieldNum, val uint64) []byte {
	return append(pbVarint((fieldNum<<3)|0), pbVarint(val)...)
}

func TestParseRetryHintJSONAndHeadersAndGRPC(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	t.Run("ErrorInfo quotaResetTimeStamp takes priority over short RetryInfo", func(t *testing.T) {
		body := []byte(`{
			"error": {
				"code": 429,
				"message": "Resource has been exhausted",
				"details": [
					{
						"@type": "type.googleapis.com/google.rpc.ErrorInfo",
						"reason": "INDIVIDUAL_QUOTA_EXHAUSTED",
						"metadata": {
							"quotaResetTimeStamp": "2026-12-08T15:00:00Z",
							"quotaResetDelay": "3h0m0s"
						}
					},
					{
						"@type": "type.googleapis.com/google.rpc.RetryInfo",
						"retryDelay": "45s"
					}
				]
			}
		}`)
		h := ParseRetryHint(nil, body, "", now)
		// 3h + 5s safety buffer = 10805s
		if h.CooldownSec != 10805 {
			t.Fatalf("expected 10805s, got %d (src=%s)", h.CooldownSec, h.Source)
		}
		if h.ErrorReason != "INDIVIDUAL_QUOTA_EXHAUSTED" {
			t.Fatalf("unexpected ErrorReason: %q", h.ErrorReason)
		}
	})

	t.Run("Short RetryInfo burst limit honored instead of hardcoded 1800s", func(t *testing.T) {
		body := []byte(`[{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"120s"}]}}]`)
		h := ParseRetryHint(nil, body, "", now)
		if h.CooldownSec != 125 || h.Source != "retryDelay" {
			t.Fatalf("expected 125s from retryDelay, got %+v", h)
		}
	})

	t.Run("HTTP Retry-After delta seconds and HTTP-date", func(t *testing.T) {
		resp := &http.Response{Header: http.Header{"Retry-After": []string{"90"}}}
		h := ParseRetryHint(resp, nil, "", now)
		if h.CooldownSec != 95 || h.Source != "retry-after" {
			t.Fatalf("expected 95s from Retry-After, got %+v", h)
		}

		resp2 := &http.Response{Header: http.Header{"Retry-After": []string{now.Add(4 * time.Minute).Format(http.TimeFormat)}}}
		h2 := ParseRetryHint(resp2, nil, "", now)
		if h2.CooldownSec != 245 || h2.Source != "retry-after" {
			t.Fatalf("expected 245s from HTTP-date Retry-After, got %+v", h2)
		}
	})

	t.Run("gRPC Grpc-Status-Details-Bin protobuf RetryInfo and ErrorInfo", func(t *testing.T) {
		// Build google.rpc.Status { details: [ Any(RetryInfo{Duration{seconds: 180}}), Any(ErrorInfo{reason: "QUOTA", metadata: {"quotaResetDelay": "2h30m"}}) ] }
		durPB := pbVarintField(1, 180)
		retryInfoPB := pbBytes(1, durPB)
		anyRetry := append(pbBytes(1, []byte("type.googleapis.com/google.rpc.RetryInfo")), pbBytes(2, retryInfoPB)...)

		mapEntry := append(pbBytes(1, []byte("quotaResetDelay")), pbBytes(2, []byte("2h30m"))...)
		errInfoPB := append(pbBytes(1, []byte("QUOTA_LIMIT")), pbBytes(3, mapEntry)...)
		anyErr := append(pbBytes(1, []byte("type.googleapis.com/google.rpc.ErrorInfo")), pbBytes(2, errInfoPB)...)

		statusPB := append(pbBytes(3, anyRetry), pbBytes(3, anyErr)...)
		b64 := base64.RawStdEncoding.EncodeToString(statusPB)

		resp := &http.Response{
			Header:  http.Header{},
			Trailer: http.Header{"Grpc-Status-Details-Bin": []string{b64}},
		}
		h := ParseRetryHint(resp, nil, "", now)
		// 2h30m = 9000s + 5s = 9005s
		if h.CooldownSec != 9005 || h.ErrorReason != "QUOTA_LIMIT" {
			t.Fatalf("expected 9005s QUOTA_LIMIT from grpc details, got %+v", h)
		}
	})

	t.Run("Human message Resets in fallback and clamp bounds", func(t *testing.T) {
		h := ParseRetryHint(nil, nil, "Quota exceeded. Resets in 1d 2h 3m", now)
		want := 86400 + 7200 + 180 + retrySafetyMarginSec
		if h.CooldownSec != want {
			t.Fatalf("expected %ds, got %+v", want, h)
		}

		// Very small retryDelay clamps to MinFailoverCooldownSec
		hMin := ParseRetryHint(nil, []byte(`{"error":{"details":[{"retryDelay":"2s"}]}}`), "", now)
		if hMin.CooldownSec != MinFailoverCooldownSec {
			t.Fatalf("expected clamp to %ds, got %+v", MinFailoverCooldownSec, hMin)
		}

		// Absurdly far timestamp clamps to MaxFailoverCooldownSec
		hMax := ParseRetryHint(nil, []byte(`{"error":{"details":[{"metadata":{"quotaResetTimeStamp":"2035-01-01T00:00:00Z"}}]}}`), "", now)
		if hMax.CooldownSec != MaxFailoverCooldownSec {
			t.Fatalf("expected clamp to %ds, got %+v", MaxFailoverCooldownSec, hMax)
		}

		// Empty response falls back to DefaultFailoverCooldownSec
		hDef := ParseRetryHint(nil, nil, "", now)
		if hDef.CooldownSec != DefaultFailoverCooldownSec || hDef.Source != "default" {
			t.Fatalf("expected default %ds, got %+v", DefaultFailoverCooldownSec, hDef)
		}
	})
}

func TestSeamlessProxyAppliesParsed429CooldownToVaultState(t *testing.T) {
	tmp := t.TempDir()
	v := vault.New(tmp)
	writeAcct := func(email, tok string) {
		sid := vault.SlotIDForEmail(email)
		p := filepath.Join(v.AccountsDir, sid, ".gemini", "antigravity-cli", "antigravity-oauth-token")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": email,
			"token": map[string]any{
				"access_token":  tok,
				"refresh_token": "r-" + email,
				"expiry":        time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			},
		})
		if err := vault.AtomicWriteFile(p, raw, 0o600); err != nil {
			t.Fatalf("write acct %s: %v", email, err)
		}
	}
	writeAcct("alice@gmail.com", "tok-alice")
	writeAcct("bob@gmail.com", "tok-bob")
	_ = v.UpdateState(func(s *vault.State) {
		s.Active = "alice@gmail.com"
		s.Order = []string{"alice@gmail.com", "bob@gmail.com"}
	})

	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer tok-alice" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"120s"}]}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("served-by-bob"))
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := NewVaultTokenProvider(v, "fake-agy", "alice@gmail.com", 0, true, nil)
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer p.Close()

	pURL, _ := url.Parse(p.ProxyURL())
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(pURL),
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: p.CA().CertPool()},
		},
	}

	req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1internal:streamGenerateContent",
		strings.NewReader(`{"model":"claude-sonnet-4-6"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer tok-alice")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "served-by-bob" {
		t.Fatalf("expected failover to bob, got %d %q", resp.StatusCode, string(body))
	}

	st := v.LoadState()
	now := float64(time.Now().UnixNano()) / 1e9
	claudeCD := st.PoolCooldowns["alice@gmail.com"][string(router.PoolClaude)]
	if claudeCD == nil {
		t.Fatalf("expected alice claude pool cooldown persisted, got %+v", st.PoolCooldowns)
	}
	rem := claudeCD.Until - now
	if rem < 100 || rem > 140 {
		t.Fatalf("expected ~125s parsed cooldown (not 1800s), got %.1fs", rem)
	}
	if st.Cooldowns["alice@gmail.com"] != nil {
		t.Fatalf("claude-only 429 should not mark global cooldown")
	}
}

func TestSeamlessLargeBodySniffPreservesExactBytesAndOverflowSafety(t *testing.T) {
	// 1. Float-to-int overflow guard on extreme retryDelay values
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hHuge := ParseRetryHint(nil, []byte(`{"error":{"details":[{"retryDelay":"1e30"}]}}`), "", now)
	if hHuge.CooldownSec != MaxFailoverCooldownSec {
		t.Fatalf("expected extreme float retryDelay capped at %ds, got %d", MaxFailoverCooldownSec, hHuge.CooldownSec)
	}

	// 2. Large >64 KiB 429 body MUST pass through verbatim without dropping buffered bytes in br!
	largePayload := strings.Repeat("0123456789abcdef", 6000) // 96 KiB > 64 KiB sniff cap
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, largePayload)
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := &fakeProvider{accounts: []struct{ email, token string }{{"only@gmail.com", "tok-only"}}}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer p.Close()

	pURL, _ := url.Parse(p.ProxyURL())
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(pURL),
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: p.CA().CertPool()},
		},
	}
	req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1internal:streamGenerateContent", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer tok-only")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(got) != largePayload {
		t.Fatalf("large 429 body corrupted: got len=%d want len=%d", len(got), len(largePayload))
	}

	// 3. rewriteJSONProject preserves large 64-bit integers verbatim
	origJSON := []byte(`{"project":"old-proj","bigId":9007199254740993}`)
	rewritten, changed := rewriteJSONProject(origJSON, "new-proj")
	if !changed || !strings.Contains(string(rewritten), "9007199254740993") || !strings.Contains(string(rewritten), `"new-proj"`) {
		t.Fatalf("rewriteJSONProject corrupted 64-bit integer: %s", string(rewritten))
	}
}

func TestRetryHintMillisOverflowAndConcurrentStateIsolation(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// 1. Millisecond message hints MUST NOT be misparsed as minutes
	hMS := ParseRetryHint(nil, nil, "Rate limited. Retry in 500ms", now)
	if hMS.CooldownSec != MinFailoverCooldownSec {
		t.Fatalf("500ms misparsed as %ds (expected %ds)", hMS.CooldownSec, MinFailoverCooldownSec)
	}
	hMS2 := ParseRetryHint(nil, nil, "Try again in 30 milliseconds", now)
	if hMS2.CooldownSec != MinFailoverCooldownSec {
		t.Fatalf("30 milliseconds misparsed as %ds (expected %ds)", hMS2.CooldownSec, MinFailoverCooldownSec)
	}

	// 2. Huge day count must clamp to MaxFailoverCooldownSec instead of int overflow -> default
	hBig := ParseRetryHint(nil, nil, "Resets in 999999999999999999999d", now)
	if hBig.CooldownSec != MaxFailoverCooldownSec {
		t.Fatalf("huge days got %ds, want %ds", hBig.CooldownSec, MaxFailoverCooldownSec)
	}

	// 3. Concurrent CurrentForPool + FailoverForPoolWithCooldown + ObserveQuota must have ZERO map races
	tmp := t.TempDir()
	v := vault.New(tmp)
	for _, em := range []string{"alice@gmail.com", "bob@gmail.com"} {
		sid := vault.SlotIDForEmail(em)
		tokP := filepath.Join(v.AccountsDir, sid, ".gemini", "antigravity-cli", "antigravity-oauth-token")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token":          map[string]any{"access_token": "tok-" + em, "refresh_token": "r-" + em, "expiry": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
		})
		_ = vault.AtomicWriteFile(tokP, raw, 0o600)
	}
	nowF := float64(time.Now().Unix())
	f := func(x float64) *float64 { return &x }
	_ = v.UpdateState(func(s *vault.State) {
		s.Active = "alice@gmail.com"
		s.Order = []string{"alice@gmail.com", "bob@gmail.com"}
		// Stale expired cooldown triggers PruneExpiredCooldowns map deletes on every routing call
		s.Cooldowns["alice@gmail.com"] = &vault.Cooldown{Until: nowF - 10, Reason: "expired", At: nowF - 100}
		s.Quotas["alice@gmail.com"] = &vault.Quota{H5Rem: f(100), D7Rem: f(100), At: nowF - 7200}
	})

	prov := NewVaultTokenProvider(v, "fake-agy", "alice@gmail.com", 0, true, nil)

	// Partial Claude-only passive snapshot must NOT clear an active Gemini cooldown via stale merged Gemini quota
	prov.RecordPoolCooldown("alice@gmail.com", router.PoolGemini, 3600, "gemini 429")
	prov.ObserveQuota("alice@gmail.com", &vault.Quota{C5Rem: f(90), C7Rem: f(90), At: nowF + 120})
	if stAfter := v.LoadState(); stAfter.PoolCooldowns["alice@gmail.com"][string(router.PoolGemini)] == nil {
		t.Fatalf("partial Claude-only passive snapshot falsely cleared active Gemini 429 cooldown")
	}

	// Hammer concurrent CurrentForPool / RecordPoolCooldown / SwitchTo under -race
	done := make(chan struct{})
	for g := 0; g < 6; g++ {
		go func(id int) {
			for i := 0; i < 20; i++ {
				if id%2 == 0 {
					_, _, _ = prov.CurrentForPool(router.PoolGemini)
				} else {
					_, _, _ = prov.CurrentForPool(router.PoolClaude)
				}
			}
			done <- struct{}{}
		}(g)
	}
	go func() {
		for i := 0; i < 10; i++ {
			prov.RecordPoolCooldown("alice@gmail.com", router.PoolClaude, 600, "race")
			_, _ = prov.SwitchTo("bob@gmail.com", "race")
		}
		done <- struct{}{}
	}()
	for g := 0; g < 7; g++ {
		<-done
	}
	prov.waitPrewarm()
}
