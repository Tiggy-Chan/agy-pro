package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/plugin"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

func renderWebHelp() string {
	cmdLine := func(cmd, desc string) string {
		return "  " + ui.SHeadDim.Render(ui.Pad(cmd, 36, ui.AlignLeft)) + " " + desc + "\n"
	}
	var b strings.Builder
	b.WriteString("\n" + ui.Brand("agy-pro web") + " " + ui.SDim.Render("— "+i18n.T("web.help.tagline")) + "\n\n")
	b.WriteString(ui.SHead.Render(i18n.T("web.help.commands")) + "\n")
	b.WriteString(cmdLine("agy-pro web login [--add]", i18n.T("web.help.cmd.login")))
	b.WriteString(cmdLine("agy-pro web quota [-r|--cached]", i18n.T("web.help.cmd.quota")))
	b.WriteString(cmdLine("agy-pro web run \"<prompt>\" [opts]", i18n.T("web.help.cmd.run")))
	b.WriteString(cmdLine("agy-pro web research \"<topic>\"", i18n.T("web.help.cmd.research")))
	b.WriteString(cmdLine("agy-pro web task \"<goal>\"", i18n.T("web.help.cmd.task")))
	b.WriteString(cmdLine("agy-pro web video|music \"<prompt>\"", i18n.T("web.help.cmd.media_gen")))
	b.WriteString(cmdLine("agy-pro web canvas|ask \"<prompt>\"", i18n.T("web.help.cmd.native")))
	b.WriteString(cmdLine("agy-pro web use <email|u:N>", i18n.T("web.help.cmd.use")))
	b.WriteString(cmdLine("agy-pro web policy <mode>", i18n.T("web.help.cmd.policy")))
	b.WriteString(cmdLine("agy-pro web [status] [--json]", i18n.T("web.help.cmd.status")))
	b.WriteString(cmdLine("agy-pro web serve [-d] [--root .]", i18n.T("web.help.cmd.serve")))
	b.WriteString(cmdLine("agy-pro web stop [--browser]", i18n.T("web.help.cmd.stop")))
	b.WriteString(cmdLine("agy-pro web setup-tunnel", i18n.T("web.help.cmd.setup_tunnel")))
	b.WriteString(cmdLine("agy-pro web workspace <dir>", i18n.T("web.help.cmd.workspace")))
	b.WriteString(cmdLine("agy-pro web tasks [--id ID]", i18n.T("web.help.cmd.tasks")))
	b.WriteString(cmdLine("agy-pro web rollback [--root .]", i18n.T("web.help.cmd.rollback")))
	b.WriteString(cmdLine("agy-pro web doctor [--root .]", i18n.T("web.help.cmd.doctor")))
	b.WriteString("\n" + ui.SDim.Render("  "+i18n.T("web.help.footer")) + "\n")
	return b.String()
}

func cmdWeb(v *vault.Vault, args []string) int {
	if len(args) == 0 {
		return cmdWebStatus(v, nil)
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "-h", "--help", "help":
		fmt.Print(renderWebHelp())
		return 0
	case "login", "browser", "chrome", "open":
		return cmdWebLogin(v, rest)
	case "status", "st":
		return cmdWebStatus(v, rest)
	case "serve", "gateway", "gw":
		return cmdWebServe(v, rest)
	case "stop":
		return cmdWebStop(v, rest)
	case "setup-tunnel":
		return cmdWebSetupTunnel(v, rest)
	case "quota", "usage", "accounts":
		return cmdWebQuota(v, rest)
	case "use":
		return cmdWebUse(v, rest)
	case "strategy":
		return cmdWebStrategy(v, rest)
	case "policy":
		return cmdWebPolicy(v, rest)
	case "run", "delegate":
		return cmdWebRun(v, rest)
	case "ask", "native", "chat":
		return cmdWebNative(v, "", nil, rest)
	case "task", "agent-task":
		return cmdWebNative(v, "task", nil, rest)
	case "research", "deep-research":
		return cmdWebNative(v, "deep_research", nil, rest)
	case "video", "veo":
		return cmdWebNative(v, "video", nil, rest)
	case "music", "lyria":
		return cmdWebNative(v, "music", nil, rest)
	case "canvas":
		return cmdWebNative(v, "canvas", nil, rest)
	case "image", "img":
		return cmdWebNative(v, "image", nil, rest)
	case "media":
		return cmdWebNative(v, "", nil, rest)
	case "yt", "youtube":
		return cmdWebNative(v, "", []string{"youtube"}, rest)
	case "ext", "extensions":
		return cmdWebNative(v, "", []string{"workspace"}, rest)
	case "workspace", "ws", "root":
		return cmdWebWorkspace(v, rest)
	case "tasks", "ps":
		return cmdWebTasks(v, rest)
	case "rollback", "undo":
		return cmdWebRollback(v, rest)
	case "doctor", "check":
		return cmdWebDoctor(v, rest)
	default:
		if strings.HasPrefix(sub, "-") {
			return cmdWebStatus(v, args)
		}
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("web.err.unknown_subcmd", sub))
		fmt.Fprint(os.Stderr, renderWebHelp())
		return 2
	}
}

func cmdWebLogin(v *vault.Vault, args []string) int {
	port := webagent.DefaultCDPPort
	startURL := webagent.GeminiAppURL
	addAccount := false
	stopBrowser := false

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro web login [--add] [--devmode] [--usage] [--port 9222] [--stop]")
			return 0
		case a == "--add" || a == "-a":
			addAccount = true
			startURL = webagent.GoogleAddSessionURL
		case a == "--devmode":
			startURL = webagent.GeminiDevModeURL
		case a == "--app":
			startURL = webagent.GeminiAppURL
		case a == "--usage":
			startURL = webagent.GeminiUsageURL
		case a == "--stop":
			stopBrowser = true
		case (a == "--cdp-port" || a == "--port") && i+1 < len(args):
			if p, err := strconv.Atoi(args[i+1]); err == nil && p > 0 && p <= 65535 {
				port = p
			}
			i++
		case a == "--url" && i+1 < len(args):
			startURL = args[i+1]
			i++
		case strings.HasPrefix(a, "--url="):
			startURL = strings.TrimPrefix(a, "--url=")
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	store := webagent.NewStore(v.StateDir)
	if stopBrowser {
		if store.StopOwnedBrowser() {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.browser.stopped"))
		} else {
			fmt.Println(ui.SDim.Render(i18n.T("web.browser.none_running")))
		}
		return 0
	}

	bin, pid, cdpURL, err := webagent.LaunchIsolatedBrowser(store, port, startURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	_ = store.UpdateState(func(st *webagent.WebState) {
		st.CDPURL = cdpURL
	})
	if pid == 0 {
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.browser.reused", cdpURL))
	} else {
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.browser.launched", cdpURL, pid))
		fmt.Printf("  %s %s\n", ui.SHeadDim.Render("Browser:"), ui.SDim.Render(bin))
		fmt.Printf("  %s %s\n", ui.SHeadDim.Render("Profile:"), ui.SDim.Render(store.BrowserProfileDir()))
	}
	if addAccount {
		fmt.Printf("  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render(i18n.T("web.login.add_hint")))
	} else {
		fmt.Printf("  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render(i18n.T("web.browser.signin_hint")))
	}
	return 0
}

func cmdWebSetupTunnel(v *vault.Vault, args []string) int {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Println("Usage: agy-pro web setup-tunnel  (downloads official cloudflared binary into agy-pro state dir for macOS/Linux/Windows)")
			return 0
		}
	}
	store := webagent.NewStore(v.StateDir)
	fmt.Fprintf(os.Stderr, "%s %s\n", ui.SHeadDim.Render("·"), i18n.T("web.tunnel.installing"))
	path, downloaded, err := webagent.EnsureCloudflared(context.Background(), store)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if downloaded {
		fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.tunnel.installed"), ui.SBold.Render(path))
	} else {
		fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.tunnel.already_ready"), ui.SDim.Render(path))
	}
	return 0
}

func cmdWebStop(v *vault.Vault, args []string) int {
	stopBrowser := false
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Println("Usage: agy-pro web stop [--browser|--all]")
			return 0
		case "--browser", "--all":
			stopBrowser = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	store := webagent.NewStore(v.StateDir)
	err := webagent.RequestGatewayShutdown(context.Background(), store)
	if err == nil {
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.serve.stopped"))
	} else if errors.Is(err, webagent.ErrNoLiveGateway) {
		fmt.Println(ui.SDim.Render(i18n.T("web.stop.none_running")))
	} else {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if stopBrowser {
		if store.StopOwnedBrowser() {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.browser.stopped"))
		}
	}
	return 0
}

func cmdWebServe(v *vault.Vault, args []string) int {
	var rootDir, publicURL, tunnelMode string
	port := 0
	readOnly := false
	enableShell := false
	daemonMode := false
	daemonChild := false
	autoTunnel := false
	tunnelMode = "auto"

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro web serve [-d|--daemon] [--root <dir>] [--port <n>] [--tunnel auto|cloudflared|none] [--auto-tunnel] [--public-url <https://...>] [--read-only] [--enable-shell]")
			return 0
		case a == "-d" || a == "--daemon":
			daemonMode = true
		case a == "--_daemon-child":
			daemonChild = true
		case a == "--auto-tunnel":
			autoTunnel = true
			tunnelMode = "cloudflared"
		case (a == "--root" || a == "-C") && i+1 < len(args):
			rootDir = args[i+1]
			i++
		case strings.HasPrefix(a, "--root="):
			rootDir = strings.TrimPrefix(a, "--root=")
		case a == "--port" && i+1 < len(args):
			p, err := strconv.Atoi(args[i+1])
			if err != nil || p < 0 || p > 65535 {
				fmt.Fprintf(os.Stderr, "%s invalid --port value %q\n", ui.SRedB.Render(i18n.T("common.error_prefix")), args[i+1])
				return 2
			}
			port = p
			i++
		case strings.HasPrefix(a, "--port="):
			p, err := strconv.Atoi(strings.TrimPrefix(a, "--port="))
			if err != nil || p < 0 || p > 65535 {
				fmt.Fprintf(os.Stderr, "%s invalid --port value\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
				return 2
			}
			port = p
		case a == "--tunnel" && i+1 < len(args):
			tunnelMode = strings.ToLower(strings.TrimSpace(args[i+1]))
			i++
		case strings.HasPrefix(a, "--tunnel="):
			tunnelMode = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, "--tunnel=")))
		case a == "--public-url" && i+1 < len(args):
			publicURL = strings.TrimSpace(args[i+1])
			i++
		case strings.HasPrefix(a, "--public-url="):
			publicURL = strings.TrimSpace(strings.TrimPrefix(a, "--public-url="))
		case a == "--read-only":
			readOnly = true
		case a == "--enable-shell":
			enableShell = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	store := webagent.NewStore(v.StateDir)
	if autoTunnel && webagent.FindCloudflaredForStore(store) == "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SHeadDim.Render("·"), i18n.T("web.tunnel.installing"))
		if _, _, err := webagent.EnsureCloudflared(context.Background(), store); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
	}

	if daemonMode && !daemonChild {
		info, err := webagent.SpawnGatewayDaemon(store, webagent.DaemonServeOptions{
			Workspace:   rootDir,
			Port:        port,
			TunnelMode:  tunnelMode,
			PublicURL:   publicURL,
			ReadOnly:    readOnly,
			EnableShell: enableShell,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		fmt.Printf("%s %s (PID %d)\n", ui.SGoodB.Render("✓"), i18n.T("web.serve.daemon_started"), info.PID)
		fmt.Printf("  %s %s\n", ui.SHeadDim.Render("Workspace:"), ui.SBold.Render(info.Workspace))
		if info.PublicMCPURL != "" {
			fmt.Printf("  %s %s\n", ui.SHeadDim.Render("DevMode URL:"), ui.SGoodB.Render(info.PublicMCPURL))
		} else {
			fmt.Printf("  %s %s\n", ui.SHeadDim.Render("Local MCP:"), ui.SDim.Render(info.LocalMCPURL))
		}
		fmt.Printf("  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render(i18n.T("web.serve.daemon_stop_hint")))
		return 0
	}

	ws, err := webagent.NewWorkspace(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	gw, err := webagent.StartGateway(webagent.GatewayConfig{
		ListenAddr:  fmt.Sprintf("127.0.0.1:%d", port),
		ReadOnly:    readOnly,
		EnableShell: enableShell,
		Daemon:      daemonChild,
		Store:       store,
		Workspace:   ws,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	gw.SetShutdownHook(stop)

	var tun *webagent.Tunnel
	if publicURL != "" {
		gw.SetPublicEndpoint(publicURL, "custom")
	} else if tunnelMode == "cloudflared" || (tunnelMode == "auto" && webagent.FindCloudflaredForStore(store) != "") {
		localOrigin := "http://" + gw.Info().ListenAddr
		if !daemonChild {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SHeadDim.Render("·"), i18n.T("web.serve.starting_tunnel"))
		}
		t, tErr := webagent.StartCloudflaredTunnel(ctx, store, localOrigin, store.LogsDir(), 25*time.Second)
		if tErr != nil {
			if tunnelMode == "cloudflared" {
				_ = gw.Close(context.Background())
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), tErr)
				return 1
			}
			if !daemonChild {
				fmt.Fprintf(os.Stderr, "%s %s (%v)\n", ui.SAmber.Render("!"), i18n.T("web.serve.tunnel_fallback"), tErr)
			}
		} else {
			tun = t
			gw.SetPublicEndpoint(t.PublicURL, t.Kind)
		}
	}

	if !daemonChild {
		info := gw.Info()
		modeTag := "safe (8 tools)"
		if readOnly {
			modeTag = "read-only (5 tools)"
		} else if enableShell {
			modeTag = "safe + shell_exec (opt-in)"
		}
		var card strings.Builder
		card.WriteString(ui.Brand("agy-pro web gateway") + " " + ui.SGoodB.Render("● LIVE") + "  " + ui.SDim.Render(modeTag) + "\n")
		card.WriteString(ui.Hairline(72) + "\n")
		card.WriteString(fmt.Sprintf("  %s %s\n", ui.SHeadDim.Render(ui.Pad("Workspace", 13, ui.AlignLeft)), ui.SBold.Render(info.Workspace)))
		card.WriteString(fmt.Sprintf("  %s %s\n", ui.SHeadDim.Render(ui.Pad("Local MCP", 13, ui.AlignLeft)), ui.SDim.Render(info.LocalMCPURL)))
		if info.PublicMCPURL != "" {
			card.WriteString(fmt.Sprintf("  %s %s\n", ui.SHeadDim.Render(ui.Pad("DevMode URL", 13, ui.AlignLeft)), ui.SGoodB.Render(info.PublicMCPURL)))
			card.WriteString(fmt.Sprintf("\n  %s %s\n", ui.SAccent.Render("→"), i18n.T("web.serve.devmode_hint")))
		} else {
			card.WriteString(fmt.Sprintf("  %s %s\n", ui.SHeadDim.Render(ui.Pad("Public URL", 13, ui.AlignLeft)), ui.SAmber.Render(i18n.T("web.serve.no_tunnel", webagent.CloudflaredInstallHint()))))
		}
		card.WriteString(fmt.Sprintf("  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render(i18n.T("web.serve.hotswap_hint"))))
		fmt.Println(ui.RenderCard(card.String(), ui.TerminalColumns(80), ui.ColorRule))
	}

	if tun != nil {
		select {
		case <-ctx.Done():
		case err := <-tun.Done():
			if err != nil && !daemonChild {
				fmt.Fprintf(os.Stderr, "%s cloudflared exited: %v\n", ui.SAmber.Render("!"), err)
			}
		}
		_ = tun.Close()
	} else {
		<-ctx.Done()
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutCancel()
	_ = gw.Close(shutCtx)
	if !daemonChild {
		fmt.Fprintf(os.Stderr, "\n%s %s\n", ui.SDim.Render("·"), i18n.T("web.serve.stopped"))
	}
	return 0
}

func cmdWebQuota(v *vault.Vault, args []string) int {
	var forceRefresh, cachedOnly, asJSON, maskFlag bool
	var cdpURL string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro web quota [-r|--refresh] [--cached] [--cdp-url http://127.0.0.1:9222] [--mask] [--json]")
			return 0
		case a == "-r" || a == "--refresh":
			forceRefresh = true
		case a == "--cached":
			cachedOnly = true
		case a == "--json":
			asJSON = true
		case a == "--mask":
			maskFlag = true
		case a == "--cdp-url" && i+1 < len(args):
			cdpURL = args[i+1]
			i++
		case strings.HasPrefix(a, "--cdp-url="):
			cdpURL = strings.TrimPrefix(a, "--cdp-url=")
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	masked := maskFlag || ui.MaskEnabled()
	store := webagent.NewStore(v.StateDir)
	st := store.LoadState()
	now := float64(time.Now().UnixNano()) / 1e9

	shouldProbe := !cachedOnly && (forceRefresh || webagent.NeedsAutoRefresh(st, now))
	if shouldProbe {
		if !asJSON {
			ui.StderrProgress(i18n.T("web.quota.probing_all"), false)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		_, err := webagent.ProbeAllWebQuotas(ctx, webagent.QuotaProbeOptions{
			CDPURL: cdpURL,
			Store:  store,
		})
		cancel()
		if !asJSON {
			ui.StderrProgress("", true)
		}
		if err != nil {
			if len(st.Accounts) == 0 {
				if asJSON {
					_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"error": err.Error()})
				} else {
					fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
					fmt.Fprintf(os.Stderr, "  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render(i18n.T("web.quota.cdp_hint")))
				}
				return 1
			}
			if !asJSON {
				fmt.Fprintf(os.Stderr, "%s %s (%v)\n", ui.SAmber.Render("!"), i18n.T("web.quota.using_cached"), err)
			}
		}
		st = store.LoadState()
	}

	if asJSON {
		accts := make([]webagent.WebQuota, 0, len(st.Accounts))
		for _, a := range st.Accounts {
			if a == nil {
				continue
			}
			cp := *a
			if masked && cp.Account != "" {
				cp.Account = ui.DisplayEmail(cp.Account, true)
			}
			accts = append(accts, cp)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"strategy":       st.Strategy,
			"active_account": ui.DisplayEmail(st.ActiveAccount, masked),
			"summary":        webagent.SummarizePool(st.Accounts, float64(time.Now().UnixNano())/1e9),
			"accounts":       accts,
		})
		return 0
	}

	printWebPoolCard(st, masked)
	return 0
}

func cmdWebUse(v *vault.Vault, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println("Usage: agy-pro web use <email-substring | u:0>")
		return 0
	}
	store := webagent.NewStore(v.StateDir)
	picked, err := store.SetActiveAccount(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if picked == nil {
		fmt.Fprintf(os.Stderr, "%s no Gemini Web account matched %q (run `agy-pro web quota` first)\n", ui.SRedB.Render(i18n.T("common.error_prefix")), args[0])
		return 1
	}
	lbl := picked.Account
	if lbl == "" {
		lbl = fmt.Sprintf("u:%d", picked.AuthUser)
	}
	fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.use.ok"), ui.SBold.Render(lbl))
	return 0
}

func cmdWebStrategy(v *vault.Vault, args []string) int {
	store := webagent.NewStore(v.StateDir)
	if len(args) == 0 {
		fmt.Println(store.LoadState().Strategy)
		return 0
	}
	norm := store.SetStrategy(args[0])
	fmt.Printf("%s Gemini Web strategy → %s\n", ui.SGoodB.Render("✓"), ui.SBold.Render(norm))
	return 0
}

func cmdWebPolicy(v *vault.Vault, args []string) int {
	store := webagent.NewStore(v.StateDir)
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		cur := webagent.EffectivePolicy(store.LoadState())
		fmt.Printf("%s %s\n", ui.SHeadDim.Render(i18n.T("web.policy.current")), ui.SBold.Render(cur))
		fmt.Println(ui.SDim.Render("  " + i18n.T("web.policy.choices")))
		return 0
	}
	norm, ok := store.SetPolicy(args[0])
	if !ok {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("web.policy.invalid", args[0]))
		return 2
	}
	fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.policy.saved"), ui.SBold.Render(norm))
	if synced, err := plugin.SyncWebPolicyRule("", norm); err == nil && synced {
		fmt.Printf("  %s %s\n", ui.SGood.Render("✓"), i18n.T("web.policy.synced_plugin"))
	}
	return 0
}

func cmdWebNative(v *vault.Vault, defaultTool string, defaultExts []string, args []string) int {
	var promptParts []string
	var files []string
	exts := append([]string(nil), defaultExts...)
	var account, model, saveTo, outputPath, cdpURL, continueRef, gem string
	tool := defaultTool
	timeoutSec := 0
	asJSON := false
	rawMode := false
	readStdin := false
	allowDowngrade := false
	asyncMode := false

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(`Usage: agy-pro web ask|task|research|video|music|canvas|image|media|yt "<prompt>" [--file <path>]... [--tool task|deep_research|video|music|canvas|image] [--ext youtube,drive,gmail,...] [--gem <id|url>] [--continue <task_id|url>] [--model pro|thinking|fast] [--account <email|u:N>] [--save <path>] [--out <media_path>] [--raw|-q] [--stdin] [--allow-downgrade] [--async] [--timeout <sec>] [--json]`)
			return 0
		case (a == "--file" || a == "-f" || a == "--attach") && i+1 < len(args):
			files = append(files, args[i+1])
			i++
		case strings.HasPrefix(a, "--file="):
			files = append(files, strings.TrimPrefix(a, "--file="))
		case a == "--tool" && i+1 < len(args):
			tool = args[i+1]
			i++
		case strings.HasPrefix(a, "--tool="):
			tool = strings.TrimPrefix(a, "--tool=")
		case a == "--ext" && i+1 < len(args):
			for _, part := range strings.Split(args[i+1], ",") {
				if p := strings.TrimSpace(part); p != "" {
					exts = append(exts, p)
				}
			}
			i++
		case strings.HasPrefix(a, "--ext="):
			for _, part := range strings.Split(strings.TrimPrefix(a, "--ext="), ",") {
				if p := strings.TrimSpace(part); p != "" {
					exts = append(exts, p)
				}
			}
		case a == "--gem" && i+1 < len(args):
			gem = args[i+1]
			i++
		case strings.HasPrefix(a, "--gem="):
			gem = strings.TrimPrefix(a, "--gem=")
		case (a == "--continue" || a == "-c") && i+1 < len(args):
			continueRef = args[i+1]
			i++
		case strings.HasPrefix(a, "--continue="):
			continueRef = strings.TrimPrefix(a, "--continue=")
		case a == "--model" && i+1 < len(args):
			model = args[i+1]
			i++
		case strings.HasPrefix(a, "--model="):
			model = strings.TrimPrefix(a, "--model=")
		case (a == "--account" || a == "-a") && i+1 < len(args):
			account = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			account = strings.TrimPrefix(a, "--account=")
		case (a == "--save" || a == "--save-to") && i+1 < len(args):
			saveTo = args[i+1]
			i++
		case (a == "--out" || a == "-o") && i+1 < len(args):
			outputPath = args[i+1]
			i++
		case a == "--cdp-url" && i+1 < len(args):
			cdpURL = args[i+1]
			i++
		case a == "--timeout" && i+1 < len(args):
			if n, err := strconv.Atoi(args[i+1]); err == nil && n > 0 {
				timeoutSec = n
			}
			i++
		case a == "--async":
			asyncMode = true
		case a == "--json":
			asJSON = true
		case a == "--raw" || a == "-r" || a == "-q" || a == "--quiet":
			rawMode = true
		case a == "--stdin" || a == "-":
			readStdin = true
		case a == "--allow-downgrade":
			allowDowngrade = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		default:
			promptParts = append(promptParts, a)
		}
	}

	prompt := strings.TrimSpace(strings.Join(promptParts, " "))
	if readStdin {
		stdinBytes, sErr := io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
		if sErr != nil {
			fmt.Fprintf(os.Stderr, "%s read stdin: %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), sErr)
			return 2
		}
		stdinText := strings.TrimSpace(string(stdinBytes))
		if stdinText != "" {
			if prompt == "" {
				prompt = stdinText
			} else {
				prompt = prompt + "\n\n" + stdinText
			}
		}
	}
	if prompt == "" {
		fmt.Fprintf(os.Stderr, "%s prompt is required\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
		return 2
	}

	var timeout time.Duration
	if timeoutSec > 0 {
		timeout = time.Duration(timeoutSec) * time.Second
	}
	var chatURL, continueTask string
	if strings.HasPrefix(continueRef, "http://") || strings.HasPrefix(continueRef, "https://") {
		chatURL = continueRef
	} else {
		continueTask = continueRef
	}

	store := webagent.NewStore(v.StateDir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	wait := !asyncMode
	req := webagent.NativeRequest{
		Prompt:         prompt,
		Files:          files,
		Tool:           webagent.NormalizeNativeTool(tool),
		Extensions:     exts,
		Gem:            gem,
		Model:          model,
		AllowDowngrade: allowDowngrade,
		Account:        account,
		ChatURL:      chatURL,
		ContinueTask: continueTask,
		SaveTo:       saveTo,
		OutputPath:   outputPath,
		Wait:         &wait,
		Timeout:      timeout,
		CDPURL:       cdpURL,
	}

	if asyncMode {
		orch := webagent.NewOrchestrator(store)
		_, task, err := orch.StartNative(ctx, req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(task)
			return 0
		}
		fmt.Printf("%s %s (%s · mode=%s)\n", ui.SGoodB.Render("✓"), task.ID, i18n.T("web.run.async_started"), task.Mode)
		return 0
	}

	res, err := webagent.RunNative(ctx, store, req)
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		if err != nil {
			return 1
		}
		return 0
	}
	if err != nil {
		if rawMode {
			fmt.Fprintf(os.Stderr, "%v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		}
		return 1
	}
	if rawMode {
		if res.CanvasContent != "" {
			fmt.Println(res.CanvasContent)
		} else if res.Reply != "" {
			fmt.Println(res.Reply)
		}
		return 0
	}
	acct := res.Account
	if acct == "" {
		acct = fmt.Sprintf("u:%d", res.AuthUser)
	}
	modelSuffix := ""
	if res.ServedModel != "" {
		modelSuffix = " · " + res.ServedModel
	} else if res.Model != "" {
		modelSuffix = " · " + res.Model
	}
	fmt.Printf("%s Gemini Web [%s] (%s · %s%s · %.1fs)\n", ui.SGoodB.Render("✓"), func() string {
		if res.Tool == "" {
			return "ask"
		}
		return res.Tool
	}(), res.TaskID, acct, modelSuffix, float64(res.DurationMs)/1000.0)
	if res.PageURL != "" {
		fmt.Printf("  chat:  %s\n", ui.SDim.Render(res.PageURL))
	}
	if res.CanvasTitle != "" {
		fmt.Printf("  canvas: %s\n", ui.SBold.Render(res.CanvasTitle))
	}
	for _, vid := range res.SavedVideos {
		fmt.Printf("  video: %s\n", vid)
	}
	for _, aud := range res.SavedAudio {
		fmt.Printf("  audio: %s\n", aud)
	}
	for _, img := range res.SavedImages {
		fmt.Printf("  image: %s\n", img)
	}
	if res.SavedTo != "" {
		fmt.Printf("  saved: %s\n", res.SavedTo)
	}
	if len(res.Sources) > 0 {
		fmt.Printf("  sources: %d link(s)\n", len(res.Sources))
	}
	if res.CanvasContent != "" {
		fmt.Printf("\n%s\n", res.CanvasContent)
	} else if res.Reply != "" {
		fmt.Printf("\n%s\n", res.Reply)
	}
	return 0
}

func cmdWebRun(v *vault.Vault, args []string) int {
	var promptParts []string
	var rootDir, mode, model, cdpURL, account string
	var attachFiles []string
	readOnly := false
	noBridge := false
	asyncMode := false
	asJSON := false
	timeoutSec := 0

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro web run \"<prompt>\" [--account <email|u:N>] [--root <dir>] [--mode auto|bridge|devmode|chat] [--model pro|thinking|fast] [--read-only] [--no-bridge] [--attach <file>] [--async] [--timeout <sec>] [--cdp-url <url>] [--json]")
			return 0
		case (a == "--account" || a == "-a") && i+1 < len(args):
			account = args[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			account = strings.TrimPrefix(a, "--account=")
		case (a == "--root" || a == "-C") && i+1 < len(args):
			rootDir = args[i+1]
			i++
		case strings.HasPrefix(a, "--root="):
			rootDir = strings.TrimPrefix(a, "--root=")
		case a == "--mode" && i+1 < len(args):
			mode = args[i+1]
			i++
		case strings.HasPrefix(a, "--mode="):
			mode = strings.TrimPrefix(a, "--mode=")
		case a == "--model" && i+1 < len(args):
			model = args[i+1]
			i++
		case strings.HasPrefix(a, "--model="):
			model = strings.TrimPrefix(a, "--model=")
		case a == "--cdp-url" && i+1 < len(args):
			cdpURL = args[i+1]
			i++
		case strings.HasPrefix(a, "--cdp-url="):
			cdpURL = strings.TrimPrefix(a, "--cdp-url=")
		case a == "--attach" && i+1 < len(args):
			attachFiles = append(attachFiles, args[i+1])
			i++
		case a == "--timeout" && i+1 < len(args):
			if n, err := strconv.Atoi(args[i+1]); err == nil && n > 0 {
				timeoutSec = n
			}
			i++
		case a == "--read-only":
			readOnly = true
		case a == "--no-bridge":
			noBridge = true
		case a == "--async":
			asyncMode = true
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		default:
			promptParts = append(promptParts, a)
		}
	}

	prompt := strings.TrimSpace(strings.Join(promptParts, " "))
	if prompt == "" {
		fmt.Fprintf(os.Stderr, "%s prompt is required\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
		return 2
	}

	store := webagent.NewStore(v.StateDir)
	orch := webagent.NewOrchestrator(store)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	req := webagent.DelegateRequest{
		Prompt:      prompt,
		Workspace:   rootDir,
		Account:     account,
		Mode:        mode,
		Model:       model,
		ReadOnly:    readOnly,
		AttachFiles: attachFiles,
		CDPURL:      cdpURL,
		Wait:        !asyncMode,
		TimeoutSec:  timeoutSec,
	}
	if noBridge {
		f := false
		req.ToolBridge = &f
	}

	if !asJSON {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SHeadDim.Render("✦"), i18n.T("web.run.dispatching"))
	}
	task, err := orch.Start(ctx, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(task)
		if task.Status == webagent.TaskFailed || task.Status == webagent.TaskNeedsHuman {
			return 1
		}
		return 0
	}

	switch task.Status {
	case webagent.TaskNeedsHuman:
		fmt.Fprintf(os.Stderr, "%s [%s] %s\n", ui.SAmberB.Render("!"), task.ID, task.NeedsHumanReason)
		return 2
	case webagent.TaskFailed:
		fmt.Fprintf(os.Stderr, "%s [%s] %s\n", ui.SRedB.Render("✗"), task.ID, task.Error)
		return 1
	case webagent.TaskRunning:
		fmt.Printf("%s %s (%s · mode=%s)\n", ui.SGoodB.Render("✓"), task.ID, i18n.T("web.run.async_started"), task.Mode)
		return 0
	default:
		acctTag := task.Account
		if acctTag == "" {
			acctTag = fmt.Sprintf("u:%d", task.AuthUser)
		}
		fmt.Printf("%s %s (%s · %s · tools=%d)\n", ui.SGoodB.Render("✓"), ui.SBold.Render(task.ID), acctTag, task.Mode, task.ToolCalls)
		if task.FailoverFrom != "" {
			fmt.Printf("  %s %s → %s\n", ui.SAmber.Render("↻ failover:"), task.FailoverFrom, acctTag)
		}
		if task.Report != nil {
			fmt.Println("\n" + task.Report.Summary)
			if len(task.FilesChanged) > 0 {
				fmt.Printf("\n%s %s\n", ui.SHeadDim.Render("Files changed:"), strings.Join(task.FilesChanged, ", "))
			}
			if task.Report.Verification != "" {
				fmt.Printf("%s %s\n", ui.SHeadDim.Render("Verification:"), task.Report.Verification)
			}
		} else if task.ReplyExcerpt != "" {
			fmt.Println("\n" + task.ReplyExcerpt)
		}
		if task.QuotaNote != "" {
			fmt.Printf("\n%s %s\n", ui.SAmber.Render("! Quota:"), task.QuotaNote)
		}
		return 0
	}
}

func cmdWebStatus(v *vault.Vault, args []string) int {
	var asJSON, maskFlag bool
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Print(renderWebHelp())
			return 0
		case "--json":
			asJSON = true
		case "--mask":
			maskFlag = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	masked := maskFlag || ui.MaskEnabled()
	store := webagent.NewStore(v.StateDir)
	st := store.LoadState()
	live, _ := webagent.QueryLiveGatewayStatus(context.Background(), store)
	now := float64(time.Now().UnixNano()) / 1e9
	sum := webagent.SummarizePool(st.Accounts, now)

	cdpURL := st.CDPURL
	if cdpURL == "" {
		cdpURL = fmt.Sprintf("http://127.0.0.1:%d", webagent.DefaultCDPPort)
	}
	pCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	ver, targets, cdpErr := webagent.DiscoverCDP(pCtx, cdpURL)
	cancel()

	if asJSON {
		out := map[string]any{
			"gateway":       live,
			"cdp_url":       cdpURL,
			"cdp_connected": cdpErr == nil,
			"cdp_tabs":      len(targets),
			"has_profile":   store.HasBrowserProfile(),
			"strategy":      st.Strategy,
			"pool_summary":  sum,
			"accounts":      st.Accounts,
			"recent_tasks":  st.Tasks,
			"recent_audit":  st.Audit,
		}
		if ver != nil {
			out["cdp_browser"] = ver.Browser
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}

	var b strings.Builder
	b.WriteString(ui.Brand("agy-pro web") + " " + ui.SDim.Render("· "+i18n.T("web.status.title")) + "\n")
	b.WriteString(ui.Hairline(72) + "\n")

	if cdpErr == nil && ver != nil {
		b.WriteString(fmt.Sprintf("  %s %s (%s, %d tabs)\n", ui.SHeadDim.Render(ui.Pad("Browser", 12, ui.AlignLeft)), ui.SGoodB.Render("● CDP LIVE"), ver.Browser, len(targets)))
	} else if store.HasBrowserProfile() {
		b.WriteString(fmt.Sprintf("  %s %s\n", ui.SHeadDim.Render(ui.Pad("Browser", 12, ui.AlignLeft)), ui.SGood.Render("● auto-headless standby")))
	} else {
		b.WriteString(fmt.Sprintf("  %s %s  %s\n", ui.SHeadDim.Render(ui.Pad("Browser", 12, ui.AlignLeft)), ui.SAmber.Render("○ sign-in needed"), ui.SDim.Render("(agy-pro web login)")))
	}

	if live != nil && live.Gateway != nil {
		tag := "● LIVE"
		if live.Gateway.Daemon {
			tag = "● DAEMON"
		}
		b.WriteString(fmt.Sprintf("  %s %s (%s)\n", ui.SHeadDim.Render(ui.Pad("Gateway", 12, ui.AlignLeft)), ui.SGoodB.Render(tag), live.Gateway.Workspace))
		if live.Gateway.PublicMCPURL != "" {
			b.WriteString(fmt.Sprintf("  %s %s\n", ui.SHeadDim.Render(ui.Pad("DevMode URL", 12, ui.AlignLeft)), ui.SAccent.Render(live.Gateway.PublicMCPURL)))
		}
	} else {
		b.WriteString(fmt.Sprintf("  %s %s\n", ui.SHeadDim.Render(ui.Pad("Gateway", 12, ui.AlignLeft)), ui.SDim.Render("○ optional (Tool-Bridge works without gateway; DevMode: `agy-pro web serve -d`)")))
	}

	if len(st.Accounts) > 0 {
		b.WriteString("  " + formatWebPoolOneLine(st, masked, now) + "\n")
	} else {
		b.WriteString(fmt.Sprintf("  %s %s\n", ui.SHeadDim.Render(ui.Pad("Web Pool", 12, ui.AlignLeft)), ui.SDim.Render(i18n.T("web.quota.none_hint"))))
	}

	if len(st.Tasks) > 0 {
		last := st.Tasks[len(st.Tasks)-1]
		b.WriteString(fmt.Sprintf("  %s %s [%s] %s\n", ui.SHeadDim.Render(ui.Pad("Last Task", 12, ui.AlignLeft)), ui.SBold.Render(last.ID), last.Status, ui.SDim.Render(ui.Truncate(last.Prompt, 42))))
	}
	fmt.Println(ui.RenderCard(b.String(), ui.TerminalColumns(80), ui.ColorRule))
	return 0
}

func cmdWebWorkspace(v *vault.Vault, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println("Usage: agy-pro web workspace <dir>")
		return 0
	}
	store := webagent.NewStore(v.StateDir)
	updated, err := webagent.RequestWorkspaceSwitch(context.Background(), store, args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("web.workspace.switched"), ui.SBold.Render(updated.Workspace))
	return 0
}

func cmdWebTasks(v *vault.Vault, args []string) int {
	var idFilter string
	var asJSON bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro web tasks [--id <task_id>] [--json]")
			return 0
		case a == "--id" && i+1 < len(args):
			idFilter = args[i+1]
			i++
		case a == "--json":
			asJSON = true
		default:
			idFilter = a
		}
	}
	store := webagent.NewStore(v.StateDir)
	if idFilter != "" {
		t := store.FindTask(idFilter)
		if t == nil {
			fmt.Fprintf(os.Stderr, "%s task %q not found\n", ui.SRedB.Render(i18n.T("common.error_prefix")), idFilter)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(t)
			return 0
		}
		fmt.Printf("%s [%s] acct=%s mode=%s model=%s tools=%d\n", ui.SBold.Render(t.ID), t.Status, t.Account, t.Mode, t.Model, t.ToolCalls)
		if t.Workspace != "" {
			fmt.Printf("Workspace: %s\n", t.Workspace)
		}
		fmt.Printf("Prompt:    %s\n", t.Prompt)
		if t.PageURL != "" {
			fmt.Printf("Chat URL:  %s\n", ui.SDim.Render(t.PageURL))
		}
		if t.CanvasTitle != "" {
			fmt.Printf("Canvas:    %s\n", ui.SBold.Render(t.CanvasTitle))
		}
		for _, vPath := range t.SavedVideos {
			fmt.Printf("Video:     %s\n", vPath)
		}
		for _, aPath := range t.SavedAudio {
			fmt.Printf("Audio:     %s\n", aPath)
		}
		for _, iPath := range t.SavedImages {
			fmt.Printf("Image:     %s\n", iPath)
		}
		if t.SavedTo != "" {
			fmt.Printf("Saved:     %s\n", t.SavedTo)
		}
		if len(t.Sources) > 0 {
			fmt.Printf("Sources (%d):\n", len(t.Sources))
			for _, s := range t.Sources {
				fmt.Printf("  - %s\n", s)
			}
		}
		if t.Report != nil && t.Report.Summary != "" {
			fmt.Printf("\n%s\n", t.Report.Summary)
		} else if t.ReplyExcerpt != "" {
			fmt.Printf("\n%s\n", t.ReplyExcerpt)
		} else if t.NeedsHumanReason != "" {
			fmt.Printf("\nNeeds human: %s\n", t.NeedsHumanReason)
		} else if t.Error != "" {
			fmt.Printf("\nError: %s\n", t.Error)
		}
		return 0
	}

	tasks := store.LoadState().Tasks
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(tasks)
		return 0
	}
	if len(tasks) == 0 {
		fmt.Println(ui.SDim.Render(i18n.T("web.tasks.empty")))
		return 0
	}
	for i := len(tasks) - 1; i >= 0 && i >= len(tasks)-15; i-- {
		t := tasks[i]
		badge := webagent.FormatTaskArtifactBadges(t)
		fmt.Printf("  %s  %-11s  %-14s  %-12s  %s\n",
			ui.SAccent.Render(t.ID),
			string(t.Status),
			ui.Truncate(t.Mode, 14),
			ui.SDim.Render(ui.Truncate(badge, 12)),
			ui.Truncate(t.Prompt, 48))
	}
	return 0
}

func cmdWebRollback(v *vault.Vault, args []string) int {
	var rootDir string
	for i := 0; i < len(args); i++ {
		if (args[i] == "--root" || args[i] == "-C") && i+1 < len(args) {
			rootDir = args[i+1]
			i++
		} else if args[i] == "-h" || args[i] == "--help" {
			fmt.Println("Usage: agy-pro web rollback [--root <dir>]")
			return 0
		}
	}
	store := webagent.NewStore(v.StateDir)
	res, err := webagent.RequestGatewayRollback(context.Background(), store, rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Printf("%s Rolled back snapshot %s (restored=%d, deleted=%d)\n",
		ui.SGoodB.Render("✓"), ui.SBold.Render(res.SnapshotID), len(res.Restored), len(res.Deleted))
	return 0
}

func cmdWebDoctor(v *vault.Vault, args []string) int {
	var rootDir, cdpURL string
	var asJSON, live bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro web doctor [--live] [--root <dir>] [--cdp-url <url>] [--json]")
			return 0
		case a == "--live":
			live = true
		case (a == "--root" || a == "-C") && i+1 < len(args):
			rootDir = args[i+1]
			i++
		case a == "--cdp-url" && i+1 < len(args):
			cdpURL = args[i+1]
			i++
		case a == "--json":
			asJSON = true
		}
	}
	store := webagent.NewStore(v.StateDir)
	if live && !asJSON {
		ui.StderrProgress("Running live Gemini Web DOM contract probe...", false)
	}
	rep := webagent.RunDoctorWithOptions(context.Background(), store, rootDir, cdpURL, live)
	if live && !asJSON {
		ui.StderrProgress("", true)
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}
	var b strings.Builder
	b.WriteString(ui.Brand("agy-pro web doctor") + "\n")
	b.WriteString(ui.Hairline(72) + "\n")
	for _, c := range rep.Checks {
		icon := ui.SGoodB.Render("✓")
		if !c.OK && !c.Warn {
			icon = ui.SRedB.Render("✗")
		} else if c.Warn {
			icon = ui.SAmberB.Render("!")
		}
		b.WriteString(fmt.Sprintf("  %s %s %s\n", icon, ui.SHeadDim.Render(ui.Pad(c.Name, 12, ui.AlignLeft)), c.Detail))
		if c.Hint != "" {
			b.WriteString(fmt.Sprintf("    %s %s\n", ui.SDim.Render("↳"), ui.SDim.Render(c.Hint)))
		}
	}
	fmt.Println(ui.RenderCard(b.String(), ui.TerminalColumns(80), ui.ColorRule))
	return 0
}

func printWebPoolCard(st *webagent.WebState, masked bool) {
	now := float64(time.Now().UnixNano()) / 1e9
	sum := webagent.SummarizePool(st.Accounts, now)
	cardW := ui.TerminalColumns(96)
	innerW := cardW - 6
	if innerW < 64 {
		innerW = 64
	}

	var b strings.Builder
	head := ui.Brand("Gemini Web Pool") + "  " + ui.SAccent.Render(st.Strategy) +
		ui.SDim.Render(fmt.Sprintf(" · %d/%d ready · %d paid", sum.ReadyAccounts, sum.TotalAccounts, sum.PaidAccounts))
	if sum.KnownCount > 0 {
		head += ui.SDim.Render(fmt.Sprintf(" · 5h Σ%.0f%% · 7d Σ%.0f%%", sum.H5Sum, sum.D7Sum))
	}
	b.WriteString(head + "\n")
	b.WriteString(ui.Hairline(innerW) + "\n")

	if len(st.Accounts) == 0 {
		b.WriteString("  " + ui.SDim.Render(i18n.T("web.quota.none_hint")) + "\n")
		fmt.Println(ui.RenderCard(b.String(), cardW, ui.ColorRule))
		return
	}

	barW := 8
	var rows [][]string
	for _, a := range st.Accounts {
		if a == nil {
			continue
		}
		isAct := st.ActiveAccount != "" && strings.EqualFold(a.Account, st.ActiveAccount)
		dot := ui.SDim.Render("○")
		if isAct {
			dot = ui.SGoodB.Render("●")
		}
		name := a.Account
		if name == "" {
			name = fmt.Sprintf("u:%d", a.AuthUser)
		} else {
			name = ui.DisplayEmail(name, masked)
		}
		if isAct {
			name = ui.SBold.Render(name)
		}
		plan := a.Plan
		if plan == "" {
			plan = "-"
		} else {
			plan = strings.TrimPrefix(plan, "Google AI ")
		}
		if a.IsPaidPlan() {
			plan = ui.SAccentB.Render(plan)
		} else {
			plan = ui.SDim.Render(plan)
		}

		ok, why := a.Available(now)
		stCell := ui.SGood.Render("READY")
		if !ok {
			if why == "cooling" && a.CooldownUntil > now {
				stCell = ui.SAmber.Render("❄" + vault.FmtDuration(a.CooldownUntil-now))
			} else if why == "login" {
				stCell = ui.SAmberB.Render("LOGIN")
			} else {
				stCell = ui.SRed.Render(strings.ToUpper(why))
			}
		}
		rows = append(rows, []string{
			fmt.Sprintf("%s u:%d", dot, a.AuthUser),
			name,
			plan,
			ui.RenderBar(a.H5Used, barW),
			ui.RenderBar(a.D7Used, barW),
			stCell,
		})
	}
	headers := []string{"SLOT", "ACCOUNT", "PLAN", "WEB 5H", "WEB 7D", "STATUS"}
	aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft}
	b.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 1))
	fmt.Println(ui.RenderCard(b.String(), cardW, ui.ColorRule))
	fmt.Printf("  %s  %s  ·  %s\n",
		ui.KeyHint("agy-pro web login --add", i18n.T("web.hint.add_acct")),
		ui.KeyHint("agy-pro web use <acct>", i18n.T("web.hint.use")),
		ui.KeyHint("agy-pro web quota -r", i18n.T("status.hint.refresh")),
	)
}

func formatWebPoolOneLine(st *webagent.WebState, masked bool, now float64) string {
	if st == nil || len(st.Accounts) == 0 {
		return ""
	}
	sum := webagent.SummarizePool(st.Accounts, now)
	parts := []string{
		ui.SHeadDim.Render(ui.Pad("Web Pool", 12, ui.AlignLeft)) +
			ui.SGoodB.Render(fmt.Sprintf("%d/%d ready", sum.ReadyAccounts, sum.TotalAccounts)),
	}
	if sum.PaidAccounts > 0 {
		parts = append(parts, ui.SAccentB.Render(fmt.Sprintf("Pro×%d", sum.PaidAccounts)))
	}
	if sum.KnownCount > 0 {
		parts = append(parts, fmt.Sprintf("5h Σ%.0f%% · 7d Σ%.0f%%", sum.H5Sum, sum.D7Sum))
	}
	if st.ActiveAccount != "" {
		parts = append(parts, ui.SDim.Render(ui.DisplayEmail(st.ActiveAccount, masked)))
	}
	return strings.Join(parts, ui.SDim.Render(" · "))
}

func printStatusWebSummary(v *vault.Vault, masked, forceShow bool) {
	store := webagent.NewStore(v.StateDir)
	st := store.LoadState()
	if !forceShow && len(st.Accounts) == 0 {
		return
	}
	if len(st.Accounts) == 0 {
		fmt.Println("  " + ui.SHeadDim.Render("Web AI: ") + ui.SDim.Render(i18n.T("web.quota.none_hint")))
		return
	}
	now := float64(time.Now().UnixNano()) / 1e9
	fmt.Println("  " + formatWebPoolOneLine(st, masked, now))
}
