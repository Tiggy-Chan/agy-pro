package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/plugin"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func cmdPlugin(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Println(i18n.T("plugin.usage"))
		return 0
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "install":
		return cmdPluginInstall(rest)
	case "status":
		return cmdPluginStatus(rest)
	case "uninstall", "remove", "rm":
		return cmdPluginUninstall(rest)
	default:
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("plugin.unknown_subcmd", sub))
		fmt.Println(i18n.T("plugin.usage"))
		return 2
	}
}

func cmdPluginInstall(args []string) int {
	var dir, binPath string
	withSidecar := true
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("plugin.usage"))
			return 0
		case a == "--dir" && i+1 < len(args):
			dir = args[i+1]
			i++
		case strings.HasPrefix(a, "--dir="):
			dir = strings.TrimPrefix(a, "--dir=")
		case a == "--bin" && i+1 < len(args):
			binPath = args[i+1]
			i++
		case strings.HasPrefix(a, "--bin="):
			binPath = strings.TrimPrefix(a, "--bin=")
		case a == "--with-sidecar":
			withSidecar = true
		case a == "--no-sidecar":
			withSidecar = false
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	res, err := plugin.Install(plugin.InstallOptions{
		Dir:         dir,
		BinaryPath:  binPath,
		WithSidecar: withSidecar,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("plugin.installed", ui.SBold.Render(res.Dir), res.Version))
	fmt.Printf("  %s %s\n", ui.SHeadDim.Render("MCP:"), ui.SDim.Render(res.Binary+" mcp"))
	if res.HasHook {
		slashNote := "hooks.json (PreInvocation → /next 0-token hot-swap)"
		if res.HasNextSkill {
			slashNote += " + ~/.gemini/config/skills/next"
		}
		fmt.Printf("  %s %s\n", ui.SHeadDim.Render("Slash:"), ui.SDim.Render(slashNote))
	}
	if res.HasGuard {
		fmt.Printf("  %s %s\n", ui.SHeadDim.Render("Sidecar:"), ui.SDim.Render("colab-guard (sidecars/colab-guard/sidecar.json)"))
	}
	// Best-effort validation if official `agy` binary is present
	if agyBin := vault.FindAgyBinary(); agyBin != "" {
		if info, sErr := os.Stat(agyBin); sErr == nil && vault.IsExecutableFile(agyBin, info) {
			if out, vErr := exec.Command(agyBin, "plugin", "validate", res.Dir).CombinedOutput(); vErr == nil {
				fmt.Printf("  %s %s\n", ui.SGood.Render("✓"), i18n.T("plugin.validated"))
			} else if len(out) > 0 {
				fmt.Fprintf(os.Stderr, "  %s agy plugin validate: %s\n", ui.SAmber.Render("!"), strings.TrimSpace(string(out)))
			}
		}
	}
	fmt.Printf("  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render(i18n.T("plugin.restart_hint")))
	return 0
}

func cmdPluginStatus(args []string) int {
	var dir string
	asJSON := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("plugin.usage"))
			return 0
		case a == "--json":
			asJSON = true
		case a == "--dir" && i+1 < len(args):
			dir = args[i+1]
			i++
		case strings.HasPrefix(a, "--dir="):
			dir = strings.TrimPrefix(a, "--dir=")
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	st := plugin.InspectStatus(dir)
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(st)
		return 0
	}
	if !st.Installed {
		fmt.Printf("%s %s\n", ui.SDim.Render("○"), i18n.T("plugin.status_missing", st.Dir))
		return 0
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("●"), i18n.T("plugin.status_installed", st.Version, st.Dir))
	if st.BinaryPath != "" {
		fmt.Printf("  %s %s\n", ui.SHeadDim.Render("MCP:"), ui.SDim.Render(st.BinaryPath+" mcp"))
	}
	if st.HasHook {
		fmt.Printf("  %s %s\n", ui.SHeadDim.Render("Slash:"), ui.SDim.Render("/next PreInvocation hook active"))
	}
	return 0
}

func cmdPluginUninstall(args []string) int {
	var dir string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("plugin.usage"))
			return 0
		case a == "--dir" && i+1 < len(args):
			dir = args[i+1]
			i++
		case strings.HasPrefix(a, "--dir="):
			dir = strings.TrimPrefix(a, "--dir=")
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	if err := plugin.Uninstall(dir); err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if dir == "" {
		dir = plugin.DefaultPluginDir()
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("plugin.uninstalled", dir))
	return 0
}
