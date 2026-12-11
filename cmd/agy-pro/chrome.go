package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

const minAgyBrowserChromeMajor = 144

var reChromeVersion = regexp.MustCompile(`\b(\d{2,3})\.\d+\.\d+(?:\.\d+)?\b`)

type chromeReadiness struct {
	BrowserPath    string `json:"browser_path"`
	BrowserVersion string `json:"browser_version,omitempty"`
	MajorVersion   int    `json:"major_version,omitempty"`
	VersionOK      bool   `json:"version_ok"`
	NodePath       string `json:"node_path,omitempty"`
	NpxPath        string `json:"npx_path,omitempty"`
	NpxOK          bool   `json:"npx_ok"`
	CDPURL         string `json:"cdp_url"`
	CDPConnected   bool   `json:"cdp_connected"`
	CDPBrowser     string `json:"cdp_browser,omitempty"`
	CDPTabs        int    `json:"cdp_tabs,omitempty"`
	Ready          bool   `json:"ready"`
}

func parseChromeVersionOutput(raw string) (full string, major int) {
	m := reChromeVersion.FindStringSubmatch(raw)
	if len(m) < 2 {
		return strings.TrimSpace(raw), 0
	}
	n, _ := strconv.Atoi(m[1])
	return m[0], n
}

func detectChromeVersion(binPath string) (full string, major int) {
	if strings.TrimSpace(binPath) == "" {
		return "", 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	c := exec.CommandContext(ctx, binPath, "--version")
	c.Stdin = nil
	vault.DetachCmd(c)
	out, err := c.CombinedOutput()
	if err == nil && len(out) > 0 {
		if f, m := parseChromeVersionOutput(string(out)); m > 0 {
			return f, m
		}
	}
	// Windows fallback: Chrome on Windows often ignores --version; inspect parent directory version folders.
	if runtime.GOOS == "windows" {
		if entries, rErr := os.ReadDir(filepath.Dir(binPath)); rErr == nil {
			for _, e := range entries {
				if e.IsDir() {
					if f, m := parseChromeVersionOutput(e.Name()); m > major {
						full, major = f, m
					}
				}
			}
		}
	}
	return full, major
}

func inspectChromeReadiness(port int) chromeReadiness {
	if port <= 0 {
		port = webagent.DefaultCDPPort
	}
	res := chromeReadiness{
		CDPURL: fmt.Sprintf("http://127.0.0.1:%d", port),
	}
	res.BrowserPath = webagent.FindBrowserBinary()
	if res.BrowserPath != "" {
		res.BrowserVersion, res.MajorVersion = detectChromeVersion(res.BrowserPath)
		res.VersionOK = res.MajorVersion >= minAgyBrowserChromeMajor
	}
	if np, err := exec.LookPath("node"); err == nil {
		res.NodePath = np
	}
	if xp, err := exec.LookPath("npx"); err == nil {
		res.NpxPath = xp
		res.NpxOK = true
	}
	pCtx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	if ver, targets, err := webagent.DiscoverCDP(pCtx, res.CDPURL); err == nil && ver != nil {
		res.CDPConnected = true
		res.CDPBrowser = ver.Browser
		res.CDPTabs = len(targets)
		if !res.VersionOK {
			if f, m := parseChromeVersionOutput(ver.Browser); m >= minAgyBrowserChromeMajor {
				res.BrowserVersion = f
				res.MajorVersion = m
				res.VersionOK = true
			}
		}
	}
	res.Ready = res.VersionOK && res.NpxOK
	return res
}

func cmdChrome(v *vault.Vault, args []string) int {
	sub := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		rest = args[1:]
	}

	port := webagent.DefaultCDPPort
	asJSON := false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println("Usage: agy-pro chrome [status|inspect|launch] [--port <9222>] [--json]")
			return 0
		case a == "--port" && i+1 < len(rest):
			if p, err := strconv.Atoi(rest[i+1]); err == nil && p > 0 && p <= 65535 {
				port = p
			}
			i++
		case strings.HasPrefix(a, "--port="):
			if p, err := strconv.Atoi(strings.TrimPrefix(a, "--port=")); err == nil && p > 0 && p <= 65535 {
				port = p
			}
		case a == "--json":
			asJSON = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	switch sub {
	case "help", "-h", "--help":
		fmt.Println("Usage: agy-pro chrome [status|inspect|launch] [--port <9222>] [--json]")
		return 0
	case "inspect", "enable":
		bin := webagent.FindBrowserBinary()
		if bin == "" {
			fmt.Fprintf(os.Stderr, "%s no Chrome/Chromium binary found (set AGY_PRO_CHROME=/path/to/chrome)\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
			return 1
		}
		cmd := exec.Command(bin, "chrome://inspect/#remote-debugging")
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		vault.DetachCmd(cmd)
		if err := cmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "%s open chrome://inspect failed: %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		_ = cmd.Process.Release()
		fmt.Printf("%s Opened %s in Chrome.\n", ui.SGoodB.Render("✓"), ui.SAccent.Render("chrome://inspect/#remote-debugging"))
		fmt.Printf("  %s Toggle %s, then run %s in agy.\n",
			ui.SDim.Render("↳"),
			ui.SBold.Render("Allow remote debugging for this browser instance"),
			ui.SAccent.Render("/browser <task>"))
		return 0
	case "launch", "start":
		st := inspectChromeReadiness(port)
		if st.CDPConnected {
			fmt.Printf("%s Chrome remote debugging already live at %s (%s, %d tab(s))\n",
				ui.SGoodB.Render("✓"), ui.SAccent.Render(st.CDPURL), st.CDPBrowser, st.CDPTabs)
			return 0
		}
		store := webagent.NewStore(v.StateDir)
		_, pid, cdpURL, err := webagent.LaunchIsolatedBrowser(store, port, "chrome://inspect/#remote-debugging")
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		fmt.Printf("%s Launched debug-ready Chrome (pid=%d) at %s\n", ui.SGoodB.Render("✓"), pid, ui.SAccent.Render(cdpURL))
		fmt.Printf("  %s You can now run %s in agy CLI.\n", ui.SDim.Render("↳"), ui.SAccent.Render("/browser <task>"))
		return 0
	case "status", "check":
		res := inspectChromeReadiness(port)
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(res)
			return 0
		}
		var b strings.Builder
		b.WriteString(ui.Brand("agy-pro chrome") + "  " + ui.SDim.Render("Antigravity CLI /browser helper") + "\n")
		b.WriteString(ui.Hairline(72) + "\n")
		if res.BrowserPath == "" {
			b.WriteString(fmt.Sprintf("  %s %s %s\n", ui.SRedB.Render("✗"), ui.SHeadDim.Render(ui.Pad("chrome", 12, ui.AlignLeft)), "not found (install Google Chrome v144+)"))
		} else if res.VersionOK {
			b.WriteString(fmt.Sprintf("  %s %s %s %s\n", ui.SGoodB.Render("✓"), ui.SHeadDim.Render(ui.Pad("chrome", 12, ui.AlignLeft)), res.BrowserPath, ui.SGood.Render("v"+res.BrowserVersion+" (>=144)")))
		} else {
			verLabel := "version unknown"
			if res.BrowserVersion != "" {
				verLabel = fmt.Sprintf("v%s (requires >=%d)", res.BrowserVersion, minAgyBrowserChromeMajor)
			}
			b.WriteString(fmt.Sprintf("  %s %s %s %s\n", ui.SAmberB.Render("!"), ui.SHeadDim.Render(ui.Pad("chrome", 12, ui.AlignLeft)), res.BrowserPath, ui.SAmber.Render(verLabel)))
		}
		if res.NpxOK {
			b.WriteString(fmt.Sprintf("  %s %s %s\n", ui.SGoodB.Render("✓"), ui.SHeadDim.Render(ui.Pad("npx", 12, ui.AlignLeft)), res.NpxPath+" (chrome-devtools-mcp ready)"))
		} else {
			b.WriteString(fmt.Sprintf("  %s %s %s\n", ui.SRedB.Render("✗"), ui.SHeadDim.Render(ui.Pad("npx", 12, ui.AlignLeft)), "not found on PATH (install Node.js for /browser)"))
		}
		if res.CDPConnected {
			b.WriteString(fmt.Sprintf("  %s %s %s (%d tab(s))\n", ui.SGoodB.Render("✓"), ui.SHeadDim.Render(ui.Pad("remote-dbg", 12, ui.AlignLeft)), res.CDPURL+" · "+res.CDPBrowser, res.CDPTabs))
		} else {
			b.WriteString(fmt.Sprintf("  %s %s %s\n", ui.SAmberB.Render("!"), ui.SHeadDim.Render(ui.Pad("remote-dbg", 12, ui.AlignLeft)), fmt.Sprintf("not listening on %s (or using Chrome native inspect toggle)", res.CDPURL)))
			b.WriteString(fmt.Sprintf("    %s Run %s to open %s, or %s\n",
				ui.SDim.Render("↳"),
				ui.SAccent.Render("agy-pro chrome inspect"),
				ui.SDim.Render("chrome://inspect/#remote-debugging"),
				ui.SAccent.Render("agy-pro chrome launch")))
		}
		b.WriteString(ui.Hairline(72) + "\n")
		b.WriteString(fmt.Sprintf("  %s %s\n", ui.SDim.Render("Tip:"), ui.SDim.Render("In agy CLI, run `/browser <task>` (add `use Opus 5.5` or `Gemini 4 Neon` for complex pages).")))
		fmt.Println(ui.RenderCard(b.String(), ui.TerminalColumns(80), ui.ColorRule))
		return 0
	default:
		fmt.Fprintf(os.Stderr, "%s unknown chrome subcommand %q (expected status, inspect, or launch)\n", ui.SRedB.Render(i18n.T("common.error_prefix")), sub)
		return 2
	}
}
