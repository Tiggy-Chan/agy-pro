package seamless

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

type fakeProvider struct {
	mu       sync.Mutex
	idx      int
	accounts []struct {
		email string
		token string
	}
	switches []string
	refreshes int
}

func (f *fakeProvider) Current() (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.accounts[f.idx]
	return a.email, a.token, nil
}

func (f *fakeProvider) Refresh(email string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.accounts {
		if f.accounts[i].email == email {
			f.refreshes++
			f.accounts[i].token = "refreshed-" + email
			return f.accounts[i].token, true
		}
	}
	return "", false
}

func (f *fakeProvider) Failover(failedEmail, reason string) (string, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.accounts[f.idx].email != failedEmail {
		a := f.accounts[f.idx]
		return a.email, a.token, true
	}
	if f.idx+1 >= len(f.accounts) {
		return "", "", false
	}
	f.idx++
	a := f.accounts[f.idx]
	f.switches = append(f.switches, failedEmail+"->"+a.email)
	return a.email, a.token, true
}

func (f *fakeProvider) MaxAttempts() int { return len(f.accounts) }

func TestSeamlessHTTP2GRPC429FailoverAndStreaming(t *testing.T) {
	var sawTokens []string
	var mu sync.Mutex
	var upstreamCalls atomic.Int32

	// Mock Google HTTP/2 gRPC inference server:
	// - tok-alice -> HTTP 200 + 0-byte body + Trailer Grpc-Status: 8 (RESOURCE_EXHAUSTED!)
	// - tok-bob   -> HTTP 429 Too Many Requests
	// - tok-carol -> HTTP 200 streaming gRPC chunks + Trailer Grpc-Status: 0!
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if string(body) != "request-payload-42" {
			t.Errorf("upstream got corrupted body: %q", string(body))
		}
		auth := r.Header.Get("Authorization")
		mu.Lock()
		sawTokens = append(sawTokens, auth)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/grpc")
		switch auth {
		case "Bearer tok-alice":
			w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
			w.WriteHeader(http.StatusOK)
			w.Header().Set("Grpc-Status", "8")
			w.Header().Set("Grpc-Message", "Individual quota reached (RESOURCE_EXHAUSTED)")
		case "Bearer tok-bob":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"quota exhausted"}`))
		case "Bearer tok-carol":
			w.Header().Set("Trailer", "Grpc-Status")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("chunk-1-"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			_, _ = w.Write([]byte("chunk-2-done"))
			w.Header().Set("Grpc-Status", "0")
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := &fakeProvider{
		accounts: []struct {
			email string
			token string
		}{
			{"alice@gmail.com", "tok-alice"},
			{"bob@gmail.com", "tok-bob"},
			{"carol@gmail.com", "tok-carol"},
		},
	}

	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("proxy Start failed: %v", err)
	}
	defer p.Close()

	// Client configured like child `agy`: HTTPS_PROXY -> local proxy, trusts ephemeral CA bundle
	pURL, _ := url.Parse(p.ProxyURL())
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(pURL),
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: p.CA().CertPool()},
		},
	}

	req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/google.gca.aicode.v1alpha.PredictionService/Generate", strings.NewReader("request-payload-42"))
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	// Client STILL holds stale initial token from startup; proxy transparently injects & rotates!
	req.Header.Set("Authorization", "Bearer tok-alice")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client Do through seamless proxy failed: %v", err)
	}
	defer resp.Body.Close()

	gotBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(gotBody) != "chunk-1-chunk-2-done" {
		t.Fatalf("expected seamless 200 streaming response after failover, got status=%d body=%q", resp.StatusCode, string(gotBody))
	}
	if gs := resp.Trailer.Get("Grpc-Status"); gs != "0" {
		t.Fatalf("expected preserved HTTP/2 trailer Grpc-Status=0, got %q (headers=%v trailers=%v)", gs, resp.Header, resp.Trailer)
	}
	if resp.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2 negotiated end-to-end, got %s", resp.Proto)
	}
	if got := upstreamCalls.Load(); got != 3 {
		t.Fatalf("expected 3 upstream attempts (alice 429 -> bob 429 -> carol 200), got %d", got)
	}
	if len(prov.switches) != 2 || prov.switches[0] != "alice@gmail.com->bob@gmail.com" || prov.switches[1] != "bob@gmail.com->carol@gmail.com" {
		t.Fatalf("unexpected failover chain: %v", prov.switches)
	}
}

func TestSeamlessPassthroughLeavesNonInterceptedHostsUntouched(t *testing.T) {
	// Non-intercepted upstream server with its OWN TLS cert (NOT signed by ephemeral CA)
	otherSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("untouched-passthrough"))
	}))
	defer otherSrv.Close()

	prov := &fakeProvider{accounts: []struct{ email, token string }{{"a@gmail.com", "tok-a"}}}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{"only-google.example.invalid"},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("proxy Start failed: %v", err)
	}
	defer p.Close()

	// Client trusts ONLY otherSrv's cert (does NOT trust ephemeral CA!) -> proves zero MITM happened!
	pURL, _ := url.Parse(p.ProxyURL())
	tr := otherSrv.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(pURL)
	client := &http.Client{Transport: tr}

	resp, err := client.Get(otherSrv.URL + "/ping")
	if err != nil {
		t.Fatalf("passthrough GET failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "untouched-passthrough" {
		t.Fatalf("unexpected passthrough body: %q", string(body))
	}
}

func TestSeamlessAuthRefreshOn401AndCABundleCleanup(t *testing.T) {
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer expired-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") == "Bearer refreshed-alice@gmail.com" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("refreshed-ok"))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := &fakeProvider{
		accounts: []struct{ email, token string }{{"alice@gmail.com", "expired-tok"}},
	}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("proxy Start failed: %v", err)
	}
	bundlePath := p.CABundlePath()
	if _, err := os.Stat(bundlePath); err != nil {
		t.Fatalf("expected CA bundle on disk while running: %v", err)
	}

	pURL, _ := url.Parse(p.ProxyURL())
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(pURL),
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: p.CA().CertPool()},
		},
	}
	req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1/test", strings.NewReader("hi"))
	req.Header.Set("Authorization", "Bearer expired-tok")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "refreshed-ok" || prov.refreshes != 1 {
		t.Fatalf("expected transparent 401 refresh, got status=%d body=%q refreshes=%d", resp.StatusCode, string(body), prov.refreshes)
	}

	p.Close()
	if _, err := os.Stat(bundlePath); !os.IsNotExist(err) {
		t.Fatalf("expected ephemeral CA bundle removed on Close()")
	}
}

func TestSeamlessConcurrent429DoesNotDoubleSkipAccount(t *testing.T) {
	var bobHits atomic.Int32
	var carolHits atomic.Int32

	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/grpc")
		switch auth {
		case "Bearer tok-alice":
			w.Header().Set("Trailer", "Grpc-Status")
			w.WriteHeader(http.StatusOK)
			w.Header().Set("Grpc-Status", "8")
		case "Bearer tok-bob":
			bobHits.Add(1)
			w.Header().Set("Trailer", "Grpc-Status")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("served-by-bob"))
			w.Header().Set("Grpc-Status", "0")
		case "Bearer tok-carol":
			carolHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("served-by-carol"))
		}
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := &fakeProvider{
		accounts: []struct{ email, token string }{
			{"alice@gmail.com", "tok-alice"},
			{"bob@gmail.com", "tok-bob"},
			{"carol@gmail.com", "tok-carol"},
		},
	}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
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

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1/gen", strings.NewReader("hello"))
			req.Header.Set("Authorization", "Bearer tok-alice")
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("concurrent Do failed: %v", err)
				return
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || string(body) != "served-by-bob" {
				t.Errorf("expected served-by-bob, got status=%d body=%q", resp.StatusCode, string(body))
			}
		}()
	}
	wg.Wait()

	if bobHits.Load() != 4 || carolHits.Load() != 0 {
		t.Fatalf("expected all 4 concurrent requests served by bob without skipping to carol, got bob=%d carol=%d", bobHits.Load(), carolHits.Load())
	}
}

func TestSeamlessRewritesProjectIDOn403(t *testing.T) {
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			w.Header().Set("Content-Type", "application/json")
			if auth == "Bearer tok-bob" {
				_, _ = w.Write([]byte(`{"cloudaicompanionProject":"proj-bob-999"}`))
				return
			}
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"proj-alice-111"}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		if auth == "Bearer tok-alice" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if auth == "Bearer tok-bob" {
			if strings.Contains(string(body), "proj-alice-111") {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"PERMISSION_DENIED on proj-alice-111"}`))
				return
			}
			if strings.Contains(string(body), "proj-bob-999") {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("rewritten-project-ok"))
				return
			}
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := &fakeProvider{
		accounts: []struct{ email, token string }{
			{"alice@gmail.com", "tok-alice"},
			{"bob@gmail.com", "tok-bob"},
		},
	}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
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
		strings.NewReader(`{"project":"proj-alice-111","model":"gemini-4-neon"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer tok-alice")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "rewritten-project-ok" {
		t.Fatalf("expected 403 project rewrite to succeed with 200, got status=%d body=%q", resp.StatusCode, string(body))
	}
}

func TestCleanNativeEnvStripsParentSeamlessProxyAndRestoresOriginal(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:62860")
	t.Setenv("https_proxy", "http://127.0.0.1:62860")
	t.Setenv("SSL_CERT_FILE", "/tmp/agy-seamless-ca-123/ca-bundle.pem")
	t.Setenv("NODE_EXTRA_CA_CERTS", "/tmp/agy-seamless-ca-123/ca-bundle.pem")
	t.Setenv("AGY_PRO_SEAMLESS_ACTIVE_PROXY", "http://127.0.0.1:62860")
	t.Setenv("AGY_PRO_SEAMLESS_ACTIVE_CA", "/tmp/agy-seamless-ca-123/ca-bundle.pem")
	t.Setenv("AGY_PRO_SEAMLESS_ORIG_HTTPS_PROXY", "http://127.0.0.1:7890")
	t.Setenv("AGY_PRO_SEAMLESS_ORIG_SSL_CERT_FILE", "")

	env := vault.CleanNativeEnv("")
	foundProxy := ""
	for _, kv := range env {
		if strings.Contains(kv, "62860") || strings.Contains(kv, "agy-seamless-ca-123") || strings.HasPrefix(kv, "AGY_PRO_SEAMLESS_") {
			t.Fatalf("parent seamless proxy leaked into CleanNativeEnv: %q", kv)
		}
		if strings.HasPrefix(kv, "HTTPS_PROXY=") {
			foundProxy = strings.TrimPrefix(kv, "HTTPS_PROXY=")
		}
	}
	if foundProxy != "http://127.0.0.1:7890" {
		t.Fatalf("expected original HTTPS_PROXY restored to http://127.0.0.1:7890, got %q", foundProxy)
	}
}

func TestSeamlessHTTPServerLogsNeverLeakToStderr(t *testing.T) {
	logPath := t.TempDir() + "/seamless.log"
	prov := &fakeProvider{accounts: []struct{ email, token string }{{"a@gmail.com", "tok-a"}}}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{"127.0.0.1"},
		LogPath:        logPath,
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer p.Close()

	// Trigger a deliberate TLS bad-certificate error (client rejects ephemeral CA).
	// ErrorLog MUST route strictly to logPath, never touching stderr/TTY!
	pURL, _ := url.Parse(p.ProxyURL())
	badClient := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(pURL),
		},
	}
	_, _ = badClient.Get("https://127.0.0.1:443/fail")
	p.Close()

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read seamless log failed: %v", err)
	}
	if !strings.Contains(string(raw), "[http]") {
		t.Fatalf("expected net/http TLS error routed into seamless log file, got:\n%s", string(raw))
	}
}

func TestCABundleIncludesSystemRootsAndEphemeralCA(t *testing.T) {
	ca, err := NewEphemeralCA()
	if err != nil {
		t.Fatalf("NewEphemeralCA failed: %v", err)
	}
	bundlePath, err := ca.WriteBundle(t.TempDir())
	if err != nil {
		t.Fatalf("WriteBundle failed: %v", err)
	}
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatalf("read bundle failed: %v", err)
	}
	certCount := strings.Count(string(raw), "-----BEGIN CERTIFICATE-----")
	// Must contain at least multiple system root CAs (Linux/macOS PEM or Windows ROOT store) + our ephemeral CA
	if certCount < 2 {
		t.Fatalf("expected bundle to contain system root CAs + ephemeral CA, found only %d cert(s)", certCount)
	}
}

func TestEphemeralCALongSessionLeafRotation(t *testing.T) {
	now := time.Date(2026, 12, 5, 17, 55, 52, 0, time.UTC)
	ca, err := newEphemeralCAWithClock(func() time.Time { return now })
	if err != nil {
		t.Fatalf("newEphemeralCAWithClock failed: %v", err)
	}

	if got := ca.cert.NotAfter.Sub(now); got < 364*24*time.Hour {
		t.Fatalf("expected long-lived ephemeral CA (>=364d), got %v", got)
	}

	host := "daily-cloudcode-pa.googleapis.com"
	leaf1, err := ca.LeafForHost(host)
	if err != nil {
		t.Fatalf("first LeafForHost failed: %v", err)
	}
	x1, err := x509.ParseCertificate(leaf1.Certificate[0])
	if err != nil {
		t.Fatalf("parse leaf1: %v", err)
	}
	if got := x1.NotAfter.Sub(now); got < 29*24*time.Hour {
		t.Fatalf("expected leaf lifetime >=29d, got %v", got)
	}

	// Simulate session open for 26 hours (previously failed at 24h!): cached leaf must still verify.
	now = now.Add(26 * time.Hour)
	leaf26h, err := ca.LeafForHost(host)
	if err != nil {
		t.Fatalf("LeafForHost at +26h failed: %v", err)
	}
	if leaf26h != leaf1 {
		t.Fatalf("expected cached leaf reused well before expiry at +26h")
	}
	if _, err := x1.Verify(x509.VerifyOptions{DNSName: host, Roots: ca.CertPool(), CurrentTime: now}); err != nil {
		t.Fatalf("leaf1 failed verification at +26h: %v", err)
	}

	// Advance past 30-day leaf lifetime -> LeafForHost must automatically mint and cache a fresh leaf.
	now = now.Add(30 * 24 * time.Hour)
	leafRotated, err := ca.LeafForHost(host)
	if err != nil {
		t.Fatalf("rotated LeafForHost failed: %v", err)
	}
	if leafRotated == leaf1 {
		t.Fatalf("expected expiring leaf to be rotated after 30 days")
	}
	x2, err := x509.ParseCertificate(leafRotated.Certificate[0])
	if err != nil {
		t.Fatalf("parse rotated leaf: %v", err)
	}
	if x2.SerialNumber.Cmp(x1.SerialNumber) == 0 {
		t.Fatalf("expected fresh serial number on rotated leaf")
	}
	if _, err := x2.Verify(x509.VerifyOptions{DNSName: host, Roots: ca.CertPool(), CurrentTime: now}); err != nil {
		t.Fatalf("rotated leaf failed verification at +31d: %v", err)
	}
}

func TestSeamlessIsolatesTransportPerAccountAndProactivelyRewritesProject(t *testing.T) {
	var mu sync.Mutex
	addrByAuth := map[string]string{}
	var bob403Count atomic.Int32
	var loadCodeAssistUA, loadCodeAssistClient string

	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		if _, seen := addrByAuth[auth]; !seen {
			addrByAuth[auth] = r.RemoteAddr
		}
		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			loadCodeAssistUA = r.Header.Get("User-Agent")
			loadCodeAssistClient = r.Header.Get("X-Goog-Api-Client")
		}
		mu.Unlock()

		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"proj-bob-999"}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		if auth == "Bearer tok-alice" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if auth == "Bearer tok-bob" {
			if strings.Contains(string(body), "proj-alice-111") {
				bob403Count.Add(1)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if strings.Contains(string(body), "proj-bob-999") {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("ok-bob"))
				return
			}
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := &fakeProvider{
		accounts: []struct{ email, token string }{
			{"alice@gmail.com", "tok-alice"},
			{"bob@gmail.com", "tok-bob"},
		},
	}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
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

	send := func() string {
		req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1internal:streamGenerateContent",
			strings.NewReader(`{"project":"proj-alice-111","model":"gemini"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-alice")
		req.Header.Set("User-Agent", "antigravity/1.5.25")
		req.Header.Set("X-Goog-Api-Client", "gl-go/1.26")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do failed: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d (%q)", resp.StatusCode, string(b))
		}
		return string(b)
	}

	// First request fails over alice -> bob, resolves proj-bob-999 once on 403
	if got := send(); got != "ok-bob" {
		t.Fatalf("first request got %q", got)
	}
	// Second request MUST proactively rewrite project BEFORE sending -> zero additional 403!
	if got := send(); got != "ok-bob" {
		t.Fatalf("second request got %q", got)
	}
	if bob403Count.Load() != 1 {
		t.Fatalf("expected proactive project rewrite to prevent repeat 403s (want 1 total, got %d)", bob403Count.Load())
	}
	mu.Lock()
	aliceAddr := addrByAuth["Bearer tok-alice"]
	bobAddr := addrByAuth["Bearer tok-bob"]
	ua := loadCodeAssistUA
	apiClient := loadCodeAssistClient
	mu.Unlock()
	if aliceAddr == "" || bobAddr == "" || aliceAddr == bobAddr {
		t.Fatalf("expected distinct TCP/HTTP2 connections per account, got alice=%q bob=%q", aliceAddr, bobAddr)
	}
	if ua != "antigravity/1.5.25" || apiClient != "gl-go/1.26" {
		t.Fatalf("expected loadCodeAssist to inherit official headers, got UA=%q X-Goog-Api-Client=%q", ua, apiClient)
	}
}

type staleRefreshProvider struct {
	email string
	token string
	calls atomic.Int32
}

func (s *staleRefreshProvider) Current() (string, string, error) { return s.email, s.token, nil }
func (s *staleRefreshProvider) Refresh(email string) (string, bool) {
	s.calls.Add(1)
	return s.token, true // unchanged expired token
}
func (s *staleRefreshProvider) Failover(string, string) (string, string, bool) { return "", "", false }
func (s *staleRefreshProvider) MaxAttempts() int                               { return 1 }

func TestSeamlessSkipsDuplicate401WhenRefreshReturnsSameToken(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("expired"))
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := &staleRefreshProvider{email: "alice@gmail.com", token: "expired-tok"}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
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
	req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1internal:fetchUserInfo", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer expired-tok")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || string(body) != "expired" {
		t.Fatalf("expected clean 401 passthrough with intact body, got %d %q", resp.StatusCode, string(body))
	}
	if hits.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream hit (no duplicate 401 replay), got %d", hits.Load())
	}
}

func TestVaultTokenProviderSingleflightCoalescesConcurrentRefreshes(t *testing.T) {
	tmp := t.TempDir()
	v := vault.New(tmp)
	email := "alice@gmail.com"
	sid := vault.SlotIDForEmail(email)
	tokPath := filepath.Join(v.AccountsDir, sid, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	writeTok := func(tok string, exp time.Time) {
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": email,
			"token": map[string]any{
				"access_token":  tok,
				"refresh_token": "r-1",
				"expiry":        exp.UTC().Format(time.RFC3339),
			},
		})
		if err := vault.AtomicWriteFile(tokPath, raw, 0o600); err != nil {
			t.Fatalf("write token: %v", err)
		}
	}
	writeTok("old-expired", time.Now().Add(-time.Minute))

	origProbe := probeAccountCLIFn
	var cliCalls atomic.Int32
	probeAccountCLIFn = func(acct *vault.Account, agyBin string, timeout time.Duration) *vault.Quota {
		cliCalls.Add(1)
		time.Sleep(80 * time.Millisecond)
		writeTok("brand-new-token", time.Now().Add(time.Hour))
		return &vault.Quota{}
	}
	defer func() { probeAccountCLIFn = origProbe }()

	p := NewVaultTokenProvider(v, "fake-agy", email, 0, false, nil)
	var wg sync.WaitGroup
	results := make([]string, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tok, ok := p.Refresh(email)
			if !ok {
				t.Errorf("goroutine %d Refresh failed", idx)
				return
			}
			results[idx] = tok
		}(i)
	}
	wg.Wait()

	if cliCalls.Load() != 1 {
		t.Fatalf("expected singleflight to invoke CLI refresh exactly once, got %d", cliCalls.Load())
	}
	for i, got := range results {
		if got != "brand-new-token" {
			t.Fatalf("goroutine %d got %q, want brand-new-token", i, got)
		}
	}
}

func TestSeamlessPoolBucketRoutingAndPassiveQuotaSniff(t *testing.T) {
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

	f := func(x float64) *float64 { return &x }
	_ = v.UpdateState(func(s *vault.State) {
		s.Active = "alice@gmail.com"
		s.Order = []string{"alice@gmail.com", "bob@gmail.com"}
		s.Quotas["alice@gmail.com"] = &vault.Quota{H5Rem: f(90), D7Rem: f(80), C5Rem: f(0), C7Rem: f(0), At: float64(time.Now().Unix())}
		s.Quotas["bob@gmail.com"] = &vault.Quota{H5Rem: f(0), D7Rem: f(0), C5Rem: f(85), C7Rem: f(90), At: float64(time.Now().Unix())}
	})

	var mu sync.Mutex
	seen := map[string]string{}
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "retrieveUserQuotaSummary") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.65,"resetTime":"2030-01-01T00:00:00Z"}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.55,"resetTime":"2030-01-05T00:00:00Z"}]}]}}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m struct{ Model string `json:"model"` }
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		seen[m.Model] = r.Header.Get("Authorization")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok:" + m.Model))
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
		t.Fatalf("Start failed: %v", err)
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

	// 1. Claude request proactively routes to bob while Gemini stays on alice
	for _, model := range []string{"claude-sonnet-4-6", "gemini-4-neon-xhigh"} {
		req, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1internal:streamGenerateContent",
			strings.NewReader(`{"model":"`+model+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok-alice")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do %s: %v", model, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d", model, resp.StatusCode)
		}
	}
	mu.Lock()
	claudeAuth := seen["claude-sonnet-4-6"]
	geminiAuth := seen["gemini-4-neon-xhigh"]
	mu.Unlock()
	if claudeAuth != "Bearer tok-bob" || geminiAuth != "Bearer tok-alice" {
		t.Fatalf("expected claude->bob and gemini->alice, got claude=%q gemini=%q", claudeAuth, geminiAuth)
	}

	// 2. Passive quota sniffing updates alice's state.json from official retrieveUserQuotaSummary 200
	qReq, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1internal:retrieveUserQuotaSummary", strings.NewReader(`{}`))
	qReq.Header.Set("Content-Type", "application/json")
	qReq.Header.Set("Authorization", "Bearer tok-alice")
	qResp, err := client.Do(qReq)
	if err != nil {
		t.Fatalf("quota summary req: %v", err)
	}
	qBody, _ := io.ReadAll(qResp.Body)
	_ = qResp.Body.Close()
	if qResp.StatusCode != http.StatusOK || !strings.Contains(string(qBody), "3p-weekly") {
		t.Fatalf("unexpected passthrough body: status=%d body=%q", qResp.StatusCode, string(qBody))
	}
	stAfter := v.LoadState()
	qa := stAfter.Quotas["alice@gmail.com"]
	if qa == nil || qa.H5Rem == nil || *qa.H5Rem != 65 || qa.C7Rem == nil || *qa.C7Rem != 55 {
		t.Fatalf("expected passively sniffed H5=65%% C7=55%%, got %+v", qa)
	}
}

func TestSeamlessNonInference429DoesNotFailover(t *testing.T) {
	var aclHits, genHits atomic.Int32
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "writeTrajectoryAcls") {
			aclHits.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"transient acl limit"}}`))
			return
		}
		genHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("auth=" + r.Header.Get("Authorization")))
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	prov := &fakeProvider{
		accounts: []struct{ email, token string }{
			{"alice@gmail.com", "tok-alice"},
			{"bob@gmail.com", "tok-bob"},
		},
	}
	p, err := Start(Options{
		Provider:       prov,
		InterceptHosts: []string{upURL.Hostname()},
		UpstreamTLS:    &tls.Config{InsecureSkipVerify: true},
		TempDir:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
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

	// 1. Transient 429 on writeTrajectoryAcls must pass through without switching away from alice.
	aclReq, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1internal:writeTrajectoryAcls", strings.NewReader(`{}`))
	aclReq.Header.Set("Authorization", "Bearer tok-alice")
	aclResp, err := client.Do(aclReq)
	if err != nil {
		t.Fatalf("ACL Do failed: %v", err)
	}
	_, _ = io.ReadAll(aclResp.Body)
	_ = aclResp.Body.Close()
	if aclResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 passthrough on writeTrajectoryAcls, got %d", aclResp.StatusCode)
	}
	if aclHits.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream hit (no failover retry), got %d", aclHits.Load())
	}

	// 2. Subsequent inference request must still use alice (not switched to bob).
	genReq, _ := http.NewRequest(http.MethodPost, upstream.URL+"/v1internal:streamGenerateContent", strings.NewReader(`{}`))
	genReq.Header.Set("Authorization", "Bearer tok-alice")
	genResp, err := client.Do(genReq)
	if err != nil {
		t.Fatalf("Gen Do failed: %v", err)
	}
	body, _ := io.ReadAll(genResp.Body)
	_ = genResp.Body.Close()
	if string(body) != "auth=Bearer tok-alice" {
		t.Fatalf("expected alice to stay active after non-inference 429, got %q", string(body))
	}
}

func TestSeamlessFailedRefreshDoesNotThrottle401Retry(t *testing.T) {
	tmp := t.TempDir()
	v := vault.New(tmp)
	email := "bob@gmail.com"
	sid := vault.SlotIDForEmail(email)
	tokPath := filepath.Join(v.AccountsDir, sid, ".gemini", "antigravity-cli", "antigravity-oauth-token")
	writeTok := func(tok string, exp time.Time) {
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": email,
			"token": map[string]any{
				"access_token":  tok,
				"refresh_token": "r-bob",
				"expiry":        exp.UTC().Format(time.RFC3339),
			},
		})
		if err := vault.AtomicWriteFile(tokPath, raw, 0o600); err != nil {
			t.Fatalf("write token: %v", err)
		}
	}
	writeTok("expired-tok", time.Now().Add(-5*time.Minute))

	origProbe := probeAccountCLIFn
	var attempt atomic.Int32
	probeAccountCLIFn = func(acct *vault.Account, agyBin string, timeout time.Duration) *vault.Quota {
		n := attempt.Add(1)
		if n == 1 {
			// First refresh attempt times out / fails without updating disk token.
			return &vault.Quota{Error: "timeout"}
		}
		// Second attempt succeeds and writes a brand-new unexpired token.
		writeTok("fresh-tok-2", time.Now().Add(time.Hour))
		return &vault.Quota{}
	}
	defer func() { probeAccountCLIFn = origProbe }()

	p := NewVaultTokenProvider(v, "fake-agy", email, 0, true, nil)

	// 1. Non-forced check fails cleanly instead of returning expired token and stamping a 15s lock.
	if _, tok, err := p.Current(); err == nil || tok != "" {
		t.Fatalf("expected error on expired unrefreshed token, got tok=%q err=%v", tok, err)
	}

	// 2. Immediate forced 401 refresh must NOT be blocked by the 15s throttle and must succeed.
	tok, ok := p.Refresh(email)
	if !ok || tok != "fresh-tok-2" {
		t.Fatalf("expected immediate 401 Refresh to succeed with fresh-tok-2, got ok=%v tok=%q", ok, tok)
	}
	if attempt.Load() != 2 {
		t.Fatalf("expected 2 CLI probe attempts, got %d", attempt.Load())
	}
}
