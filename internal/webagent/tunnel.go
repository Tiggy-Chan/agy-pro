package webagent

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

var tryCloudflareURLRe = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)

const cloudflaredReleaseBase = "https://github.com/cloudflare/cloudflared/releases/latest/download"

// Tunnel manages an outbound public HTTPS tunnel (such as cloudflared quick tunnel)
// required only when using Gemini Apps Developer Mode (which mandates a public HTTPS endpoint).
type Tunnel struct {
	Kind      string
	PublicURL string

	cmd    *exec.Cmd
	logF   *os.File
	doneCh chan error
	mu     sync.Mutex
	closed bool
}

// FindCloudflared locates cloudflared in PATH and common OS install locations.
func FindCloudflared() string {
	return FindCloudflaredForStore(nil)
}

// FindCloudflaredForStore checks <StateDir>/bin/cloudflared(.exe) first (installed by `agy-pro web setup-tunnel`),
// then env AGY_PRO_CLOUDFLARED, PATH, and standard macOS/Linux/Windows directories.
func FindCloudflaredForStore(store *Store) string {
	exeName := "cloudflared"
	if runtime.GOOS == "windows" {
		exeName = "cloudflared.exe"
	}
	if store != nil {
		localBin := filepath.Join(store.BinDir(), exeName)
		if info, err := os.Stat(localBin); err == nil && !info.IsDir() {
			return localBin
		}
	}
	if env := strings.TrimSpace(os.Getenv("AGY_PRO_CLOUDFLARED")); env != "" {
		if info, err := os.Stat(env); err == nil && !info.IsDir() {
			return env
		}
	}
	if p, err := exec.LookPath("cloudflared"); err == nil {
		return p
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/opt/homebrew/bin/cloudflared",
			"/usr/local/bin/cloudflared",
		}
	case "windows":
		if pf := os.Getenv("ProgramFiles"); pf != "" {
			candidates = append(candidates,
				filepath.Join(pf, "cloudflared", "cloudflared.exe"),
				filepath.Join(pf, "Cloudflare", "Cloudflared", "cloudflared.exe"),
			)
		}
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			candidates = append(candidates, filepath.Join(local, "Microsoft", "WinGet", "Links", "cloudflared.exe"))
		}
	default:
		candidates = []string{
			"/usr/local/bin/cloudflared",
			"/usr/bin/cloudflared",
		}
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	return ""
}

// CloudflaredAssetFor returns the official Cloudflare release asset filename and archive flag for GOOS/GOARCH.
func CloudflaredAssetFor(goos, goarch string) (asset string, isTarGz bool, err error) {
	switch goos {
	case "darwin":
		switch goarch {
		case "arm64":
			return "cloudflared-darwin-arm64.tgz", true, nil
		case "amd64":
			return "cloudflared-darwin-amd64.tgz", true, nil
		}
	case "linux":
		switch goarch {
		case "amd64":
			return "cloudflared-linux-amd64", false, nil
		case "arm64":
			return "cloudflared-linux-arm64", false, nil
		}
	case "windows":
		switch goarch {
		case "amd64":
			return "cloudflared-windows-amd64.exe", false, nil
		case "arm64":
			return "cloudflared-windows-amd64.exe", false, nil // runs via Windows ARM64 x64 emulation
		}
	}
	return "", false, fmt.Errorf("no prebuilt cloudflared asset for %s/%s", goos, goarch)
}

// EnsureCloudflared returns an existing cloudflared binary or downloads the official release
// directly into <StateDir>/bin/cloudflared(.exe) using pure Go (no Homebrew/Winget/apt needed).
func EnsureCloudflared(ctx context.Context, store *Store) (string, bool, error) {
	if store == nil {
		store = NewStore("")
	}
	if existing := FindCloudflaredForStore(store); existing != "" {
		return existing, false, nil
	}
	asset, isTgz, err := CloudflaredAssetFor(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", false, err
	}
	binDir := store.BinDir()
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", false, err
	}
	exeName := "cloudflared"
	if runtime.GOOS == "windows" {
		exeName = "cloudflared.exe"
	}
	dstPath := filepath.Join(binDir, exeName)

	dlURL := cloudflaredReleaseBase + "/" + asset
	reqCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		return "", false, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("download %s: %w", dlURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("download %s: HTTP %d", dlURL, resp.StatusCode)
	}

	tmpPath := dstPath + ".downloading"
	defer os.Remove(tmpPath)

	if isTgz {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return "", false, fmt.Errorf("open gzip stream: %w", err)
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		found := false
		for {
			hdr, tErr := tr.Next()
			if errors.Is(tErr, io.EOF) {
				break
			}
			if tErr != nil {
				return "", false, fmt.Errorf("read tgz archive: %w", tErr)
			}
			if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == "cloudflared" {
				if err := writeStreamToFile(tmpPath, io.LimitReader(tr, 200<<20), 0o755); err != nil {
					return "", false, err
				}
				found = true
				break
			}
		}
		if !found {
			return "", false, errors.New("cloudflared binary not found inside .tgz archive")
		}
	} else {
		if err := writeStreamToFile(tmpPath, io.LimitReader(resp.Body, 200<<20), 0o755); err != nil {
			return "", false, err
		}
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return "", false, fmt.Errorf("install cloudflared binary: %w", err)
	}
	return dstPath, true, nil
}

func writeStreamToFile(path string, r io.Reader, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// CloudflaredInstallHint returns a platform-appropriate one-liner to install cloudflared.
func CloudflaredInstallHint() string {
	return "agy-pro web setup-tunnel"
}

// StartCloudflaredTunnel spawns `cloudflared tunnel --url <localOrigin> --no-autoupdate`
// and waits until the public trycloudflare.com HTTPS URL is emitted (or timeout expires).
func StartCloudflaredTunnel(ctx context.Context, store *Store, localOrigin, logDir string, waitTimeout time.Duration) (*Tunnel, error) {
	bin := FindCloudflaredForStore(store)
	if bin == "" {
		return nil, fmt.Errorf("cloudflared not found (run `%s` to auto-install into agy-pro, or pass --public-url / --tunnel none)", CloudflaredInstallHint())
	}
	if waitTimeout <= 0 {
		waitTimeout = 25 * time.Second
	}

	var logFile *os.File
	if strings.TrimSpace(logDir) != "" {
		if err := os.MkdirAll(logDir, 0o700); err == nil {
			logFile, _ = os.OpenFile(filepath.Join(logDir, "web-tunnel.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		}
	}

	cmd := exec.Command(bin, "tunnel", "--url", localOrigin, "--no-autoupdate")
	cmd.Stdin = nil
	pr, pw := io.Pipe()
	if logFile != nil {
		mw := io.MultiWriter(pw, logFile)
		cmd.Stdout = mw
		cmd.Stderr = mw
	} else {
		cmd.Stdout = pw
		cmd.Stderr = pw
	}

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, fmt.Errorf("start cloudflared: %w", err)
	}

	doneCh := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = pw.Close()
		doneCh <- err
		close(doneCh)
	}()

	urlCh := make(chan string, 1)
	var tailMu sync.Mutex
	var tailLines []string
	go func() {
		defer pr.Close()
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 8*1024), 256*1024)
		found := false
		for sc.Scan() {
			line := sc.Text()
			tailMu.Lock()
			tailLines = append(tailLines, line)
			if len(tailLines) > 12 {
				tailLines = tailLines[len(tailLines)-12:]
			}
			tailMu.Unlock()
			if !found {
				if m := tryCloudflareURLRe.FindString(line); m != "" {
					found = true
					urlCh <- m
				}
			}
		}
	}()

	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case pubURL := <-urlCh:
		return &Tunnel{
			Kind:      "cloudflared",
			PublicURL: pubURL,
			cmd:       cmd,
			logF:      logFile,
			doneCh:    doneCh,
		}, nil
	case err := <-doneCh:
		if logFile != nil {
			_ = logFile.Close()
		}
		tailMu.Lock()
		snippet := strings.Join(tailLines, " | ")
		tailMu.Unlock()
		return nil, fmt.Errorf("cloudflared exited before providing tunnel URL (%v): %s", err, truncateStr(snippet, 260))
	case <-timer.C:
		_ = cmd.Process.Kill()
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, errors.New("timed out waiting for cloudflared public HTTPS URL")
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, ctx.Err()
	}
}

// Done returns a channel that resolves when the underlying tunnel process exits.
func (t *Tunnel) Done() <-chan error {
	if t == nil {
		return nil
	}
	return t.doneCh
}

// Close terminates the tunnel process and closes its log handle.
func (t *Tunnel) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	t.mu.Unlock()

	var err error
	if t.cmd != nil && t.cmd.Process != nil {
		_ = t.cmd.Process.Signal(os.Interrupt)
		select {
		case <-t.doneCh:
		case <-time.After(2 * time.Second):
			err = t.cmd.Process.Kill()
		}
	}
	if t.logF != nil {
		_ = t.logF.Close()
	}
	return err
}
