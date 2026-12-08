package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/plugin"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/updater"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"golang.org/x/term"
)

func formatByteSize(n int64) string {
	const (
		kb = 1024.0
		mb = 1024.0 * 1024.0
	)
	f := float64(n)
	switch {
	case f >= mb:
		return fmt.Sprintf("%.1f MB", f/mb)
	case f >= kb:
		return fmt.Sprintf("%.0f KB", f/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatTransferSpeed(bps float64) string {
	const (
		kb = 1024.0
		mb = 1024.0 * 1024.0
	)
	switch {
	case bps >= mb:
		return fmt.Sprintf("%.1f MB/s", bps/mb)
	case bps >= kb:
		return fmt.Sprintf("%.0f KB/s", bps/kb)
	case bps > 0:
		return fmt.Sprintf("%.0f B/s", bps)
	default:
		return "-- KB/s"
	}
}

func runNativeAgyUpdate() int {
	agyBin := vault.FindAgyBinary()
	info, err := os.Stat(agyBin)
	if err != nil || !vault.IsExecutableFile(agyBin, info) {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmberB.Render("!"), i18n.T("update.agy_missing", agyBin))
		return 1
	}
	fmt.Printf("%s %s\n", ui.SAccentB.Render("↻"), i18n.T("update.agy_running"))
	cmd := exec.Command(agyBin, "update")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("update.agy_failed", err))
		return 1
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("update.agy_done"))
	return 0
}

func cmdUpdate(rest []string) int {
	checkOnly := false
	force := false
	withAgy := false
	targetTag := ""

	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("update.usage"))
			return 0
		case a == "--check" || a == "-c":
			checkOnly = true
		case a == "--force" || a == "-f":
			force = true
		case a == "--with-agy" || a == "--all":
			withAgy = true
		case (a == "--version" || a == "-v") && i+1 < len(rest):
			targetTag = rest[i+1]
			i++
		case strings.HasPrefix(a, "--version="):
			targetTag = strings.TrimPrefix(a, "--version=")
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}

	if !checkOnly && !force {
		switch updater.DetectPackageManager(exe) {
		case "homebrew":
			fmt.Printf("%s %s\n", ui.SAmberB.Render("!"), i18n.T("update.managed_brew"))
			if withAgy {
				return runNativeAgyUpdate()
			}
			return 0
		case "scoop":
			fmt.Printf("%s %s\n", ui.SAmberB.Render("!"), i18n.T("update.managed_scoop"))
			if withAgy {
				return runNativeAgyUpdate()
			}
			return 0
		}
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	ui.StderrProgress(i18n.T("update.checking"), false)
	opts := updater.Options{}
	rel, err := updater.FetchRelease(ctx, opts, targetTag)
	ui.StderrProgress("", true)
	if err != nil {
		if errors.Is(err, updater.ErrNoRelease) {
			fmt.Printf("%s %s\n", ui.SAmberB.Render("!"), i18n.T("update.no_release", "v"+vault.Version))
			if withAgy && !checkOnly {
				return runNativeAgyUpdate()
			}
			return 0
		}
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	cmp := updater.CompareVersions(vault.Version, rel.TagName)
	if cmp >= 0 && !force && targetTag == "" {
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("update.up_to_date", "v"+vault.Version, rel.TagName))
		if withAgy && !checkOnly {
			return runNativeAgyUpdate()
		}
		return 0
	}

	if checkOnly {
		fmt.Printf("%s %s\n", ui.SAccentB.Render("↑"), i18n.T("update.available", "v"+vault.Version, rel.TagName))
		if rel.HTMLURL != "" {
			fmt.Printf("  %s\n", ui.SDim.Render(rel.HTMLURL))
		}
		return 0
	}

	plat := runtime.GOOS + "/" + runtime.GOARCH
	ui.StderrProgress(i18n.T("update.downloading", rel.TagName, plat), false)
	isStderrTTY := term.IsTerminal(int(os.Stderr.Fd()))
	opts.OnProgress = func(p updater.DownloadProgress) {
		if !isStderrTTY {
			return
		}
		var msg string
		if p.Total > 0 {
			pct := int(p.Downloaded * 100 / p.Total)
			if pct > 100 {
				pct = 100
			}
			msg = i18n.T("update.downloading_progress", rel.TagName, plat, formatByteSize(p.Downloaded), formatByteSize(p.Total), pct, formatTransferSpeed(p.BytesPerSec))
		} else {
			msg = i18n.T("update.downloading_progress_unknown", rel.TagName, plat, formatByteSize(p.Downloaded), formatTransferSpeed(p.BytesPerSec))
		}
		if p.Attempt > 1 {
			msg += i18n.T("update.retrying_suffix", p.Attempt)
		}
		ui.StderrProgress(msg, false)
	}
	sha, err := updater.DownloadAndReplace(ctx, opts, rel, runtime.GOOS, runtime.GOARCH, exe)
	ui.StderrProgress("", true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	shortSHA := sha
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("update.done", "v"+vault.Version, rel.TagName, shortSHA))
	// Automatically keep an already-installed Antigravity plugin synced with the updated binary/version.
	if pst := plugin.InspectStatus(""); pst.Installed {
		pArgs := []string{"plugin", "install"}
		if pst.HasSidecar {
			pArgs = append(pArgs, "--with-sidecar")
		} else {
			pArgs = append(pArgs, "--no-sidecar")
		}
		var out []byte
		var pErr error
		maxTries := 1
		if runtime.GOOS == "windows" {
			maxTries = 3 // brief retry if Windows Defender is scanning the freshly swapped binary
		}
		for try := 0; try < maxTries; try++ {
			pCtx, pCancel := context.WithTimeout(ctx, 30*time.Second)
			out, pErr = exec.CommandContext(pCtx, exe, pArgs...).CombinedOutput()
			pCancel()
			if pErr == nil || ctx.Err() != nil {
				break
			}
			time.Sleep(time.Duration(try+1) * 300 * time.Millisecond)
		}
		if pErr == nil {
			fmt.Printf("  %s Synced Antigravity plugin (%s)\n", ui.SGood.Render("✓"), pst.Dir)
		} else {
			fmt.Fprintf(os.Stderr, "  %s plugin sync skipped: %v (%s)\n", ui.SAmber.Render("!"), pErr, strings.TrimSpace(string(out)))
		}
	}
	if withAgy {
		return runNativeAgyUpdate()
	}
	return 0
}
