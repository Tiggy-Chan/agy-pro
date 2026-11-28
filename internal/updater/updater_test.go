package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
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
