package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/desktop"
	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/plugin"
	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func cmdApp(v *vault.Vault, args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "help":
			fmt.Println(i18n.T("app.usage"))
			return 0
		case "status":
			return cmdAppStatus(v, args[1:])
		case "switch":
			return cmdAppSwitch(v, args[1:])
		}
	}

	var acctNeedle, appBinOverride string
	var restart, noAutoSwitch, installShortcut bool
	var hasReserve bool
	var reservePct float64
	var passArgs []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			passArgs = append(passArgs, args[i+1:]...)
			break
		}
		switch {
		case (a == "--account" || a == "-a") && i+1 < len(args):
			acctNeedle = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			acctNeedle = strings.TrimPrefix(a, "--account=")
		case a == "--bin" && i+1 < len(args):
			appBinOverride = args[i+1]
			i++
		case strings.HasPrefix(a, "--bin="):
			appBinOverride = strings.TrimPrefix(a, "--bin=")
		case a == "--reserve" && i+1 < len(args):
			val, err := strconv.ParseFloat(strings.TrimSuffix(args[i+1], "%"), 64)
			if err != nil || val < 0 || val > 50 {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("run.err.reserve_range"))
				return 2
			}
			hasReserve = true
			reservePct = val
			i++
		case strings.HasPrefix(a, "--reserve="):
			raw := strings.TrimSuffix(strings.TrimPrefix(a, "--reserve="), "%")
			val, err := strconv.ParseFloat(raw, 64)
			if err != nil || val < 0 || val > 50 {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("run.err.reserve_range"))
				return 2
			}
			hasReserve = true
			reservePct = val
		case a == "--restart":
			restart = true
		case a == "--no-auto-switch":
			noAutoSwitch = true
		case a == "--install-shortcut":
			installShortcut = true
		case strings.HasPrefix(a, "-psn_"):
			// Ignore macOS LaunchServices process serial number flag when opened via .app bundle
		default:
			if strings.HasPrefix(a, "-") {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
				return 2
			}
			passArgs = append(passArgs, a)
		}
	}

	if installShortcut {
		exe, err := os.Executable()
		if err != nil || exe == "" {
			fmt.Fprintf(os.Stderr, "%s cannot locate agy-pro binary: %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		dst, err := desktop.InstallShortcut(exe)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("app.shortcut_installed", dst))
		return 0
	}

	appBin := appBinOverride
	if appBin == "" {
		appBin = desktop.FindDesktopBinary()
	}
	if appBin == "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("app.not_found"))
		return 1
	}

	// Single-instance Electron guard: warn if Desktop App is already running unless --restart was passed.
	if running := desktop.FindRunningDesktopPIDs(); len(running) > 0 {
		if !restart {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmberB.Render("!"), i18n.T("app.already_running", len(running)))
			return 1
		}
		ui.StderrProgress(i18n.T("app.restarting"), false)
		err := desktop.StopDesktopProcesses(running, 10*time.Second)
		if err == nil {
			desktop.WaitSupervisorExit(v.StateDir, 5*time.Second)
		}
		ui.StderrProgress("", true)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
	}

	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)
	if len(order) == 0 {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.pool_empty_short", "agy-pro auth login", "agy-pro auth import"))
		return 1
	}

	effReserve := st.ReservePct
	if hasReserve {
		effReserve = reservePct
	}
	now := float64(time.Now().UnixNano()) / 1e9
	quotas := quota.Effective(st, now)
	var chosen string
	if acctNeedle != "" {
		matched, errMsg := matchEmail(order, acctNeedle)
		if matched == "" {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
			return 2
		}
		chosen = matched
	} else {
		picked, _ := router.Pick(order, st, quotas, false, effReserve, now)
		if picked != "" {
			chosen = picked
		} else if st.Active != "" && accounts[st.Active] != nil {
			chosen = st.Active
		} else {
			chosen = order[0]
		}
	}

	if v.IsDefaultStateDir() && os.Getenv("AGY_PRO_NO_PLUGIN") != "1" {
		if exe, err := os.Executable(); err == nil && exe != "" {
			_ = plugin.EnsureSlashHook(exe)
		}
	}

	masked := ui.MaskEnabled()
	fmt.Printf("%s %s\n", ui.SGoodB.Render("▸"), i18n.T("app.launching", ui.SBold.Render(ui.DisplayEmail(chosen, masked)), ui.SDim.Render(appBin)))
	fmt.Printf("  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render(i18n.T("app.live_hint")))

	ctx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	code, err := desktop.LaunchDesktop(ctx, desktop.LaunchOptions{
		Vault:        v,
		AgyBin:       vault.FindAgyBinary(),
		AppBin:       appBin,
		InitialEmail: chosen,
		ReservePct:   effReserve,
		AutoSwitch:   !noAutoSwitch,
		Notify:       !st.NotifyDisabled,
		ExtraArgs:    passArgs,
		OnSwitch: func(oldEmail, newEmail, reason string) {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SGoodB.Render("↻"), i18n.T("app.switched_log", ui.DisplayEmail(oldEmail, masked), ui.DisplayEmail(newEmail, masked), reason))
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	return code
}

func cmdAppStatus(v *vault.Vault, args []string) int {
	asJSON := false
	maskFlag := false
	for _, a := range args {
		switch a {
		case "--json":
			asJSON = true
		case "--mask":
			maskFlag = true
		case "-h", "--help":
			fmt.Println("Usage: agy-pro app status [--mask] [--json]")
			return 0
		}
	}
	masked := maskFlag || ui.MaskEnabled()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	st, err := desktop.QueryLiveStatus(ctx, v.StateDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if asJSON {
		if st == nil {
			fmt.Println(`{"managed":false}`)
			return 0
		}
		cp := st.PublicCopy()
		cp.ActiveEmail = ui.DisplayEmail(cp.ActiveEmail, masked)
		for i := range cp.History {
			cp.History[i].From = ui.DisplayEmail(cp.History[i].From, masked)
			cp.History[i].To = ui.DisplayEmail(cp.History[i].To, masked)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"managed": true, "state": cp})
		return 0
	}
	if st == nil {
		fmt.Printf("%s %s\n", ui.SDim.Render("○"), i18n.T("app.status_unmanaged"))
		return 0
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("●"), i18n.T("app.status_managed", ui.SBold.Render(ui.DisplayEmail(st.ActiveEmail, masked)), st.FailoverCount, st.ProxyAddr))
	return 0
}

func cmdAppSwitch(v *vault.Vault, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println("Usage: agy-pro app switch <account-keyword>")
		if len(args) > 0 {
			return 0
		}
		return 2
	}
	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)
	matched, errMsg := matchEmail(order, args[0])
	if matched == "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	updated, err := desktop.RequestLiveSwitch(ctx, v.StateDir, matched, "cli app switch")
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("app.switched_ok", ui.SBold.Render(ui.DisplayEmail(updated.ActiveEmail, ui.MaskEnabled()))))
	return 0
}
