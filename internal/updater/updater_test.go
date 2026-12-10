package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompareVersionsAndAssetName(t *testing.T) {
	if CompareVersions("0.1.0", "v0.1.0") != 0 {
		t.Fatalf("expected 0.1.0 == v0.1.0")
	}
	if CompareVersions("0.1.0-dev", "v0.1.0") >= 0 {
		t.Fatalf("expected 0.1.0-dev < v0.1.0")
	}
	if CompareVersions("v0.1.0", "v0.2.0") >= 0 {
		t.Fatalf("expected v0.1.0 < v0.2.0")
	}
	if CompareVersions("v0.10.0", "v0.2.0") <= 0 {
		t.Fatalf("expected v0.10.0 > v0.2.0")
	}
	if CompareVersions("v0.1.9.1", "v0.1.9") <= 0 {
		t.Fatalf("expected v0.1.9.1 > v0.1.9")
	}
	if CompareVersions("v0.1.10", "v0.1.9.1") <= 0 {
		t.Fatalf("expected v0.1.10 > v0.1.9.1")
	}
	if CompareVersions("v0.1.10.0", "v0.1.10") != 0 {
		t.Fatalf("expected v0.1.10.0 == v0.1.10")
	}

	if got, err := AssetName("darwin", "arm64"); err != nil || got != "agy-pro-darwin-arm64" {
		t.Fatalf("unexpected darwin/arm64 asset: %q err=%v", got, err)
	}
	if got, err := AssetName("windows", "amd64"); err != nil || got != "agy-pro-windows-amd64.exe" {
		t.Fatalf("unexpected windows/amd64 asset: %q err=%v", got, err)
	}
	if _, err := AssetName("plan9", "386"); err == nil {
		t.Fatalf("expected error for unsupported platform")
	}

	if DetectPackageManager("/opt/homebrew/Cellar/agy-pro/0.1.0/bin/agy-pro") != "homebrew" {
		t.Fatalf("expected homebrew detection")
	}
	if DetectPackageManager(`C:\Users\alice\scoop\apps\agy-pro\current\agy-pro.exe`) != "scoop" {
		t.Fatalf("expected scoop detection")
	}
}

func TestDownloadAndReplaceVerifiesSHA256AndRejectsTampering(t *testing.T) {
	goodBin := []byte("#!/bin/sh\necho agy-pro v0.2.0\n")
	sumBytes := sha256.Sum256(goodBin)
	goodHash := hex.EncodeToString(sumBytes[:])
	asset, _ := AssetName(runtime.GOOS, runtime.GOARCH)

	tamper := false
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/Tiggy-Chan/agy-pro/releases/latest":
			_ = json.NewEncoder(w).Encode(ReleaseInfo{
				TagName: "v0.2.0",
				HTMLURL: srv.URL + "/releases/v0.2.0",
				Assets: []ReleaseAsset{
					{Name: asset, DownloadURL: srv.URL + "/dl/" + asset},
					{Name: "checksums.txt", DownloadURL: srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte(goodHash + "  " + asset + "\n"))
		case "/dl/" + asset:
			if tamper {
				_, _ = w.Write([]byte("corrupted-payload"))
				return
			}
			_, _ = w.Write(goodBin)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	opts := Options{APIBase: srv.URL, HTTPClient: srv.Client()}
	rel, err := FetchRelease(context.Background(), opts, "")
	if err != nil || rel.TagName != "v0.2.0" {
		t.Fatalf("FetchRelease failed: rel=%+v err=%v", rel, err)
	}

	tmp := t.TempDir()
	target := filepath.Join(tmp, "agy-pro")
	_ = os.WriteFile(target, []byte("old-binary-v0.1.0"), 0o755)

	// 1. Tampered payload must be rejected by SHA-256 check, leaving original binary untouched!
	tamper = true
	if _, err := DownloadAndReplace(context.Background(), opts, rel, runtime.GOOS, runtime.GOARCH, target); !errors.Is(err, ErrChecksumFailed) {
		t.Fatalf("expected ErrChecksumFailed on tampered payload, got %v", err)
	}
	afterFail, _ := os.ReadFile(target)
	if string(afterFail) != "old-binary-v0.1.0" {
		t.Fatalf("original binary must remain untouched on checksum failure, got %q", string(afterFail))
	}

	// 2. Valid payload verifies SHA-256 and atomically replaces binary!
	tamper = false
	gotHash, err := DownloadAndReplace(context.Background(), opts, rel, runtime.GOOS, runtime.GOARCH, target)
	if err != nil || gotHash != goodHash {
		t.Fatalf("expected clean verified update, got hash=%q err=%v", gotHash, err)
	}
	afterOK, _ := os.ReadFile(target)
	if string(afterOK) != string(goodBin) {
		t.Fatalf("expected updated binary content, got %q", string(afterOK))
	}
}

func TestFetchReleaseFallsBackToWebRedirectOnRateLimit(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/Tiggy-Chan/agy-pro/releases/latest":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		case "/Tiggy-Chan/agy-pro/releases/latest":
			w.Header().Set("Location", srv.URL+"/Tiggy-Chan/agy-pro/releases/tag/v0.2.1")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rel, err := FetchRelease(context.Background(), Options{APIBase: srv.URL, WebBase: srv.URL, HTTPClient: srv.Client()}, "")
	if err != nil || rel.TagName != "v0.2.1" {
		t.Fatalf("expected web-redirect fallback to v0.2.1, got rel=%+v err=%v", rel, err)
	}
	if _, ok := findAsset(rel, "checksums.txt"); !ok {
		t.Fatalf("expected synthetic release assets to include checksums.txt")
	}
}

func TestDownloadAndReplaceResumesViaRangeAndReportsProgress(t *testing.T) {
	payload := bytes.Repeat([]byte("agy-pro-resumable-binary-chunk-0123456789\n"), 3000) // ~126 KB
	sumBytes := sha256.Sum256(payload)
	goodHash := hex.EncodeToString(sumBytes[:])
	asset, _ := AssetName(runtime.GOOS, runtime.GOARCH)

	const cutAt = 40960
	var attempts atomic.Int32
	var sawRange atomic.Bool

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte(goodHash + "  " + asset + "\n"))
		case "/dl/" + asset:
			n := attempts.Add(1)
			w.Header().Set("ETag", `W/"weak-v0.2.2-test"`)
			w.Header().Set("Accept-Ranges", "bytes")
			rng := r.Header.Get("Range")
			if n == 1 {
				// Advertise full Content-Length, write only first chunk, then hijack/close to simulate mid-stream drop.
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload[:cutAt])
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			if r.Header.Get("If-Range") != "" {
				t.Errorf("RFC 9110 forbids weak ETag in If-Range, got %q", r.Header.Get("If-Range"))
			}
			expectedRange := fmt.Sprintf("bytes=%d-", cutAt)
			if rng == expectedRange {
				sawRange.Store(true)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", cutAt, len(payload)-1, len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)-cutAt))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[cutAt:])
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var progMu sync.Mutex
	var progressEvents []DownloadProgress

	opts := Options{
		HTTPClient:  srv.Client(),
		IdleTimeout: 2 * time.Second,
		MaxRetries:  4,
		RetryDelay:  10 * time.Millisecond,
		OnProgress: func(p DownloadProgress) {
			progMu.Lock()
			progressEvents = append(progressEvents, p)
			progMu.Unlock()
		},
	}
	rel := &ReleaseInfo{
		TagName: "v0.2.2",
		Assets: []ReleaseAsset{
			{Name: asset, DownloadURL: srv.URL + "/dl/" + asset, Size: int64(len(payload))},
			{Name: "checksums.txt", DownloadURL: srv.URL + "/dl/checksums.txt"},
		},
	}

	tmp := t.TempDir()
	target := filepath.Join(tmp, "agy-pro")
	_ = os.WriteFile(target, []byte("old"), 0o755)

	gotHash, err := DownloadAndReplace(context.Background(), opts, rel, runtime.GOOS, runtime.GOARCH, target)
	if err != nil {
		t.Fatalf("expected Range-resumed download to succeed, got err=%v", err)
	}
	if gotHash != goodHash {
		t.Fatalf("expected hash %s, got %s", goodHash, gotHash)
	}
	if !sawRange.Load() {
		t.Fatalf("expected second attempt to send Range: bytes=%d-", cutAt)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected exactly 2 download attempts, got %d", attempts.Load())
	}
	gotBytes, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("downloaded binary content mismatch (len=%d want=%d err=%v)", len(gotBytes), len(payload), err)
	}
	progMu.Lock()
	defer progMu.Unlock()
	if len(progressEvents) == 0 {
		t.Fatalf("expected OnProgress callbacks to fire")
	}
	last := progressEvents[len(progressEvents)-1]
	if last.Downloaded != int64(len(payload)) || last.Total != int64(len(payload)) || last.Attempt != 2 {
		t.Fatalf("unexpected final progress event: %+v", last)
	}
}

func TestDownloadAndReplaceAbortsStallAndAllowsSlowSteadyStream(t *testing.T) {
	payload := bytes.Repeat([]byte("slow-steady-bytes-"), 2000)
	sumBytes := sha256.Sum256(payload)
	goodHash := hex.EncodeToString(sumBytes[:])
	asset, _ := AssetName(runtime.GOOS, runtime.GOARCH)

	var attempts atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte(goodHash + "  " + asset + "\n"))
		case "/dl/" + asset:
			n := attempts.Add(1)
			w.Header().Set("Accept-Ranges", "bytes")
			if n == 1 {
				// Stall after sending 1024 bytes so idleTimeoutReader triggers and retries.
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload[:1024])
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
				return
			}
			// Attempt 2: drip remaining bytes steadily (total > IdleTimeout, but each chunk < IdleTimeout).
			start := 0
			if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
				s := strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-")
				if v, err := strconv.Atoi(s); err == nil && v >= 0 && v < len(payload) {
					start = v
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
					w.Header().Set("Content-Length", strconv.Itoa(len(payload)-start))
					w.WriteHeader(http.StatusPartialContent)
				}
			}
			rem := payload[start:]
			const chunks = 6
			step := (len(rem) + chunks - 1) / chunks
			for off := 0; off < len(rem); off += step {
				end := off + step
				if end > len(rem) {
					end = len(rem)
				}
				_, _ = w.Write(rem[off:end])
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				time.Sleep(45 * time.Millisecond) // 6 * 45ms = 270ms > 160ms IdleTimeout
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	opts := Options{
		HTTPClient:  srv.Client(),
		IdleTimeout: 160 * time.Millisecond,
		MaxRetries:  3,
		RetryDelay:  10 * time.Millisecond,
	}
	rel := &ReleaseInfo{
		TagName: "v0.2.3",
		Assets: []ReleaseAsset{
			{Name: asset, DownloadURL: srv.URL + "/dl/" + asset},
			{Name: "checksums.txt", DownloadURL: srv.URL + "/dl/checksums.txt"},
		},
	}

	target := filepath.Join(t.TempDir(), "agy-pro")
	_ = os.WriteFile(target, []byte("old"), 0o755)
	gotHash, err := DownloadAndReplace(context.Background(), opts, rel, runtime.GOOS, runtime.GOARCH, target)
	if err != nil || gotHash != goodHash {
		t.Fatalf("expected stalled attempt to recover and slow steady stream to finish, got hash=%q err=%v", gotHash, err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts (1 stall + 1 resumed steady stream), got %d", attempts.Load())
	}
}

func TestFetchReleaseAndChecksumsRetryTransientErrors(t *testing.T) {
	goodBin := []byte("fresh-binary-v0.2.4")
	sumBytes := sha256.Sum256(goodBin)
	goodHash := hex.EncodeToString(sumBytes[:])
	asset, _ := AssetName(runtime.GOOS, runtime.GOARCH)

	var apiHits, csHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/Tiggy-Chan/agy-pro/releases/latest":
			if apiHits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(ReleaseInfo{
				TagName: "v0.2.4",
				Assets: []ReleaseAsset{
					{Name: asset, DownloadURL: srv.URL + "/dl/" + asset},
					{Name: "checksums.txt", DownloadURL: srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/checksums.txt":
			if csHits.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(goodHash + "  " + asset + "\n"))
		case "/dl/" + asset:
			_, _ = w.Write(goodBin)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	opts := Options{
		APIBase:    srv.URL,
		HTTPClient: srv.Client(),
		MaxRetries: 3,
		RetryDelay: 5 * time.Millisecond,
	}
	rel, err := FetchRelease(context.Background(), opts, "")
	if err != nil || rel.TagName != "v0.2.4" {
		t.Fatalf("expected FetchRelease to retry transient 503, got rel=%+v err=%v", rel, err)
	}
	target := filepath.Join(t.TempDir(), "agy-pro")
	_ = os.WriteFile(target, []byte("old"), 0o755)
	if _, err := DownloadAndReplace(context.Background(), opts, rel, runtime.GOOS, runtime.GOARCH, target); err != nil {
		t.Fatalf("expected checksums.txt transient 502 retry to succeed, got err=%v", err)
	}
	if apiHits.Load() != 2 || csHits.Load() != 2 {
		t.Fatalf("expected 2 hits each for API and checksums, got api=%d cs=%d", apiHits.Load(), csHits.Load())
	}

	// Non-200 checksums.txt error must never include literal ": <nil>"
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv404.Close()
	_, err = DownloadAndReplace(context.Background(), Options{HTTPClient: srv404.Client(), MaxRetries: 1}, &ReleaseInfo{
		TagName: "v9.9.9",
		Assets: []ReleaseAsset{
			{Name: asset, DownloadURL: srv404.URL + "/bin"},
			{Name: "checksums.txt", DownloadURL: srv404.URL + "/checksums.txt"},
		},
	}, runtime.GOOS, runtime.GOARCH, target)
	if err == nil || strings.Contains(err.Error(), "<nil>") {
		t.Fatalf("expected clean HTTP 404 checksums error without '<nil>', got %v", err)
	}
}
