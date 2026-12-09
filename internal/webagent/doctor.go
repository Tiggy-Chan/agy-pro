package webagent

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// DoctorCheck represents one diagnostic row in `agy-pro web doctor`.
type DoctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Warn   bool   `json:"warn,omitempty"`
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

// DoctorReport aggregates end-to-end health checks for Gemini Web gateway, tunnel, and CDP browser.
type DoctorReport struct {
	Workspace string        `json:"workspace"`
	CDPURL    string        `json:"cdp_url"`
	Checks    []DoctorCheck `json:"checks"`
}

// RunDoctor executes non-destructive environment & connectivity diagnostics.
func RunDoctor(ctx context.Context, store *Store, workspace, cdpURL string) *DoctorReport {
	if store == nil {
		store = NewStore("")
	}
	if strings.TrimSpace(cdpURL) == "" {
		cdpURL = store.LoadState().CDPURL
	}
	normCDP, err := NormalizeCDPBaseURL(cdpURL)
	if err != nil {
		normCDP = fmt.Sprintf("http://127.0.0.1:%d", DefaultCDPPort)
	}

	rep := &DoctorReport{
		Workspace: workspace,
		CDPURL:    normCDP,
	}

	// 1. Workspace check
	if ws, wErr := NewWorkspace(workspace); wErr == nil {
		rep.Workspace = ws.Root()
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "workspace",
			OK:     true,
			Detail: ws.Root(),
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "workspace",
			OK:     false,
			Detail: wErr.Error(),
		})
	}

	// 2. Ripgrep availability (optional, pure-Go fallback exists)
	if rg, rErr := exec.LookPath("rg"); rErr == nil {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "ripgrep",
			OK:     true,
			Detail: rg,
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "ripgrep",
			OK:     true,
			Warn:   true,
			Detail: "not installed (using built-in pure-Go search fallback)",
			Hint:   "optional: install ripgrep for faster large-repo searches",
		})
	}

	// 3. cloudflared availability (optional — only needed for DevMode; auto-installable without Homebrew/Winget)
	if cf := FindCloudflaredForStore(store); cf != "" {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "cloudflared",
			OK:     true,
			Detail: cf,
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "cloudflared",
			OK:     true,
			Warn:   true,
			Detail: "optional (not needed for default Tool-Bridge mode)",
			Hint:   "auto-install for DevMode via: agy-pro web setup-tunnel",
		})
	}

	// 4. Live Streamable HTTP Gateway
	if live, lErr := QueryLiveGatewayStatus(ctx, store); lErr == nil && live != nil && live.Gateway != nil {
		det := live.Gateway.LocalMCPURL
		if live.Gateway.PublicMCPURL != "" {
			det = live.Gateway.PublicMCPURL + " (root: " + live.Gateway.Workspace + ")"
		}
		if live.Gateway.Daemon {
			det = "[daemon] " + det
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "gateway",
			OK:     true,
			Detail: det,
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "gateway",
			OK:     true,
			Warn:   true,
			Detail: "stopped (optional; Tool-Bridge works without gateway)",
			Hint:   "for DevMode background daemon: agy-pro web serve -d --root .",
		})
	}

	// 5. Chromium-family browser binary & saved isolated profile
	if br := FindBrowserBinary(); br != "" {
		profNote := "profile not signed in yet"
		if store.HasBrowserProfile() {
			profNote = "saved profile ready (auto-headless enabled)"
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "browser",
			OK:     true,
			Detail: br + " (" + profNote + ")",
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "browser",
			OK:     false,
			Detail: "no Chrome/Chromium/Edge/Brave binary found",
			Hint:   "install Google Chrome/Edge or set AGY_PRO_CHROME=/path/to/chrome",
		})
	}

	// 6. Chrome CDP connectivity & Gemini tab presence
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	ver, targets, cErr := DiscoverCDP(pCtx, normCDP)
	cancel()
	if cErr != nil {
		if store.HasBrowserProfile() {
			rep.Checks = append(rep.Checks, DoctorCheck{
				Name:   "cdp",
				OK:     true,
				Detail: fmt.Sprintf("standby (auto-launches silent headless Chrome on demand at %s)", normCDP),
			})
		} else {
			rep.Checks = append(rep.Checks, DoctorCheck{
				Name:   "cdp",
				OK:     false,
				Warn:   true,
				Detail: fmt.Sprintf("not signed in yet (%s)", normCDP),
				Hint:   "sign in once via: agy-pro web login (add extra Pro accounts with: agy-pro web login --add)",
			})
		}
	} else {
		geminiTabs := 0
		devModeTabs := 0
		for _, t := range targets {
			lu := strings.ToLower(t.URL)
			if strings.Contains(lu, "gemini.google.com") {
				geminiTabs++
				if strings.Contains(lu, "/devmode") {
					devModeTabs++
				}
			}
		}
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "cdp",
			OK:     true,
			Detail: fmt.Sprintf("%s (%d tab(s), %d gemini, %d devmode)", ver.Browser, len(targets), geminiTabs, devModeTabs),
		})
	}

	// 7. Cached Gemini Web multi-account pool quota
	st := store.LoadState()
	if len(st.Accounts) > 0 {
		sum := SummarizePool(st.Accounts, nowUnix())
		detail := fmt.Sprintf("%d account(s) (%d paid · %d ready · 5h Σ%.0f%% · 7d Σ%.0f%%)",
			sum.TotalAccounts, sum.PaidAccounts, sum.ReadyAccounts, sum.H5Sum, sum.D7Sum)
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "web_pool",
			OK:     sum.ReadyAccounts > 0,
			Warn:   sum.ReadyAccounts == 0,
			Detail: detail,
		})
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{
			Name:   "web_pool",
			OK:     true,
			Warn:   true,
			Detail: "no Gemini Web accounts probed yet",
			Hint:   "run `agy-pro web login` then `agy-pro web quota`",
		})
	}

	return rep
}
