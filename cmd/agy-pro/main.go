package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/plugin"
	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/runner"
	"github.com/Tiggy-Chan/agy-pro/internal/seamless"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/slash"
	"github.com/Tiggy-Chan/agy-pro/internal/tui"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/usage"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

var validSubcommands = []string{
	"app",
	"auth",
	"chrome",
	"clean",
	"colab",
	"config",
	"doctor",
	"export",
	"handoff",
	"help",
	"history",
	"mcp",
	"next",
	"plugin",
	"resume",
	"search",
	"status",
	"ui",
	"update",
	"usage",
	"use",
	"web",
}

// detectNativeAgyVersion queries the local official `agy --version` with a short timeout (~50ms typical).
func detectNativeAgyVersion() (binPath string, ver string, found bool) {
	agyBin := vault.FindAgyBinary()
	info, err := os.Stat(agyBin)
	if err != nil || !vault.IsExecutableFile(agyBin, info) {
		return agyBin, "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, agyBin, "--version")
	c.Stdin = nil
	vault.DetachCmd(c)
	out, err := c.Output()
	if err != nil {
		return agyBin, "", true
	}
	return agyBin, strings.TrimSpace(string(out)), true
}

func renderVersion() string {
	agyBin, agyVer, found := detectNativeAgyVersion()
	nativeLine := ui.SDim.Render(i18n.T("version.native_missing"))
	if found {
		if agyVer != "" {
			nativeLine = ui.SGood.Render("v"+agyVer) + " " + ui.SDim.Render("("+agyBin+")")
		} else {
			nativeLine = ui.SDim.Render(agyBin)
		}
	}
	return "\n" + ui.RenderLogoBanner([]string{
		ui.Brand("agy-pro") + " " + ui.SBold.Render("v"+vault.Version) + " " + ui.SDim.Render(fmt.Sprintf("(%s/%s)", runtime.GOOS, runtime.GOARCH)),
		ui.SDim.Render(i18n.T("version.native_agy")+"  ") + nativeLine,
		ui.SDim.Render(i18n.T("version.author")+"  ") + ui.SBold.Render(vault.Author),
		ui.SDim.Render(i18n.T("version.repo")+"  ") + ui.SHeadDim.Render(vault.RepoURL),
		ui.SDim.Render(i18n.T("version.license")+"  ") + ui.SDim.Render(vault.License),
		"",
	}) + "\n\n"
}

func renderHelp() string {
	cmdLine := func(cmd, desc string) string {
		return "  " + ui.SHeadDim.Render(ui.Pad(cmd, 30, ui.AlignLeft)) + " " + desc + "\n"
	}
	_, agyVer, found := detectNativeAgyVersion()
	nativeLbl := strings.TrimSpace(i18n.T("version.native_agy"))
	nativeHint := ui.SDim.Render(nativeLbl+": ") + ui.SDim.Render(i18n.T("version.native_missing"))
	if found && agyVer != "" {
		nativeHint = ui.SDim.Render(nativeLbl+": ") + ui.SGood.Render("v"+agyVer)
	}
	var b strings.Builder
	b.WriteString("\n")
	b.WriteString(ui.RenderLogoBanner([]string{
		ui.Brand("agy-pro") + " " + ui.SDim.Render("v"+vault.Version+" ("+runtime.GOOS+"/"+runtime.GOARCH+")"),
		ui.SDim.Render(i18n.T("help.tagline")),
		ui.SDim.Render(i18n.T("help.usage")+": ") + ui.SBold.Render("agy-pro") + " " + ui.SDim.Render(i18n.T("help.usage_args")),
		ui.SDim.Render("by "+vault.Author+" · ") + ui.SHeadDim.Render(vault.RepoURL),
		nativeHint,
		"",
	}) + "\n\n")

	b.WriteString(ui.SHead.Render(i18n.T("help.core_commands")) + "\n")
	b.WriteString(cmdLine("agy-pro [flags...]", i18n.T("help.cmd.default")))
	b.WriteString(cmdLine("agy-pro ui [--mask]", i18n.T("help.cmd.ui")))
	b.WriteString(cmdLine("agy-pro status [-r|--reset]", i18n.T("help.cmd.status")))
	b.WriteString(cmdLine("agy-pro colab [new|run|ssh|stop]", i18n.T("help.cmd.colab")))
	b.WriteString(cmdLine("agy-pro web [serve|quota|run]", i18n.T("help.cmd.web")))
	b.WriteString(cmdLine("agy-pro chrome [inspect|launch]", i18n.T("help.cmd.chrome")))
	b.WriteString(cmdLine("agy-pro app [status|switch]", i18n.T("help.cmd.app")))
	b.WriteString(cmdLine("agy-pro plugin <install|status>", i18n.T("help.cmd.plugin")))
	b.WriteString(cmdLine("agy-pro usage [--today|--7d|--all]", i18n.T("help.cmd.usage")))
	b.WriteString(cmdLine("agy-pro resume [ID] [flags]", i18n.T("help.cmd.resume")))
	b.WriteString(cmdLine("agy-pro search <query>", i18n.T("help.cmd.search")))
	b.WriteString(cmdLine("agy-pro history [query]", i18n.T("help.cmd.history")))
	b.WriteString(cmdLine("agy-pro export [ID] [--files]", i18n.T("help.cmd.export")))
	b.WriteString(cmdLine("agy-pro handoff <ID> --to ...", i18n.T("help.cmd.handoff")))
	b.WriteString(cmdLine("agy-pro next [flags...]", i18n.T("help.cmd.next")))
	b.WriteString(cmdLine("agy-pro use <acct> [flags]", i18n.T("help.cmd.use")))
	b.WriteString(cmdLine("agy-pro auth <login|import|rm>", i18n.T("help.cmd.auth")))
	b.WriteString(cmdLine("agy-pro config [key val]", i18n.T("help.cmd.config")))
	b.WriteString(cmdLine("agy-pro clean [--apply]", i18n.T("help.cmd.clean")))
	b.WriteString(cmdLine("agy-pro update [--check]", i18n.T("help.cmd.update")))
	b.WriteString(cmdLine("agy-pro doctor", i18n.T("help.cmd.doctor")))
	b.WriteString("\n")

	b.WriteString(ui.SHead.Render(i18n.T("help.launch_options")) + "\n")
	b.WriteString(cmdLine("--account <keyword>", i18n.T("help.opt.account")))
	b.WriteString(cmdLine("--title <name>", i18n.T("help.opt.title")))
	b.WriteString(cmdLine("--reserve <0-50>", i18n.T("help.opt.reserve")))
	b.WriteString(cmdLine("--auto-compact <val>", i18n.T("help.opt.auto_compact")))
	b.WriteString(cmdLine("--refresh", i18n.T("help.opt.refresh")))
	b.WriteString(cmdLine("--no-seamless", i18n.T("help.opt.no_seamless")))
	b.WriteString(cmdLine("--no-auto-switch", i18n.T("help.opt.no_auto_switch")))
	b.WriteString(cmdLine("-- <agy flags...>", i18n.T("help.opt.passthrough")))
	b.WriteString("\n")

	b.WriteString(ui.SHead.Render(i18n.T("help.examples")) + "\n")
	b.WriteString(ui.SDim.Render("  "+i18n.T("help.ex.resume")) + "\n")
	b.WriteString("    " + ui.SAccent.Render("agy-pro resume --dangerously-skip-permissions") + "\n")
	b.WriteString(ui.SDim.Render("  "+i18n.T("help.ex.next")) + "\n")
	b.WriteString("    " + ui.SAccent.Render("agy-pro next --dangerously-skip-permissions") + "\n")
	return b.String()
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	dp := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		dp[j] = j
	}
	for i := 1; i <= la; i++ {
		prev := dp[0]
		dp[0] = i
		for j := 1; j <= lb; j++ {
			tmp := dp[j]
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			m := dp[j] + 1
			if dp[j-1]+1 < m {
				m = dp[j-1] + 1
			}
			if prev+cost < m {
				m = prev + cost
			}
			dp[j] = m
			prev = tmp
		}
	}
	return dp[lb]
}

func suggestSubcommand(input string) string {
	best, bestDist := "", 99
	low := strings.ToLower(input)
	for _, cand := range validSubcommands {
		d := levenshtein(low, cand)
		if d < bestDist {
			bestDist = d
			best = cand
		}
	}
	if bestDist <= 2 {
		return best
	}
	return ""
}

func matchEmail(order []string, needle string) (string, string) {
	q := strings.ToLower(strings.TrimSpace(needle))
	for _, e := range order {
		if e == q {
			return e, ""
		}
	}
	var hits []string
	for _, e := range order {
		if strings.Contains(e, q) {
			hits = append(hits, e)
		}
	}
	if len(hits) == 0 {
		avail := i18n.T("common.empty")
		if len(order) > 0 {
			avail = strings.Join(order, ", ")
		}
		return "", i18n.T("common.no_match_account", needle, avail)
	}
	if len(hits) > 1 {
		return "", i18n.T("common.multi_match_account", strings.Join(hits, ", "))
	}
	return hits[0], ""
}

func mergeQuotaResult(prev, fresh *vault.Quota) *vault.Quota {
	if fresh == nil {
		return prev
	}
	if fresh.Error != "" && fresh.H5Used == nil && fresh.D7Used == nil && fresh.C5Used == nil && fresh.C7Used == nil {
		if prev != nil && (prev.H5Used != nil || prev.D7Used != nil || prev.C5Used != nil || prev.C7Used != nil) {
			cp := *prev
			cp.Error = fresh.Error
			return &cp
		}
	}
	return fresh
}

func spawnDetachedSelf(stateDir string, args ...string) {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if stateDir != "" {
		cmd.Env = append(os.Environ(), "AGY_PRO_STATE_DIR="+stateDir)
	}
	vault.DetachCmd(cmd)
	_ = cmd.Start()
}

func normalizeDirKey(cwd string) string {
	if cwd == "" {
		return ""
	}
	p := filepath.Clean(cwd)
	if runtime.GOOS == "windows" && len(p) >= 2 && p[1] == ':' && p[0] >= 'a' && p[0] <= 'z' {
		p = strings.ToUpper(p[:1]) + p[1:]
	}
	return p
}

func lookupLastConv(lastConv map[string]string, cwd string) string {
	if cwd == "" || len(lastConv) == 0 {
		return ""
	}
	key := normalizeDirKey(cwd)
	if v := lastConv[key]; v != "" {
		return v
	}
	if runtime.GOOS == "windows" {
		for k, v := range lastConv {
			if strings.EqualFold(filepath.Clean(k), key) && v != "" {
				return v
			}
		}
	}
	return ""
}

func applyVerifiedQuota(st *vault.State, email string, q *vault.Quota, now float64) string {
	if q == nil {
		return "error"
	}
	st.Quotas[email] = mergeQuotaResult(st.Quotas[email], q)
	if q.Error != "" {
		return "probe-error"
	}

	kind := runner.ExhaustionKind(q)
	if kind == "" {
		router.ReconcileCooldownWithQuota(st, email, q)
		return "cleared-transient"
	}

	resetSec := 3600
	reason := kind + " quota exhausted"
	switch kind {
	case "7d":
		if q.D7Reset > now {
			resetSec = int(q.D7Reset - now)
		}
	case "5h":
		if q.H5Reset > now {
			resetSec = int(q.H5Reset - now)
		}
	case "claude-7d":
		if q.C7Reset > now {
			resetSec = int(q.C7Reset - now)
		}
		router.MarkPoolCooldown(st, email, router.PoolClaude, resetSec, reason, now)
		return "confirmed-" + kind
	case "claude-5h":
		if q.C5Reset > now {
			resetSec = int(q.C5Reset - now)
		}
		router.MarkPoolCooldown(st, email, router.PoolClaude, resetSec, reason, now)
		return "confirmed-" + kind
	}
	router.MarkCooldown(st, email, resetSec, reason, now)
	return "confirmed-" + kind
}

func cmdInternalVerify(v *vault.Vault, args []string) int {
	if len(args) < 1 {
		return 1
	}
	email := strings.ToLower(strings.TrimSpace(args[0]))
	accounts := v.ListAccounts()
	acct, ok := accounts[email]
	if !ok {
		return 1
	}
	agyBin := vault.FindAgyBinary()
	q := quota.ProbeAccount(acct, agyBin, 35*time.Second)
	now := float64(time.Now().UnixNano()) / 1e9
	_ = v.UpdateState(func(st *vault.State) {
		applyVerifiedQuota(st, email, q, now)
	})
	return 0
}

func cmdInternalWarm(v *vault.Vault, args []string) int {
	if len(args) < 1 {
		return 1
	}
	email := strings.ToLower(strings.TrimSpace(args[0]))
	accounts := v.ListAccounts()
	acct, ok := accounts[email]
	if !ok {
		return 1
	}
	meta, err := vault.ReadTokenMeta(acct.TokenFile)
	if err == nil && meta.Expiry > float64(time.Now().Unix())+300 {
		return 0
	}
	agyBin := vault.FindAgyBinary()
	q := quota.ProbeAccountCLI(acct, agyBin, 30*time.Second)
	if q != nil && q.Error == "" {
		_ = v.UpdateState(func(st *vault.State) {
			st.Quotas[email] = mergeQuotaResult(st.Quotas[email], q)
			router.ReconcileCooldownWithQuota(st, email, q)
		})
	}
	return 0
}

func statusBadge(isActive, ok bool, kind string, q *vault.Quota, reservePct float64) string {
	if !ok {
		switch kind {
		case "7d":
			return ui.BadgeFull.Render("7D FULL")
		case "5h":
			return ui.BadgeFull.Render("5H FULL")
		default:
			return ui.BadgeCooling.Render("COOLING")
		}
	}
	if q != nil && q.Error != "" && q.H5Used == nil && q.D7Used == nil {
		return ui.SAmber.Render("! ERR")
	}
	if reservePct > 0 && !router.AboveReserve(q, reservePct) {
		if isActive {
			return ui.BadgeCooling.Render("ACTIVE·LOW")
		}
		return ui.SAmber.Render("LOW")
	}
	if isActive {
		return ui.BadgeActive.Render("ACTIVE")
	}
	return ui.SGood.Render(" READY ")
}

func cmdStatus(v *vault.Vault, args []string) int {
	var doRefresh, onlyActive, noAutoInit, asJSON, doReset, maskFlag, showColab, showWeb bool
	for _, a := range args {
		switch a {
		case "-r", "--refresh":
			doRefresh = true
		case "--active":
			onlyActive = true
		case "--no-auto-init":
			noAutoInit = true
		case "--reset":
			doReset = true
		case "--mask":
			maskFlag = true
		case "--colab":
			showColab = true
		case "--web":
			showWeb = true
		case "--json":
			asJSON = true
		case "-h", "--help":
			fmt.Println(i18n.T("status.usage"))
			return 0
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	masked := maskFlag || ui.MaskEnabled()

	if doReset {
		_ = v.UpdateState(func(st *vault.State) {
			st.Cooldowns = map[string]*vault.Cooldown{}
			st.PoolCooldowns = map[string]map[string]*vault.Cooldown{}
			for email, q := range st.Quotas {
				if q != nil && ((q.H5Rem != nil && *q.H5Rem <= 0.5) ||
					(q.D7Rem != nil && *q.D7Rem <= 0.5) ||
					(q.C5Rem != nil && *q.C5Rem <= 0.5) ||
					(q.C7Rem != nil && *q.C7Rem <= 0.5)) {
					delete(st.Quotas, email)
				}
			}
		})
		if !asJSON {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("status.reset_done"))
		}
		if !doRefresh {
			noAutoInit = true
		}
	}

	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)
	if len(order) == 0 {
		fmt.Println(ui.SAmber.Render("!") + " " + i18n.T("common.pool_empty_short", ui.SHeadDim.Render("agy-pro auth login"), ui.SHeadDim.Render("agy-pro auth import <dir>")))
		return 1
	}

	now := float64(time.Now().UnixNano()) / 1e9
	quotas := quota.Effective(st, now)

	allMissing := true
	for _, e := range order {
		if _, ok := quotas[e]; ok {
			allMissing = false
			break
		}
	}

	needRefresh := doRefresh || (!noAutoInit && allMissing)
	if needRefresh {
		agyBin := vault.FindAgyBinary()
		var targets []*vault.Account
		if onlyActive {
			targetEmail := st.Active
			if _, ok := accounts[targetEmail]; !ok {
				targetEmail = order[0]
			}
			targets = []*vault.Account{accounts[targetEmail]}
		} else {
			for _, e := range order {
				targets = append(targets, accounts[e])
			}
		}

		ui.StderrProgress(i18n.T("status.probing_start", len(targets)), false)
		fresh := quota.RefreshAll(targets, agyBin, quota.DefaultProbeMaxWorkers, 35*time.Second, func(done, total int, email string, q *vault.Quota) {
			tag := "ok"
			if q.Error != "" {
				tag = q.Error
			}
			ui.StderrProgress(i18n.T("status.probing_progress", done, total, ui.DisplayEmail(email, masked), tag), false)
		})
		ui.StderrProgress("", true)

		_ = v.UpdateState(func(s *vault.State) {
			for e, q := range fresh {
				s.Quotas[e] = mergeQuotaResult(s.Quotas[e], q)
				router.ReconcileCooldownWithQuota(s, e, q)
			}
		})
		st = v.LoadState()
		now = float64(time.Now().UnixNano()) / 1e9
		quotas = quota.Effective(st, now)
	}

	router.PruneExpiredCooldowns(st, now)
	active := st.Active
	if _, ok := accounts[active]; !ok {
		active = order[0]
	}

	if asJSON {
		type jsonRow struct {
			Email           string                     `json:"email"`
			Active          bool                       `json:"active"`
			Available       bool                       `json:"available"`
			Status          string                     `json:"status"`
			GeminiAvailable bool                       `json:"gemini_available"`
			GeminiStatus    string                     `json:"gemini_status"`
			ClaudeAvailable bool                       `json:"claude_available"`
			ClaudeStatus    string                     `json:"claude_status"`
			Strategy        string                     `json:"strategy"`
			Quota           *vault.Quota               `json:"quota,omitempty"`
			Cooldown        *vault.Cooldown            `json:"cooldown,omitempty"`
			PoolCooldowns   map[string]*vault.Cooldown `json:"pool_cooldowns,omitempty"`
		}
		strat := vault.EffectiveStrategy(st)
		out := make([]jsonRow, 0, len(order))
		for _, e := range order {
			gOK, gWhy := router.AccountAvailabilityForPool(e, router.PoolGemini, st, quotas, now)
			cOK, cWhy := router.AccountAvailabilityForPool(e, router.PoolClaude, st, quotas, now)
			var pcd map[string]*vault.Cooldown
			if st.PoolCooldowns != nil && len(st.PoolCooldowns[e]) > 0 {
				pcd = st.PoolCooldowns[e]
			}
			out = append(out, jsonRow{
				Email:           ui.DisplayEmail(e, masked),
				Active:          e == active,
				Available:       gOK,
				Status:          gWhy,
				GeminiAvailable: gOK,
				GeminiStatus:    gWhy,
				ClaudeAvailable: cOK,
				ClaudeStatus:    cWhy,
				Strategy:        strat,
				Quota:           quotas[e],
				Cooldown:        st.Cooldowns[e],
				PoolCooldowns:   pcd,
			})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return 0
	}

	termW := ui.TerminalColumns(80)
	cardW := termW
	if cardW > 112 {
		cardW = 112
	}
	if cardW < 60 {
		cardW = 60
	}
	innerW := cardW - 6

	dp := router.SummarizeDualPool(order, st, quotas, now)
	oldestAt := 0.0
	for _, e := range order {
		if q := quotas[e]; q != nil && q.At > 0 && (oldestAt == 0 || q.At < oldestAt) {
			oldestAt = q.At
		}
	}

	// ---- Card Header ----
	strat := vault.EffectiveStrategy(st)
	leftHead := ui.Brand("agy-pro") + " " + ui.SDim.Render("v"+vault.Version)
	meta := []string{ui.SHeadDim.Render("native"), ui.SAccent.Render(strat)}
	if st.ReservePct > 0 {
		meta = append(meta, ui.SDim.Render(fmt.Sprintf("reserve %.0f%%", st.ReservePct)))
	}
	meta = append(meta, ui.SDim.Render("compact "+vault.DisplayAutoCompact(st)))
	if oldestAt > 0 {
		meta = append(meta, ui.SDim.Render(i18n.T("ui.hdr.quota_age", vault.FmtAge(oldestAt, now))))
	}
	gReadyStyle := ui.SGoodB
	if dp.GeminiReady == 0 {
		gReadyStyle = ui.SRedB
	}
	cReadyStyle := ui.SGoodB
	if dp.ClaudeReady == 0 {
		cReadyStyle = ui.SRedB
	}
	readyText := gReadyStyle.Render(fmt.Sprintf("G %d/%d", dp.GeminiReady, dp.TotalAccounts)) +
		ui.SDim.Render(" · ") +
		cReadyStyle.Render(fmt.Sprintf("C %d/%d", dp.ClaudeReady, dp.TotalAccounts))
	for len(meta) > 0 {
		cand := leftHead + "  " + strings.Join(meta, ui.SDim.Render(" · "))
		if lipgloss.Width(cand)+lipgloss.Width(readyText)+2 <= innerW {
			break
		}
		meta = meta[:len(meta)-1]
	}
	headLine := leftHead
	if len(meta) > 0 {
		headLine += "  " + strings.Join(meta, ui.SDim.Render(" · "))
	}
	if gap := innerW - lipgloss.Width(headLine) - lipgloss.Width(readyText); gap > 1 {
		headLine += strings.Repeat(" ", gap) + readyText
	} else {
		headLine += "  " + readyText
	}

	// ---- Account Rows ----
	compact := innerW < 88
	barW := 7
	if compact {
		barW = 5
	}
	showReset := innerW >= 96

	rows := make([][]string, 0, len(order))
	for _, e := range order {
		isActive := e == active
		q := quotas[e]
		gOK, _ := router.AccountAvailabilityForPool(e, router.PoolGemini, st, quotas, now)
		cOK, _ := router.AccountAvailabilityForPool(e, router.PoolClaude, st, quotas, now)
		gKind := router.PoolStatusKind(e, router.PoolGemini, st, quotas, now)
		cKind := router.PoolStatusKind(e, router.PoolClaude, st, quotas, now)
		gCDRem, _ := router.PoolCooldownRemaining(e, router.PoolGemini, st, now)
		cCDRem, _ := router.PoolCooldownRemaining(e, router.PoolClaude, st, now)

		dot := ui.SDim.Render("○")
		if isActive {
			dot = ui.SGoodB.Render("●")
		}
		shownEmail := ui.DisplayEmail(e, masked)
		emailCell := shownEmail
		if isActive {
			emailCell = ui.SBold.Render(shownEmail)
		} else if !gOK && !cOK {
			emailCell = ui.SDim.Render(shownEmail)
		}

		var g5, g7, claude string
		if q != nil {
			g5 = ui.RenderBar(q.H5Used, barW)
			g7 = ui.RenderBar(q.D7Used, barW)
			if showReset && q.D7Reset > 0 && q.D7Used != nil && *q.D7Used > 0 {
				g7 += " " + ui.SDim.Render("↻"+vault.FmtLocalTime(q.D7Reset)[:5])
			}
			claude = ui.RenderCompactPct(q.C5Used) + ui.SDim.Render("/") + ui.RenderCompactPct(q.C7Used)
		} else {
			g5 = ui.RenderBar(nil, barW)
			g7 = ui.RenderBar(nil, barW)
			claude = ui.SDim.Render("-/-")
		}
		if cCDRem > 0 {
			claude = ui.SAmber.Render("❄" + vault.FmtDuration(cCDRem))
		}

		stBadge := statusBadge(isActive, gOK, gKind, q, st.ReservePct)
		if gOK && !cOK {
			if cCDRem > 0 {
				stBadge += " " + ui.SAmber.Render("C❄"+vault.FmtDuration(cCDRem))
			} else if cKind == "7d" || cKind == "5h" {
				stBadge += " " + ui.SAmber.Render("C·"+strings.ToUpper(cKind))
			}
		} else if !gOK && cOK {
			if gCDRem > 0 {
				stBadge = ui.BadgeCooling.Render("G❄"+vault.FmtDuration(gCDRem)) + " " + ui.SGood.Render("C✓")
			} else {
				stBadge += " " + ui.SGood.Render("C✓")
			}
		} else if !gOK && showReset && gKind == "7d" && q != nil && q.D7Reset > 0 {
			stBadge += " " + ui.SDim.Render(vault.FmtLocalTime(q.D7Reset))
		} else if !gOK && showReset && gKind == "cooling" && gCDRem > 0 {
			stBadge += " " + ui.SDim.Render("("+vault.FmtDuration(gCDRem)+")")
		}

		if compact {
			rows = append(rows, []string{dot, emailCell, g5, g7, stBadge})
		} else {
			rows = append(rows, []string{dot, emailCell, g5, g7, claude, stBadge})
		}
	}

	var body strings.Builder
	body.WriteString(headLine + "\n")
	body.WriteString(ui.Hairline(innerW) + "\n")
	// Dual-pool aggregate capacity strip
	gSumLine := ui.SHeadDim.Render("Gemini ") + gReadyStyle.Render(fmt.Sprintf("%d/%d", dp.GeminiReady, dp.TotalAccounts))
	if dp.GeminiKnown > 0 {
		gSumLine += ui.SDim.Render(fmt.Sprintf(" (5h Σ%.0f%% · 7d Σ%.0f%%)", dp.Gemini5hSum, dp.Gemini7dSum))
	}
	if dp.GeminiCooling > 0 {
		gSumLine += " " + ui.SAmber.Render(fmt.Sprintf("❄%d", dp.GeminiCooling))
	}
	cSumLine := ui.SHeadDim.Render("Claude ") + cReadyStyle.Render(fmt.Sprintf("%d/%d", dp.ClaudeReady, dp.TotalAccounts))
	if dp.ClaudeKnown > 0 {
		cSumLine += ui.SDim.Render(fmt.Sprintf(" (5h Σ%.0f%% · 7d Σ%.0f%%)", dp.Claude5hSum, dp.Claude7dSum))
	}
	if dp.ClaudeCooling > 0 {
		cSumLine += " " + ui.SAmber.Render(fmt.Sprintf("❄%d", dp.ClaudeCooling))
	}
	dualOneLine := "  " + gSumLine + ui.SDim.Render("   │   ") + cSumLine
	if lipgloss.Width(dualOneLine) <= innerW {
		body.WriteString(dualOneLine + "\n")
	} else {
		body.WriteString("  " + gSumLine + "\n  " + cSumLine + "\n")
	}
	body.WriteString(ui.Hairline(innerW) + "\n")
	if compact {
		headers := []string{"", "ACCOUNT", "G·5H", "G·7D", "STATUS"}
		aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft}
		body.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 1))
	} else {
		headers := []string{"", "ACCOUNT", "GEMINI 5H", "GEMINI 7D", "CLAUDE", "STATUS"}
		aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignLeft}
		body.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 1))
	}

	fmt.Println(ui.RenderCard(body.String(), cardW, ui.ColorRule))

	cwd, _ := os.Getwd()
	lastConv := lookupLastConv(st.LastConv, cwd)
	hints := []string{
		ui.KeyHint("agy-pro ui", i18n.T("status.hint.ui")),
	}
	if !needRefresh {
		hints = append(hints, ui.KeyHint("agy-pro status -r", i18n.T("status.hint.refresh")))
	}
	if lastConv != "" {
		shortID := lastConv
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		hints = append(hints, ui.KeyHint("agy-pro resume", shortID))
	}
	fmt.Println("  " + strings.Join(hints, ui.SDim.Render("  ·  ")))
	printStatusColabSummary(v, order, active, masked, showColab)
	printStatusWebSummary(v, masked, showWeb)
	return 0
}

func parseUsageDateFlag(raw string, endOfDay bool) (time.Time, error) {
	s := strings.TrimSpace(raw)
	t, err := time.ParseInLocation("2006-01-02", s, time.Local)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid date %q (expected YYYY-MM-DD)", raw)
	}
	if endOfDay {
		return t.AddDate(0, 0, 1), nil
	}
	return t, nil
}

func cmdUsage(v *vault.Vault, args []string) int {
	rk := usage.RangeToday
	explicitRange := false
	asJSON := false
	byWorkspace := false
	byAccount := false
	maskFlag := false
	surfaceMode := sessions.SurfaceAll
	var fromStr, toStr, exportFmt, outPath string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--today" || a == "-1":
			rk = usage.RangeToday
			explicitRange = true
		case a == "--7d" || a == "--week" || a == "-7":
			rk = usage.Range7Days
			explicitRange = true
		case a == "--30d" || a == "-30":
			rk = usage.Range30Days
			explicitRange = true
		case a == "--month" || a == "-m":
			rk = usage.RangeMonth
			explicitRange = true
		case a == "--all" || a == "-a":
			rk = usage.RangeAll
			explicitRange = true
		case a == "--from" && i+1 < len(args):
			fromStr = args[i+1]
			i++
		case strings.HasPrefix(a, "--from="):
			fromStr = strings.TrimPrefix(a, "--from=")
		case a == "--to" && i+1 < len(args):
			toStr = args[i+1]
			i++
		case strings.HasPrefix(a, "--to="):
			toStr = strings.TrimPrefix(a, "--to=")
		case a == "--by-workspace" || a == "--workspace" || a == "-w":
			byWorkspace = true
		case a == "--by-account" || a == "--account":
			byAccount = true
		case a == "--mask":
			maskFlag = true
		case a == "--export" && i+1 < len(args):
			exportFmt = strings.ToLower(strings.TrimSpace(args[i+1]))
			i++
		case strings.HasPrefix(a, "--export="):
			exportFmt = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, "--export=")))
		case (a == "-o" || a == "--out") && i+1 < len(args):
			outPath = strings.TrimSpace(args[i+1])
			i++
		case strings.HasPrefix(a, "--out="):
			outPath = strings.TrimSpace(strings.TrimPrefix(a, "--out="))
		case a == "--desktop" || a == "--app":
			surfaceMode = sessions.SurfaceDesktop
		case a == "--cli":
			surfaceMode = sessions.SurfaceCLI
		case a == "--all-surfaces":
			surfaceMode = sessions.SurfaceAll
		case a == "--json":
			asJSON = true
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("usage.cli.usage"))
			return 0
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	if outPath != "" && exportFmt == "" && !asJSON {
		switch strings.ToLower(filepath.Ext(outPath)) {
		case ".md", ".markdown":
			exportFmt = "md"
		case ".csv":
			exportFmt = "csv"
		case ".json":
			exportFmt = "json"
		default:
			fmt.Fprintf(os.Stderr, "%s -o/--out requires --export <md|csv|json> (or a .md/.csv/.json file extension)\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
			return 2
		}
	}
	if exportFmt != "" && exportFmt != "md" && exportFmt != "markdown" && exportFmt != "csv" && exportFmt != "json" {
		fmt.Fprintf(os.Stderr, "%s unsupported --export format %q (expected md, csv, or json)\n", ui.SRedB.Render(i18n.T("common.error_prefix")), exportFmt)
		return 2
	}
	if exportFmt == "json" {
		asJSON = true
	}

	win := usage.Window{Kind: rk}
	if fromStr != "" || toStr != "" {
		win.Kind = usage.RangeCustom
		rk = usage.RangeCustom
		explicitRange = true
		if fromStr != "" {
			t, err := parseUsageDateFlag(fromStr, false)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
				return 2
			}
			win.Since = t
		}
		if toStr != "" {
			t, err := parseUsageDateFlag(toStr, true)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
				return 2
			}
			win.Until = t
		}
		if !win.Since.IsZero() && !win.Until.IsZero() && !win.Since.Before(win.Until) {
			fmt.Fprintf(os.Stderr, "%s --from must be on or before --to\n", ui.SRedB.Render(i18n.T("common.error_prefix")))
			return 2
		}
		switch {
		case fromStr != "" && toStr != "":
			win.Label = fromStr + ".." + toStr
		case fromStr != "":
			win.Label = fromStr + "..now"
		default:
			win.Label = ".." + toStr
		}
	}

	masked := maskFlag || ui.MaskEnabled()
	scanWin := func(w usage.Window, now time.Time) usage.Report {
		switch surfaceMode {
		case sessions.SurfaceDesktop:
			return usage.NewScanner(usage.DesktopConversationsDir(), usage.DesktopSummaryDBPath()).ScanWindow(w, now)
		case sessions.SurfaceCLI:
			return usage.NewScanner("", "").ScanWindow(w, now)
		default:
			cliRep := usage.NewScanner("", "").ScanWindow(w, now)
			if _, err := os.Stat(usage.DesktopConversationsDir()); err == nil {
				deskRep := usage.NewScanner(usage.DesktopConversationsDir(), usage.DesktopSummaryDBPath()).ScanWindow(w, now)
				return usage.MergeReports(w.Kind, cliRep, deskRep)
			}
			return cliRep
		}
	}
	now := time.Now()
	rep := scanWin(win, now)
	if !explicitRange && win.Kind == usage.RangeToday && rep.Total.Calls == 0 {
		rk = usage.Range7Days
		win = usage.Window{Kind: rk}
		rep = scanWin(win, now)
	}
	var acctRows []usage.AccountDispatchRow
	if v != nil {
		acctRows = usage.ScanAccountDispatch(v.StateDir, v.LogsDir, win, now)
	}

	surfaceLabel := "Desktop + CLI"
	if surfaceMode == sessions.SurfaceDesktop {
		surfaceLabel = "Desktop"
	} else if surfaceMode == sessions.SurfaceCLI {
		surfaceLabel = "CLI"
	}

	writeExport := func(content string) int {
		if outPath == "" || outPath == "-" {
			_, _ = os.Stdout.WriteString(content)
			return 0
		}
		if err := vault.AtomicWriteFile(outPath, []byte(content), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("usage.cli.exported", outPath, rep.WindowLabel(), usage.FmtUSD(rep.Total.CostUSD)))
		return 0
	}

	if exportFmt == "md" || exportFmt == "markdown" {
		return writeExport(usage.FormatReportMarkdown(rep, acctRows, surfaceLabel, masked))
	}
	if exportFmt == "csv" {
		csvStr, err := usage.FormatReportCSV(rep, acctRows, masked)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		return writeExport(csvStr)
	}

	if asJSON {
		type jsonBucket struct {
			Calls         int     `json:"calls"`
			Total         int64   `json:"total_tokens"`
			Input         int64   `json:"input_tokens"`
			CacheRead     int64   `json:"cache_read_tokens"`
			CacheWrite    int64   `json:"cache_write_tokens"`
			CacheHit      float64 `json:"cache_hit_pct"`
			Output        int64   `json:"output_tokens"`
			Thinking      int64   `json:"thinking_tokens"`
			EstCostUSD    float64 `json:"est_cost_usd"`
			CacheSavedUSD float64 `json:"cache_saved_usd"`
		}
		toJB := func(s usage.BucketStats) jsonBucket {
			return jsonBucket{
				Calls:         s.Calls,
				Total:         s.TotalTokens(),
				Input:         s.Input,
				CacheRead:     s.CacheRead,
				CacheWrite:    s.CacheWrite,
				CacheHit:      s.CacheHitPct(),
				Output:        s.Output,
				Thinking:      s.Thinking,
				EstCostUSD:    s.CostUSD,
				CacheSavedUSD: s.CacheSavedUSD,
			}
		}
		type jsonModel struct {
			Model string     `json:"model"`
			Stats jsonBucket `json:"stats"`
		}
		type jsonSession struct {
			ConvID string     `json:"conversation_id"`
			Title  string     `json:"title"`
			Stats  jsonBucket `json:"stats"`
		}
		models := make([]jsonModel, 0, len(rep.ByModel))
		for _, mr := range rep.ByModel {
			models = append(models, jsonModel{Model: mr.Model, Stats: toJB(mr.Stats)})
		}
		sessList := make([]jsonSession, 0, len(rep.BySession))
		for _, sr := range rep.BySession {
			sessList = append(sessList, jsonSession{ConvID: sr.ConvID, Title: sr.Title, Stats: toJB(sr.Stats)})
		}
		type jsonWorkspace struct {
			Workspace string     `json:"workspace"`
			Sessions  int        `json:"sessions"`
			Stats     jsonBucket `json:"stats"`
		}
		wsList := make([]jsonWorkspace, 0, len(rep.ByWorkspace))
		for _, wr := range rep.ByWorkspace {
			wsList = append(wsList, jsonWorkspace{Workspace: wr.Workspace, Sessions: wr.Sessions, Stats: toJB(wr.Stats)})
		}
		acctOut := make([]usage.AccountDispatchRow, 0, len(acctRows))
		for _, a := range acctRows {
			cp := a
			cp.Email = ui.DisplayEmail(cp.Email, masked)
			acctOut = append(acctOut, cp)
		}
		payload := map[string]any{
			"range":           rk.Code(),
			"window_label":    rep.WindowLabel(),
			"surfaces":        surfaceLabel,
			"total":           toJB(rep.Total),
			"est_cost_usd":    rep.Total.CostUSD,
			"cache_saved_usd": rep.Total.CacheSavedUSD,
			"context_health":  rep.Health,
			"active_sessions": rep.ActiveConvs,
			"by_model":        models,
			"by_session":      sessList,
			"by_workspace":    wsList,
			"by_account":      acctOut,
			"daily":           rep.Daily,
			"scanned_dbs":     rep.ScannedDBs,
			"elapsed_ms":      rep.ElapsedMs,
		}
		rawJSON, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		return writeExport(string(rawJSON) + "\n")
	}

	termW := ui.TerminalColumns(80)
	cardW := termW
	if cardW > 114 {
		cardW = 114
	}
	if cardW < 60 {
		cardW = 60
	}
	innerW := cardW - 6

	rangePills := make([]string, 0, 5)
	if rk == usage.RangeCustom {
		rangePills = append(rangePills, ui.SAccentB.Render("["+rep.WindowLabel()+"]"))
	} else {
		for _, opt := range []usage.RangeKind{usage.RangeToday, usage.Range7Days, usage.Range30Days, usage.RangeMonth, usage.RangeAll} {
			if opt == rk {
				rangePills = append(rangePills, ui.SAccentB.Render("["+opt.Label()+"]"))
			} else {
				rangePills = append(rangePills, ui.SDim.Render(opt.Label()))
			}
		}
	}
	leftHead := ui.Brand("agy-pro") + " " + ui.SDim.Render("v"+vault.Version+" · usage")
	rightHead := strings.Join(rangePills, " ")
	headLine := leftHead
	if gap := innerW - lipgloss.Width(leftHead) - lipgloss.Width(rightHead); gap > 1 {
		headLine += strings.Repeat(" ", gap) + rightHead
	} else {
		headLine += "  " + rightHead
	}

	var body strings.Builder
	body.WriteString(headLine + "\n")
	body.WriteString(ui.Hairline(innerW) + "\n")

	if rep.Total.Calls == 0 {
		body.WriteString("\n  " + ui.SAmber.Render(i18n.T("usage.cli.empty", rep.WindowLabel())) + "\n")
	} else {
		tot := rep.Total
		kpi1 := ui.SHeadDim.Render(i18n.T("usage.kpi.total")) + ui.SBold.Render(usage.FmtTokens(tot.TotalTokens())) +
			ui.SDim.Render(i18n.T("usage.kpi.tokens_calls")) + ui.SAccentB.Render(fmt.Sprintf("%d", tot.Calls)) + ui.SDim.Render(i18n.T("usage.kpi.calls_unit")) +
			ui.SBold.Render(fmt.Sprintf("%d", rep.ActiveConvs)) + ui.SDim.Render(i18n.T("usage.kpi.convs_unit")) +
			ui.SDim.Render(fmt.Sprintf("  (%dms)", rep.ElapsedMs))

		hitPct := tot.CacheHitPct()
		hitStyle := ui.SGood
		if hitPct < 50 {
			hitStyle = ui.SAmber
		}
		outInfo := ui.SBold.Render(usage.FmtTokens(tot.Output))
		if tot.Thinking > 0 {
			outInfo += ui.SDim.Render(i18n.T("usage.kpi.thinking", tot.ThinkingPct()))
		}
		kpi2 := ui.SHeadDim.Render(i18n.T("usage.kpi.input")) + ui.SBold.Render(usage.FmtTokens(tot.Input)) +
			ui.SDim.Render(i18n.T("usage.kpi.cache_read")) + ui.SBold.Render(usage.FmtTokens(tot.CacheRead)) +
			" " + hitStyle.Render(fmt.Sprintf("%.1f%%", hitPct)) +
			ui.SDim.Render(i18n.T("usage.kpi.output")) + outInfo

		kpiCost := ui.SHeadDim.Render(i18n.T("usage.kpi.est_value")) +
			ui.SGoodB.Render(usage.FmtUSD(tot.CostUSD)) +
			ui.SDim.Render(i18n.T("usage.kpi.cache_saved", usage.FmtUSD(tot.CacheSavedUSD)))

		body.WriteString("  " + kpi1 + "\n")
		body.WriteString("  " + kpi2 + "\n")
		body.WriteString("  " + kpiCost + "\n")
		if spark, peakTok, peakDate := usage.RenderSparkline(rep.Daily); peakTok > 0 && len(rep.Daily) > 0 {
			span := rep.Daily[0].Date + ".." + rep.Daily[len(rep.Daily)-1].Date
			trendLine := ui.SHeadDim.Render(i18n.T("usage.trend", len(rep.Daily))) +
				ui.SAccentB.Render(spark) + "  " +
				ui.SDim.Render(fmt.Sprintf("%s · peak %s (%s)", span, usage.FmtTokens(peakTok), peakDate))
			body.WriteString("  " + trendLine + "\n")
		}
		if rep.Health.PeakContext > 0 {
			pct150 := float64(rep.Health.Calls150k) * 100.0 / float64(tot.Calls)
			pct300 := float64(rep.Health.Calls300k) * 100.0 / float64(tot.Calls)
			missStyle := ui.SDim
			if rep.Health.CacheMissCalls >= 10 {
				missStyle = ui.SAmber
			}
			healthLine := ui.SHeadDim.Render(i18n.T("usage.health.label")) +
				ui.SDim.Render("peak ") + ui.SBold.Render(usage.FmtTokens(rep.Health.PeakContext)) +
				ui.SDim.Render(fmt.Sprintf(" · ≥150k %.0f%% · ≥300k %.0f%% · ", pct150, pct300)) +
				missStyle.Render(fmt.Sprintf("cache-miss %d", rep.Health.CacheMissCalls))
			if rep.Health.MediaHighCtxCalls > 0 {
				healthLine += ui.SDim.Render(" · ") + ui.SAmberB.Render(fmt.Sprintf("media≥180k %dt (%d convs)", rep.Health.MediaHighCtxCalls, rep.Health.MediaHighCtxConvs))
			}
			body.WriteString("  " + healthLine + "\n")
		}
		body.WriteString(ui.Hairline(innerW) + "\n")

		displayModels := usage.RollupModels(rep.ByModel, 6, func(n int) string {
			return i18n.T("usage.other_models", n)
		})
		compact := innerW < 92
		barW := 6
		if compact {
			barW = 4
		}
		grandTotal := float64(tot.TotalTokens())
		if grandTotal <= 0 {
			grandTotal = 1
		}
		var mRows [][]string
		for i, mr := range displayModels {
			share := float64(mr.Stats.TotalTokens()) * 100.0 / grandTotal
			nameCell := ui.SHeadDim.Render(ui.Truncate(mr.Model, 22))
			if i == 0 {
				nameCell = ui.SBold.Render(ui.Truncate(mr.Model, 22))
			}
			callsCell := ui.SDim.Render(fmt.Sprintf("%d", mr.Stats.Calls))
			totCell := ui.SBold.Render(usage.FmtTokens(mr.Stats.TotalTokens()))
			inCell := usage.FmtTokens(mr.Stats.Input)
			crCell := ui.SDim.Render(usage.FmtTokens(mr.Stats.CacheRead))
			hitCell := ui.SGood.Render(fmt.Sprintf("%.0f%%", mr.Stats.CacheHitPct()))
			outCell := usage.FmtTokens(mr.Stats.Output)
			valCell := ui.SGood.Render(usage.FmtUSD(mr.Stats.CostUSD))
			shareCell := ui.RenderShareBar(share, barW)
			if compact {
				mRows = append(mRows, []string{nameCell, callsCell, totCell, valCell, shareCell})
			} else {
				mRows = append(mRows, []string{nameCell, callsCell, totCell, inCell, crCell, hitCell, outCell, valCell, shareCell})
			}
		}
		if compact {
			body.WriteString(ui.RenderTable(
				[]string{"MODEL", "CALLS", "TOTAL", "EST.USD", "SHARE"},
				mRows,
				[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
				innerW, 0,
			))
		} else {
			body.WriteString(ui.RenderTable(
				[]string{"MODEL", "CALLS", "TOTAL", "INPUT", "CACHE", "HIT%", "OUTPUT", "EST.USD", "SHARE"},
				mRows,
				[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
				innerW, 0,
			))
		}
		body.WriteByte('\n')

		if byAccount {
			body.WriteString(ui.Hairline(innerW) + "\n")
			if len(acctRows) == 0 {
				body.WriteString("  " + ui.SDim.Render(i18n.T("usage.cli.no_account_dispatch")) + "\n")
			} else {
				var aRows [][]string
				for _, a := range acctRows {
					aRows = append(aRows, []string{
						ui.SBold.Render(ui.DisplayEmail(a.Email, masked)),
						ui.SBold.Render(fmt.Sprintf("%d", a.TotalCalls)),
						ui.SGood.Render(fmt.Sprintf("%.1f%%", a.SharePct)),
						ui.SDim.Render(fmt.Sprintf("%d", a.GeminiCalls)),
						ui.SDim.Render(fmt.Sprintf("%d", a.ClaudeCalls)),
						ui.SAmber.Render(fmt.Sprintf("%d", a.FailoversOut)),
					})
				}
				body.WriteString(ui.RenderTable(
					[]string{"ACCOUNT (SEAMLESS)", "CALLS", "SHARE", "GEMINI", "CLAUDE", "429 SWAPS"},
					aRows,
					[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight},
					innerW, 0,
				))
			}
		} else if byWorkspace && len(rep.ByWorkspace) > 0 {
			body.WriteString(ui.Hairline(innerW) + "\n")
			maxW := 8
			if len(rep.ByWorkspace) < maxW {
				maxW = len(rep.ByWorkspace)
			}
			wsMaxW := innerW - 50
			if wsMaxW < 18 {
				wsMaxW = 18
			}
			var wRows [][]string
			for i := 0; i < maxW; i++ {
				wr := rep.ByWorkspace[i]
				wRows = append(wRows, []string{
					ui.SHeadDim.Render(ui.Truncate(wr.Workspace, wsMaxW)),
					ui.SDim.Render(fmt.Sprintf("%d", wr.Sessions)),
					ui.SDim.Render(i18n.T("usage.calls_short", wr.Stats.Calls)),
					ui.SBold.Render(usage.FmtTokens(wr.Stats.TotalTokens())),
					ui.SGood.Render(fmt.Sprintf("%.0f%%", wr.Stats.CacheHitPct())),
					ui.SGood.Render(usage.FmtUSD(wr.Stats.CostUSD)),
				})
			}
			body.WriteString(ui.RenderTable(
				[]string{"WORKSPACE", "SESS", "CALLS", "TOTAL", "HIT%", "EST.USD"},
				wRows,
				[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight},
				innerW, 0,
			))
		} else if len(rep.BySession) > 0 {
			body.WriteString(ui.Hairline(innerW) + "\n")
			maxSess := 5
			if len(rep.BySession) < maxSess {
				maxSess = len(rep.BySession)
			}
			titleMaxW := innerW - 46
			if titleMaxW < 18 {
				titleMaxW = 18
			}
			var sRows [][]string
			for i := 0; i < maxSess; i++ {
				sr := rep.BySession[i]
				sRows = append(sRows, []string{
					ui.Truncate(sr.Title, titleMaxW),
					ui.SDim.Render(i18n.T("usage.calls_short", sr.Stats.Calls)),
					ui.SBold.Render(usage.FmtTokens(sr.Stats.TotalTokens())),
					ui.SGood.Render(fmt.Sprintf("%.0f%%", sr.Stats.CacheHitPct())),
					ui.SGood.Render(usage.FmtUSD(sr.Stats.CostUSD)),
				})
			}
			body.WriteString(ui.RenderTable(
				[]string{"TOP SESSIONS", "CALLS", "TOTAL", "HIT%", "EST.USD"},
				sRows,
				[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight},
				innerW, 0,
			))
		}
	}

	fmt.Println(ui.RenderCard(body.String(), cardW, ui.ColorRule))
	hints := []string{
		ui.KeyHint("agy-pro usage --month|--30d|--from YYYY-MM-DD", i18n.T("usage.cli.hint_range")),
		ui.KeyHint("--export md|csv", i18n.T("usage.cli.hint_export")),
		ui.KeyHint("-w / --by-account", i18n.T("usage.cli.hint_dim")),
	}
	fmt.Println("  " + strings.Join(hints, ui.SDim.Render("  ·  ")))
	return 0
}

func cmdUI(v *vault.Vault, args []string) int {
	forceMask := false
	for _, a := range args {
		switch a {
		case "--mask":
			forceMask = true
		case "-h", "--help":
			fmt.Println("Usage: agy-pro ui [--mask]")
			return 0
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	agyBin := vault.FindAgyBinary()
	for {
		res, err := tui.Run(v, agyBin, forceMask)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("ui.launch_err", err))
			return 1
		}
		switch res.Action {
		case tui.ActionLaunch:
			return cmdRun(v, nil, runOptions{autoSwitch: true, explicitAccount: res.Email})
		case tui.ActionResume:
			opts := runOptions{autoSwitch: true, forceNext: res.UseNextAccount}
			return cmdRun(v, []string{"--resume", res.ConversationID}, opts)
		case tui.ActionLogin:
			_ = cmdLogin(v)
			// Return to TUI so user immediately sees the newly logged-in account
			continue
		default:
			return 0
		}
	}
}

func cmdConfig(v *vault.Vault, args []string) int {
	st := v.LoadState()
	if len(args) == 0 {
		fmt.Printf("%s      %s  %s\n",
			ui.SHeadDim.Render("strategy"),
			ui.SBold.Render(vault.EffectiveStrategy(st)),
			ui.SDim.Render(i18n.T("config.desc.strategy")))
		fmt.Printf("%s       %s  %s\n",
			ui.SHeadDim.Render("reserve"),
			ui.SBold.Render(fmt.Sprintf("%.0f%%", st.ReservePct)),
			ui.SDim.Render(i18n.T("config.desc.reserve")))
		fmt.Printf("%s  %s  %s\n",
			ui.SHeadDim.Render("auto-compact"),
			ui.SBold.Render(vault.DisplayAutoCompact(st)),
			ui.SDim.Render(i18n.T("config.desc.compact")))
		notifyDisp := "on"
		if st.NotifyDisabled {
			notifyDisp = "off"
		}
		fmt.Printf("%s        %s  %s\n",
			ui.SHeadDim.Render("notify"),
			ui.SBold.Render(notifyDisp),
			ui.SDim.Render(i18n.T("config.desc.notify")))
		awakeDisp := "on"
		if st.AwakeDisabled {
			awakeDisp = "off"
		}
		fmt.Printf("%s         %s  %s\n",
			ui.SHeadDim.Render("awake"),
			ui.SBold.Render(awakeDisp),
			ui.SDim.Render(i18n.T("config.desc.awake")))
		seamlessDisp := "on"
		if st.SeamlessDisabled {
			seamlessDisp = "off"
		}
		fmt.Printf("%s      %s  %s\n",
			ui.SHeadDim.Render("seamless"),
			ui.SBold.Render(seamlessDisp),
			ui.SDim.Render(i18n.T("config.desc.seamless")))
		fmt.Printf("%s          %s  %s\n",
			ui.SHeadDim.Render("lang"),
			ui.SBold.Render(i18n.DisplayPref(st.Language)),
			ui.SDim.Render(i18n.T("config.desc.lang")))
		return 0
	}
	if args[0] == "strategy" && len(args) == 2 {
		norm, ok := vault.NormalizeStrategy(args[1])
		if !ok {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("config.err.strategy"))
			return 2
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.Strategy = norm
		})
		if norm == vault.StrategyBalanced {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.strategy_balanced"))
		} else {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.strategy_drain"))
		}
		return 0
	}
	if args[0] == "reserve" && len(args) == 2 {
		val, err := strconv.ParseFloat(strings.TrimSuffix(args[1], "%"), 64)
		if err != nil || val < 0 || val > 50 {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("config.err.reserve"))
			return 2
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.ReservePct = val
			s.ReserveConfigured = true
		})
		if val == 0 {
			fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.reserve_off"), ui.SDim.Render("(reserve = 0%)"))
		} else {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.reserve_set", ui.SGoodB.Render(fmt.Sprintf("%.0f%%", val))))
		}
		return 0
	}
	if args[0] == "auto-compact" && (len(args) == 2 || (len(args) == 3 && args[2] == "--sync-shell")) {
		syncShell := len(args) == 3 && args[2] == "--sync-shell"
		shellHome := ""
		applyLaunchctl := false
		if syncShell && v.IsDefaultStateDir() {
			shellHome = vault.HomeDir()
			applyLaunchctl = true
		}
		norm, touched, err := v.SetAutoCompact(args[1], shellHome, applyLaunchctl)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 2
		}
		if norm == "off" {
			fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.compact_off"), ui.SDim.Render(i18n.T("config.ok.compact_off_hint")))
		} else {
			fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.compact_set", ui.SGoodB.Render(norm)), ui.SDim.Render("("+vault.AutoCompactEnvKey+"="+norm+")"))
		}
		if len(touched) > 0 {
			names := make([]string, 0, len(touched))
			for _, p := range touched {
				names = append(names, filepath.Base(p))
			}
			fmt.Printf("  %s %s %s\n", ui.SDim.Render("·"), ui.SDim.Render(i18n.T("config.ok.compact_synced", strings.Join(names, ", "))), ui.SDim.Render(i18n.T("config.ok.compact_synced_hint")))
		}
		return 0
	}
	if args[0] == "notify" && len(args) == 2 {
		low := strings.ToLower(strings.TrimSpace(args[1]))
		var disabled bool
		switch low {
		case "on", "true", "1":
			disabled = false
		case "off", "false", "0":
			disabled = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("config.err.notify"))
			return 2
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.NotifyDisabled = disabled
		})
		if disabled {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.notify_off"))
		} else {
			fmt.Printf("%s %s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.notify_on"), ui.SDim.Render(i18n.T("config.ok.notify_on_hint")))
		}
		return 0
	}
	if args[0] == "awake" && len(args) == 2 {
		low := strings.ToLower(strings.TrimSpace(args[1]))
		var disabled bool
		switch low {
		case "on", "true", "1":
			disabled = false
		case "off", "false", "0":
			disabled = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("config.err.awake"))
			return 2
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.AwakeDisabled = disabled
		})
		if disabled {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.awake_off"))
		} else {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.awake_on"))
		}
		return 0
	}
	if args[0] == "seamless" && len(args) == 2 {
		low := strings.ToLower(strings.TrimSpace(args[1]))
		var disabled bool
		switch low {
		case "on", "true", "1":
			disabled = false
		case "off", "false", "0":
			disabled = true
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("config.err.seamless"))
			return 2
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.SeamlessDisabled = disabled
		})
		if disabled {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.seamless_off"))
		} else {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.seamless_on"))
		}
		return 0
	}
	if (args[0] == "lang" || args[0] == "language") && len(args) == 2 {
		norm, ok := i18n.NormalizePref(args[1])
		if !ok {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("config.err.lang", args[1], strings.Join(i18n.Available(), ", ")))
			return 2
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.Language = norm
		})
		i18n.SetPref(norm)
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("config.ok.lang_set", ui.SGoodB.Render(i18n.DisplayPref(norm))))
		return 0
	}
	fmt.Fprintln(os.Stderr, i18n.T("config.usage"))
	return 2
}

func cmdAuth(v *vault.Vault, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Println(i18n.T("auth.usage.title"))
		fmt.Println(i18n.T("auth.usage.login"))
		fmt.Println(i18n.T("auth.usage.import"))
		fmt.Println(i18n.T("auth.usage.rm"))
		return 0
	}
	switch args[0] {
	case "login":
		return cmdLogin(v)
	case "import":
		return cmdImport(v, args[1:])
	case "rm", "remove":
		return cmdRemove(v, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("auth.err.unknown", args[0]))
		return 2
	}
}

func cmdLogin(v *vault.Vault) int {
	agyBin := vault.FindAgyBinary()
	fmt.Println(ui.SHeadDim.Render("→") + " " + i18n.T("auth.login.start", ui.SBold.Render("agy acp --login")) + " " + ui.SDim.Render(i18n.T("auth.login.start_hint")))
	email, err := v.LoginNewAccount(agyBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render("✗"), i18n.T("auth.login.fail", err))
		return 1
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("auth.login.ok", ui.SBold.Render(email)))
	return 0
}

func cmdImport(v *vault.Vault, args []string) int {
	if len(args) > 1 || (len(args) == 1 && (args[0] == "-h" || args[0] == "--help")) {
		fmt.Fprintln(os.Stderr, i18n.T("auth.import.usage"))
		if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
			return 0
		}
		return 2
	}
	var p string
	autoCurrent := false
	if len(args) == 0 {
		p = vault.ActiveTokenFile()
		autoCurrent = true
	} else {
		p = args[0]
	}
	if p == "~" {
		p = vault.HomeDir()
	} else if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		p = filepath.Join(vault.HomeDir(), p[2:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render("✗"), i18n.T("auth.import.bad_path", err))
		return 1
	}
	info, err := os.Stat(abs)
	if err != nil {
		if autoCurrent {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmberB.Render("!"), i18n.T("auth.import.no_active", abs, ui.SHeadDim.Render("agy-pro auth login")))
		} else {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render("✗"), i18n.T("auth.import.not_found", abs))
		}
		return 1
	}
	if !info.IsDir() {
		email, err := v.ImportTokenFile(abs)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render("✗"), i18n.T("auth.import.fail", err))
			return 1
		}
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("auth.import.ok_one", ui.SBold.Render(ui.DisplayEmail(email, ui.MaskEnabled()))))
		return 0
	}
	emails, err := v.ImportDirectory(abs)
	if err != nil || len(emails) == 0 {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmberB.Render("!"), i18n.T("auth.import.none_found", abs))
		return 1
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("auth.import.ok_many", len(emails), ui.SDim.Render("("+v.AccountsDir+")")))
	for _, e := range emails {
		fmt.Printf("  %s %s\n", ui.SGood.Render("·"), ui.DisplayEmail(e, ui.MaskEnabled()))
	}
	return 0
}

func cmdRemove(v *vault.Vault, args []string) int {
	if len(args) != 1 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stderr, i18n.T("auth.rm.usage"))
		return 2
	}
	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)
	email, errMsg := matchEmail(order, args[0])
	if email == "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
		return 1
	}
	v.RemoveAccount(email)
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("auth.rm.ok", email))
	return 0
}

func cmdUse(v *vault.Vault, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stderr, i18n.T("use.usage"))
		return 2
	}
	if len(args) > 1 {
		opts, pass := parseRunFlags(args[1:])
		opts.explicitAccount = args[0]
		return cmdRun(v, pass, opts)
	}
	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)
	email, errMsg := matchEmail(order, args[0])
	if email == "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
		return 1
	}
	_ = v.UpdateState(func(s *vault.State) {
		s.Active = email
		s.Order = order
		delete(s.Cooldowns, email)
		delete(s.PoolCooldowns, email)
	})
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("use.ok", ui.SBold.Render(email)))
	return 0
}

func cmdDoctor(v *vault.Vault, args []string) int {
	maskFlag := false
	for _, a := range args {
		switch a {
		case "--mask":
			maskFlag = true
		case "-h", "--help":
			fmt.Println("Usage: agy-pro doctor [--mask]")
			return 0
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}
	masked := maskFlag || ui.MaskEnabled()
	agyBin := vault.FindAgyBinary()
	okAll := true

	var envLines []string
	if info, err := os.Stat(agyBin); err == nil && vault.IsExecutableFile(agyBin, info) {
		c := exec.Command(agyBin, "--version")
		c.Stdin = nil
		vault.DetachCmd(c)
		out, _ := c.Output()
		envLines = append(envLines, fmt.Sprintf("  %s %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.agy_bin"), agyBin, ui.SDim.Render("v"+strings.TrimSpace(string(out)))))
	} else {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SRed.Render("✗"), i18n.T("doctor.agy_bin"), ui.SRed.Render(i18n.T("doctor.agy_missing", agyBin))))
		okAll = false
	}

	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)

	compactVal, hasCompact := vault.ResolveAutoCompact(st, "")
	env := vault.CleanNativeEnvWithCompact("", compactVal, hasCompact)
	var leaked []string
	var homeVal string
	var userProfileVal string
	var compactEnv string
	var forceFileEnv string
	var forceOSC8Env string
	for _, kv := range env {
		k, val, _ := strings.Cut(kv, "=")
		switch {
		case strings.EqualFold(k, "HOME"):
			homeVal = val
		case strings.EqualFold(k, "USERPROFILE"):
			userProfileVal = val
		case strings.EqualFold(k, vault.AutoCompactEnvKey):
			compactEnv = val
		case strings.EqualFold(k, vault.ForceFileTokenEnvKey):
			forceFileEnv = val
		case strings.EqualFold(k, vault.ForceOSC8EnvKey):
			forceOSC8Env = val
		}
		for _, bad := range vault.StripEnvKeys {
			if strings.EqualFold(k, bad) {
				leaked = append(leaked, k)
			}
		}
	}
	if runtime.GOOS == "windows" && userProfileVal != "" {
		homeVal = userProfileVal
	}
	if len(leaked) == 0 {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.net_iso"), ui.SDim.Render(i18n.T("doctor.net_clean"))))
	} else {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SRed.Render("✗"), i18n.T("doctor.net_iso"), ui.SRed.Render(i18n.T("doctor.net_leak", leaked))))
		okAll = false
	}
	if forceFileEnv == "1" {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.cred_iso"), ui.SDim.Render(i18n.T("doctor.cred_ok", vault.ForceFileTokenEnvKey))))
	} else {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SRed.Render("✗"), i18n.T("doctor.cred_iso"), ui.SRed.Render(i18n.T("doctor.cred_missing", vault.ForceFileTokenEnvKey))))
		okAll = false
	}
	if forceOSC8Env == "0" {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.osc8"), ui.SDim.Render(i18n.T("doctor.osc8_ok", vault.ForceOSC8EnvKey))))
	} else {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SAmber.Render("!"), i18n.T("doctor.osc8"), ui.SDim.Render(i18n.T("doctor.osc8_override", vault.ForceOSC8EnvKey, forceOSC8Env))))
	}
	envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.home"), ui.SDim.Render(homeVal)))
	envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.model"), ui.SDim.Render(i18n.T("doctor.model_native"))))

	envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.strategy"), ui.SDim.Render(vault.EffectiveStrategy(st))))
	envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.reserve"), ui.SDim.Render(i18n.T("doctor.reserve_val", st.ReservePct))))
	if compactEnv != "" {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.compact"), ui.SDim.Render(compactEnv+" ("+vault.AutoCompactEnvKey+")")))
	} else {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.compact"), ui.SDim.Render(i18n.T("doctor.compact_off"))))
	}
	if st.SeamlessDisabled {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.seamless"), ui.SDim.Render(i18n.T("doctor.seamless_off"))))
	} else {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.seamless"), ui.SDim.Render(i18n.T("doctor.seamless_on"))))
	}
	if os.Getenv("AGY_PRO_NO_PLUGIN") == "1" {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SAmber.Render("!"), i18n.T("doctor.slash"), ui.SDim.Render(i18n.T("doctor.slash_disabled"))))
	} else if ps := plugin.InspectStatus(""); ps.HasHook {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.slash"), ui.SDim.Render(i18n.T("doctor.slash_ok"))))
	} else {
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SAmber.Render("!"), i18n.T("doctor.slash"), ui.SDim.Render(i18n.T("doctor.slash_pending"))))
	}
	envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.lang"), ui.SDim.Render(i18n.DisplayPref(st.Language))))

	schemaSt := sessions.CheckSchema("")
	openSessions, _ := sessions.ListOpen("", "")
	switch {
	case !schemaSt.Exists:
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SAmber.Render("!"), i18n.T("doctor.schema"), ui.SDim.Render(i18n.T("doctor.schema_missing"))))
	case schemaSt.OK:
		openRun := 0
		for _, osess := range openSessions {
			if osess.Running {
				openRun++
			}
		}
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.schema"), ui.SDim.Render(i18n.T("doctor.schema_ok", schemaSt.TotalTopLevel, len(openSessions), openRun))))
	default:
		detail := schemaSt.Err
		if len(schemaSt.Missing) > 0 {
			detail = i18n.T("doctor.schema_missing_cols", strings.Join(schemaSt.Missing, ","))
		}
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SAmber.Render("!"), i18n.T("doctor.schema"), ui.SAmber.Render(i18n.T("doctor.schema_drift", detail))))
	}
	diskRep := sessions.AuditDisk("", nil)
	if diskRep.TotalBytes > 0 {
		diskDetail := fmt.Sprintf("%s (db %s · brain %s · log %s)",
			sessions.FmtBytes(diskRep.TotalBytes),
			sessions.FmtBytes(diskRep.ConversationsBytes),
			sessions.FmtBytes(diskRep.BrainBytes),
			sessions.FmtBytes(diskRep.LogsBytes))
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.disk"), ui.SDim.Render(diskDetail)))
	}
	chSt := inspectChromeReadiness(0)
	if chSt.Ready {
		chDetail := fmt.Sprintf("Chrome v%s (>=%d) · npx ok", chSt.BrowserVersion, minAgyBrowserChromeMajor)
		if chSt.CDPConnected {
			chDetail += fmt.Sprintf(" · CDP live (%d tabs)", chSt.CDPTabs)
		} else {
			chDetail += " · run `agy-pro chrome inspect`"
		}
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SGood.Render("✓"), i18n.T("doctor.chrome"), ui.SDim.Render(chDetail)))
	} else {
		chDetail := "install Chrome v144+ & Node.js (npx) for `/browser`"
		if chSt.BrowserPath != "" && !chSt.VersionOK && chSt.BrowserVersion != "" {
			chDetail = fmt.Sprintf("Chrome v%s < %d (upgrade Chrome for `/browser`)", chSt.BrowserVersion, minAgyBrowserChromeMajor)
		} else if !chSt.NpxOK {
			chDetail = "npx missing from PATH (needed for `/browser` chrome-devtools-mcp)"
		}
		envLines = append(envLines, fmt.Sprintf("  %s %s %s", ui.SAmber.Render("!"), i18n.T("doctor.chrome"), ui.SDim.Render(chDetail)))
	}

	var acctLines []string
	if len(order) == 0 {
		acctLines = append(acctLines, fmt.Sprintf("  %s %s", ui.SRed.Render("✗"), ui.SAmber.Render(i18n.T("doctor.pool_empty"))))
		okAll = false
	}
	for _, e := range order {
		meta, err := vault.ReadTokenMeta(accounts[e].TokenFile)
		good := err == nil && meta.HasRefresh
		if !good {
			okAll = false
		}
		mark := ui.SDim.Render("○")
		shown := ui.DisplayEmail(e, masked)
		name := shown
		if e == st.Active {
			mark = ui.SGoodB.Render("●")
			name = ui.SBold.Render(shown)
		}
		tokStatus := ui.SGood.Render(i18n.T("doctor.tok_ok"))
		if !good {
			tokStatus = ui.SRed.Render(i18n.T("doctor.tok_bad"))
		}
		acctLines = append(acctLines, fmt.Sprintf("  %s %s  %s", mark, ui.Pad(name, 26, ui.AlignLeft), tokStatus))
	}

	termW := ui.TerminalColumns(96)
	cardW := termW
	if cardW > 96 {
		cardW = 96
	}
	if cardW < 56 {
		cardW = 56
	}

	badge := ui.BadgePass.Render("PASS")
	if !okAll {
		badge = ui.BadgeFail.Render("FAIL")
	}

	fmt.Println()
	fmt.Println(ui.RenderLogoBanner([]string{
		badge + " " + ui.Brand("agy-pro") + " " + ui.SDim.Render("v"+vault.Version+" · doctor"),
		ui.SDim.Render(i18n.T("help.tagline")),
		ui.SDim.Render(fmt.Sprintf("%s/%s · %s", runtime.GOOS, runtime.GOARCH, i18n.DisplayPref(st.Language))),
		ui.SDim.Render("by "+vault.Author+" · ") + ui.SHeadDim.Render(vault.RepoURL),
		"",
		"",
	}))
	fmt.Println()

	var b strings.Builder
	b.WriteString(ui.SHead.Render(i18n.T("doctor.section.env")) + "\n")
	b.WriteString(strings.Join(envLines, "\n") + "\n\n")
	b.WriteString(ui.SHead.Render(i18n.T("doctor.section.pool", len(order))) + " " + ui.SDim.Render(v.AccountsDir) + "\n")
	b.WriteString(strings.Join(acctLines, "\n"))

	fmt.Println(ui.RenderCard(b.String(), cardW, ui.ColorRule))
	if okAll {
		return 0
	}
	return 1
}

type runOptions struct {
	explicitAccount     string
	title               string
	autoSwitch          bool
	hasSeamlessOverride bool
	seamless            bool
	refreshBefore       bool
	forceNext           bool
	pinInitial          bool
	noPicker            bool
	resumeLast          bool
	hasReserve          bool
	reservePct          float64
	autoCompact         string
	flagErr             string
}

func resolveSeamlessMode(opts runOptions, st *vault.State) bool {
	if opts.hasSeamlessOverride {
		return opts.seamless
	}
	if raw, ok := os.LookupEnv("AGY_PRO_SEAMLESS"); ok && strings.TrimSpace(raw) != "" {
		v := strings.TrimSpace(raw)
		if v == "0" || strings.EqualFold(v, "false") || strings.EqualFold(v, "off") {
			return false
		}
		if v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on") {
			return true
		}
	}
	if st != nil && st.SeamlessDisabled {
		return false
	}
	return true
}

func parseRunFlags(argv []string) (runOptions, []string) {
	opts := runOptions{autoSwitch: true}
	var pass []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			pass = append(pass, argv[i+1:]...)
			break
		}
		switch {
		case a == "--account" && i+1 < len(argv):
			opts.explicitAccount = argv[i+1]
			i++
		case strings.HasPrefix(a, "--account="):
			opts.explicitAccount = strings.TrimPrefix(a, "--account=")
		case a == "--title" && i+1 < len(argv):
			opts.title = argv[i+1]
			i++
		case strings.HasPrefix(a, "--title="):
			opts.title = strings.TrimPrefix(a, "--title=")
		case a == "--reserve" && i+1 < len(argv):
			val, err := strconv.ParseFloat(strings.TrimSuffix(argv[i+1], "%"), 64)
			if err != nil || val < 0 || val > 50 {
				opts.flagErr = i18n.T("run.err.reserve_range")
			} else {
				opts.hasReserve = true
				opts.reservePct = val
			}
			i++
		case strings.HasPrefix(a, "--reserve="):
			raw := strings.TrimSuffix(strings.TrimPrefix(a, "--reserve="), "%")
			val, err := strconv.ParseFloat(raw, 64)
			if err != nil || val < 0 || val > 50 {
				opts.flagErr = i18n.T("run.err.reserve_range")
			} else {
				opts.hasReserve = true
				opts.reservePct = val
			}
		case a == "--auto-compact" && i+1 < len(argv):
			if norm, err := vault.NormalizeAutoCompact(argv[i+1]); err != nil {
				opts.flagErr = err.Error()
			} else {
				opts.autoCompact = norm
			}
			i++
		case strings.HasPrefix(a, "--auto-compact="):
			if norm, err := vault.NormalizeAutoCompact(strings.TrimPrefix(a, "--auto-compact=")); err != nil {
				opts.flagErr = err.Error()
			} else {
				opts.autoCompact = norm
			}
		case a == "--no-auto-switch":
			opts.autoSwitch = false
		case a == "--seamless":
			opts.hasSeamlessOverride = true
			opts.seamless = true
		case a == "--no-seamless":
			opts.hasSeamlessOverride = true
			opts.seamless = false
		case a == "--refresh":
			opts.refreshBefore = true
		default:
			pass = append(pass, a)
		}
	}
	return opts, pass
}

func isPrintModeArgs(args []string) bool {
	for _, a := range args {
		if a == "-p" || a == "--print" || a == "--prompt" || strings.HasPrefix(a, "--print=") {
			return true
		}
	}
	return false
}

func extractCLIModel(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == "--model" && i+1 < len(args) {
			return strings.TrimSpace(args[i+1])
		}
		if strings.HasPrefix(a, "--model=") {
			return strings.TrimSpace(strings.TrimPrefix(a, "--model="))
		}
	}
	return ""
}

// pickLaunchAccount chooses the best starting account for launching agy or Desktop without
// ever hard-blocking launch when Gemini (or even both pools) are exhausted or cooling:
//  1. If --model explicitly targets Claude/GPT, try PoolClaude first.
//  2. Otherwise try PoolGemini via router.Pick.
//  3. If Gemini is exhausted across all accounts, fall back to an account with remaining
//     Claude/GPT quota (with a clear amber notice).
//  4. If both pools are exhausted/cooling, warn cleanly (including soonest reset) and still
//     fall back to the active/first account so the user can open/create conversations.
func pickLaunchAccount(
	order []string,
	accounts map[string]*vault.Account,
	st *vault.State,
	quotas map[string]*vault.Quota,
	agyArgs []string,
	forceNext bool,
	reservePct float64,
	now float64,
) (picked string, reason string, warnMsg string) {
	if len(order) == 0 {
		return "", "pool-empty", ""
	}
	masked := ui.MaskEnabled()
	if cliModel := extractCLIModel(agyArgs); cliModel != "" && router.ClassifyModelPool(cliModel) == router.PoolClaude {
		if cp, cr := router.PickForPool(order, st.Active, router.PoolClaude, st, quotas, forceNext, reservePct, now); cp != "" {
			return cp, cr, ""
		}
	}

	p, r := router.Pick(order, st, quotas, forceNext, reservePct, now)
	if p != "" {
		return p, r, ""
	}

	// Gemini pool is exhausted/cooling across all accounts; check whether Claude/GPT still has quota.
	if cp, _ := router.PickForPool(order, st.Active, router.PoolClaude, st, quotas, forceNext, reservePct, now); cp != "" {
		return cp, "claude-fallback", i18n.T("run.gemini_exhausted_claude_ok", r, ui.DisplayEmail(cp, masked))
	}

	// Both pools are exhausted/cooling: warn clearly but never block launching agy.
	fallback := order[0]
	if st != nil && st.Active != "" && accounts[st.Active] != nil {
		fallback = st.Active
	}
	return fallback, "exhausted-continue", i18n.T("run.all_exhausted_continue", r, ui.DisplayEmail(fallback, masked))
}

func cmdRun(v *vault.Vault, agyArgs []string, opts runOptions) int {
	if opts.flagErr != "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), opts.flagErr)
		return 2
	}
	accounts := v.ListAccounts()
	st := v.LoadState()
	order := v.OrderedEmails(accounts, st)
	if len(order) == 0 {
		fmt.Fprintf(os.Stderr, "%s %s\n",
			ui.SRedB.Render(i18n.T("common.error_prefix")),
			i18n.T("common.pool_empty_err", ui.SHeadDim.Render("agy-pro auth login"), ui.SHeadDim.Render("agy-pro auth import <dir>")))
		return 1
	}

	reservePct := st.ReservePct
	if opts.hasReserve {
		reservePct = opts.reservePct
	}

	agyBin := vault.FindAgyBinary()
	now := float64(time.Now().UnixNano()) / 1e9
	quotas := quota.Effective(st, now)

	var currentEmail string
	if opts.explicitAccount != "" {
		email, errMsg := matchEmail(order, opts.explicitAccount)
		if email == "" {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), errMsg)
			return 1
		}
		currentEmail = email
		_ = v.UpdateState(func(s *vault.State) {
			s.Active = currentEmail
			s.Order = order
			delete(s.Cooldowns, currentEmail)
			delete(s.PoolCooldowns, currentEmail)
		})
	} else {
		oldActive := st.Active
		picked, reason, warnMsg := pickLaunchAccount(order, accounts, st, quotas, agyArgs, opts.forceNext, reservePct, now)
		if warnMsg != "" {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmberB.Render("!"), warnMsg)
		}
		currentEmail = picked
		if opts.forceNext && oldActive != "" && oldActive != currentEmail {
			m := ui.MaskEnabled()
			fmt.Fprintf(os.Stderr, "%s %s %s %s %s\n",
				ui.Brand("agy-pro"),
				ui.SDim.Render("·"),
				ui.SDim.Render(ui.DisplayEmail(oldActive, m)),
				ui.SAccentB.Render("→"),
				ui.SGoodB.Render(ui.DisplayEmail(currentEmail, m)))
		} else if reason == "reserve-advanced" && oldActive != "" && oldActive != currentEmail {
			m := ui.MaskEnabled()
			fmt.Fprintf(os.Stderr, "%s %s %s %s %s\n",
				ui.Brand("agy-pro"),
				ui.SDim.Render("·"),
				ui.SAmber.Render(i18n.T("run.proactive_low", ui.DisplayEmail(oldActive, m), reservePct)),
				ui.SDim.Render("→"),
				ui.SGoodB.Render(ui.DisplayEmail(currentEmail, m)))
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.Active = currentEmail
			s.Order = order
		})
	}

	if opts.refreshBefore {
		ui.StderrProgress(i18n.T("run.refreshing_acct", currentEmail), false)
		q := quota.ProbeAccount(accounts[currentEmail], agyBin, 35*time.Second)
		ui.StderrProgress("", true)
		_ = v.UpdateState(func(s *vault.State) {
			s.Quotas[currentEmail] = mergeQuotaResult(s.Quotas[currentEmail], q)
			router.ReconcileCooldownWithQuota(s, currentEmail, q)
		})
		st = v.LoadState()
		now = float64(time.Now().UnixNano()) / 1e9
		quotas = quota.Effective(st, now)
		if opts.explicitAccount == "" {
			picked, _, warnMsg := pickLaunchAccount(order, accounts, st, quotas, agyArgs, false, reservePct, now)
			if warnMsg != "" {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmberB.Render("!"), warnMsg)
			}
			currentEmail = picked
			_ = v.UpdateState(func(s *vault.State) {
				s.Active = currentEmail
				s.Order = order
			})
		}
	}

	printMode := isPrintModeArgs(agyArgs)
	cleanArgs := runner.StripLogFileArg(agyArgs)
	convID := runner.ExtractCLIConversationID(cleanArgs)

	cwd, _ := os.Getwd()
	if opts.resumeLast && convID == "" {
		if saved := lookupLastConv(st.LastConv, cwd); saved != "" {
			convID = saved
			cleanArgs = runner.StripResumeAndPromptArgs(cleanArgs)
		} else {
			fmt.Fprintln(os.Stderr, ui.SDim.Render(i18n.T("run.no_last_conv")))
		}
	}

	promptInteractive := ""
	maxAttempts := len(order)
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	v.PruneLogs(20)

	if !printMode && v.IsDefaultStateDir() && os.Getenv("AGY_PRO_NO_PLUGIN") != "1" {
		if exe, err := os.Executable(); err == nil && exe != "" {
			_ = plugin.EnsureSlashHook(exe)
		}
	}

	var seamlessProxy *seamless.Proxy
	var seamlessProvider *seamless.VaultTokenProvider
	var liveState struct {
		mu       sync.Mutex
		curEmail string
		curConv  string
		writeFn  func(email, cid string)
	}
	liveState.curEmail = currentEmail
	if resolveSeamlessMode(opts, st) {
		seamlessLog := filepath.Join(v.LogsDir, fmt.Sprintf("seamless-%d.log", os.Getpid()))
		seamlessProvider = seamless.NewVaultTokenProvider(
			v, agyBin, currentEmail, reservePct, opts.autoSwitch,
			func(oldEmail, newEmail, reason string) {
				liveState.mu.Lock()
				liveState.curEmail = newEmail
				cid := liveState.curConv
				fn := liveState.writeFn
				liveState.mu.Unlock()
				if fn != nil {
					fn(newEmail, cid)
				}
				if reason != "manual-slash-next" {
					spawnDetachedSelf(v.StateDir, "_verify", oldEmail)
					if !printMode && !st.NotifyDisabled {
						runner.NewNotifier(true, runner.DefaultNotifyMinDuration).NotifyFailover(oldEmail, newEmail, "seamless")
					}
				}
			},
		)
		if opts.pinInitial || opts.explicitAccount != "" {
			seamlessProvider.PinCurrent(currentEmail, true)
		}
		sp, err := seamless.Start(seamless.Options{
			Provider: seamlessProvider,
			LogPath:  seamlessLog,
			TempDir:  v.StateDir,
			OnDispatch: func(email, pool, model string) {
				usage.AppendDispatchEvent(v.StateDir, usage.DispatchEvent{
					Email: email,
					Pool:  pool,
					Model: model,
				})
			},
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmberB.Render("!"), i18n.T("run.seamless_start_err", err))
		} else {
			seamlessProxy = sp
			defer seamlessProxy.Close()
		}
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		acct := accounts[currentEmail]
		if !printMode {
			if meta, err := vault.ReadTokenMeta(acct.TokenFile); err == nil && meta.Expiry > 0 && meta.Expiry <= float64(time.Now().Unix())+60 {
				ui.StderrProgress(i18n.T("run.warming_tok", currentEmail), false)
				qWarm := quota.ProbeAccountCLI(acct, agyBin, 20*time.Second)
				ui.StderrProgress("", true)
				if qWarm != nil && qWarm.Error == "" {
					_ = v.UpdateState(func(s *vault.State) {
						s.Quotas[currentEmail] = mergeQuotaResult(s.Quotas[currentEmail], qWarm)
						router.ReconcileCooldownWithQuota(s, currentEmail, qWarm)
					})
					st = v.LoadState()
					quotas = quota.Effective(st, float64(time.Now().UnixNano())/1e9)
				}
			}
		}

		var releaseLaunch func()
		if !printMode {
			var err error
			releaseLaunch, err = v.ActivateTokenAndHold(acct)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("run.activate_err", err))
				return 1
			}
		} else {
			if err := v.ActivateToken(acct); err != nil {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("run.activate_err", err))
				return 1
			}
		}

		if !printMode {
			if standby := router.NextStandby(order, currentEmail, st, quotas, float64(time.Now().UnixNano())/1e9); standby != "" {
				if sm, err := vault.ReadTokenMeta(accounts[standby].TokenFile); err == nil && sm.Expiry > 0 && sm.Expiry <= float64(time.Now().Unix())+300 {
					spawnDetachedSelf(v.StateDir, "_warm", standby)
				}
			}
		}

		if !printMode {
			q := quotas[currentEmail]
			var qParts []string
			if q != nil {
				qParts = append(qParts, ui.SDim.Render("5h ")+ui.RenderBar(q.H5Used, 5))
				qParts = append(qParts, ui.SDim.Render("7d ")+ui.RenderBar(q.D7Used, 5))
			} else {
				qParts = append(qParts, ui.SDim.Render("native direct"))
			}
			if seamlessProxy != nil {
				qParts = append([]string{ui.SHeadDim.Render("seamless")}, qParts...)
			}
			fmt.Fprintf(os.Stderr, "%s %s %s %s %s\n",
				ui.Brand("agy-pro"),
				ui.SDim.Render("·"),
				ui.SGoodB.Render("●")+" "+ui.SBold.Render(ui.DisplayEmail(currentEmail, ui.MaskEnabled())),
				ui.SDim.Render("·"),
				strings.Join(qParts, ui.SDim.Render("  ")))
		}

		logPath := filepath.Join(v.LogsDir, fmt.Sprintf("agy-pro-%d-%d-%d.log", time.Now().Unix(), os.Getpid(), attempt))
		var fullArgs []string
		if attempt == 0 && !opts.resumeLast {
			fullArgs = runner.BuildAgyArgs(cleanArgs, logPath, "", "")
		} else {
			relaunchBase := runner.StripResumeAndPromptArgs(cleanArgs)
			fullArgs = runner.BuildAgyArgs(relaunchBase, logPath, convID, promptInteractive)
		}

		compactVal, hasCompact := vault.ResolveAutoCompact(st, opts.autoCompact)
		agyEnv := vault.CleanNativeEnvWithCompact("", compactVal, hasCompact)
		if seamlessProxy != nil {
			agyEnv = seamlessProxy.ChildEnv(agyEnv)
		}

		var res *runner.RunResult
		if printMode {
			res = runner.RunPrintOnce(agyBin, fullArgs, logPath, acct, opts.autoSwitch, agyEnv)
		} else {
			pid := os.Getpid()
			ttyName := vault.CurrentTTYName()
			startedAt := float64(time.Now().Unix())
			writeLiveFor := func(email, cid string) {
				v.WriteLiveSession(vault.LiveSession{
					PID:       pid,
					ConvID:    cid,
					Email:     email,
					TTY:       ttyName,
					CWD:       cwd,
					StartedAt: startedAt,
				})
			}
			liveState.mu.Lock()
			liveState.curEmail = currentEmail
			liveState.curConv = convID
			liveState.writeFn = writeLiveFor
			liveState.mu.Unlock()
			writeLive := func(cid string) {
				liveState.mu.Lock()
				liveState.curConv = cid
				em := liveState.curEmail
				liveState.mu.Unlock()
				writeLiveFor(em, cid)
			}
			writeLive(convID)
			res = runner.RunInteractiveOnce(agyBin, fullArgs, logPath, runner.InteractiveOptions{
				InitialConvID:     convID,
				CustomTitle:       opts.title,
				NotifyEnabled:     !st.NotifyDisabled,
				KeepAwakeEnabled:  !st.AwakeDisabled,
				ReleaseLaunchLock: releaseLaunch,
				OnConvChange:      writeLive,
			}, acct, opts.autoSwitch, agyEnv)
			v.RemoveLiveSession(pid)
		}
		v.SyncBackToken(acct)

		if res.ConvID != "" {
			resolved := sessions.ResolveRootID("", res.ConvID)
			if resolved != "" {
				convID = resolved
			}
			if convID != "" && runner.ConversationExists(convID) {
				savedConv := convID
				dirKey := normalizeDirKey(cwd)
				_ = v.UpdateState(func(s *vault.State) {
					s.LastConv[dirKey] = savedConv
				})
			}
		}

		if !res.QuotaHit {
			if printMode {
				if res.Stdout != "" {
					_, _ = os.Stdout.WriteString(res.Stdout)
				}
				if res.Stderr != "" {
					_, _ = os.Stderr.WriteString(res.Stderr)
				}
			}
			return res.ReturnCode
		}

		now = float64(time.Now().UnixNano()) / 1e9
		resetSec := 1800
		kindLabel := i18n.T("run.kind.exhausted")
		cdReason := "429 verifying..."
		spawnAsyncVerify := false

		if res.ExhaustionKind == "fast" {
			kindLabel = i18n.T("run.kind.fast")
			cdReason = "429 fast-failover verifying"
			spawnAsyncVerify = true
		} else if res.VerifiedQuota != nil {
			switch res.ExhaustionKind {
			case "7d":
				kindLabel = i18n.T("run.kind.7d")
				cdReason = "7d quota exhausted"
				if res.VerifiedQuota.D7Reset > now {
					resetSec = int(res.VerifiedQuota.D7Reset - now)
				} else {
					resetSec = 3600
				}
			case "5h":
				kindLabel = i18n.T("run.kind.5h")
				cdReason = "5h quota exhausted"
				if res.VerifiedQuota.H5Reset > now {
					resetSec = int(res.VerifiedQuota.H5Reset - now)
				} else {
					resetSec = 3600
				}
			case "claude-7d":
				kindLabel = i18n.T("run.kind.claude_7d")
				cdReason = "claude-7d quota exhausted"
				if res.VerifiedQuota.C7Reset > now {
					resetSec = int(res.VerifiedQuota.C7Reset - now)
				} else {
					resetSec = 3600
				}
			case "claude-5h":
				kindLabel = i18n.T("run.kind.claude_5h")
				cdReason = "claude-5h quota exhausted"
				if res.VerifiedQuota.C5Reset > now {
					resetSec = int(res.VerifiedQuota.C5Reset - now)
				} else {
					resetSec = 3600
				}
			}
		} else {
			kindLabel = i18n.T("run.kind.suspected")
			cdReason = "429 suspected quota"
		}

		oldEmail := currentEmail
		_ = v.UpdateState(func(s *vault.State) {
			if res.VerifiedQuota != nil {
				s.Quotas[oldEmail] = mergeQuotaResult(s.Quotas[oldEmail], res.VerifiedQuota)
			}
			router.MarkCooldown(s, oldEmail, resetSec, cdReason, now)
		})
		if spawnAsyncVerify {
			spawnDetachedSelf(v.StateDir, "_verify", oldEmail)
		}

		st = v.LoadState()
		quotas = quota.Effective(st, now)

		if !opts.autoSwitch {
			if printMode && res.Stdout != "" {
				_, _ = os.Stdout.WriteString(res.Stdout)
			}
			return 2
		}

		nextEmail, msg := router.Pick(order, st, quotas, true, reservePct, now)
		if nextEmail == "" || nextEmail == currentEmail {
			fmt.Fprintf(os.Stderr, "\n%s %s %s: %s\n", ui.SRedB.Render("✗"), oldEmail, kindLabel, msg)
			return 2
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.Active = nextEmail
			s.Order = order
		})

		if !printMode {
			if convID != "" {
				convID = sessions.ResolveRootID("", convID)
			}
			if convID == "" || !runner.ConversationExists(convID) {
				fmt.Fprintf(os.Stderr, "\n%s %s %s %s %s\n",
					ui.Brand("agy-pro"),
					ui.SAmber.Render("↻"),
					ui.SDim.Render(oldEmail+" "+kindLabel),
					ui.SAccentB.Render("→"),
					ui.SGoodB.Render(nextEmail))
				fmt.Fprintf(os.Stderr, "%s %s\n",
					ui.SAmberB.Render("!"), i18n.T("run.failover_no_conv", ui.SHeadDim.Render("agy-pro resume")))
				return 2
			}
		}

		resumeNote := ""
		if convID != "" {
			shortID := convID
			if len(shortID) > 8 {
				shortID = shortID[:8]
			}
			resumeNote = " " + ui.SDim.Render("resume "+shortID)
		}
		fmt.Fprintf(os.Stderr, "\n%s %s %s %s %s%s\n",
			ui.Brand("agy-pro"),
			ui.SAmber.Render("↻"),
			ui.SDim.Render(ui.DisplayEmail(oldEmail, ui.MaskEnabled())+" "+kindLabel),
			ui.SAccentB.Render("→"),
			ui.SGoodB.Render(ui.DisplayEmail(nextEmail, ui.MaskEnabled())),
			resumeNote)

		if !printMode {
			runner.NewNotifier(!st.NotifyDisabled, runner.DefaultNotifyMinDuration).NotifyFailover(oldEmail, nextEmail, res.Title)
		}

		currentEmail = nextEmail
		if !printMode {
			promptInteractive = runner.ResumeContinuePrompt()
		}
	}
	return 2
}

func shouldQuietFirstRun(argv []string) bool {
	if isPrintModeArgs(argv) {
		return true
	}
	for _, a := range argv {
		if a == "--json" {
			return true
		}
	}
	return false
}

// parseNextArgs parses arguments after `agy-pro next`.
//   - No args -> switch active account only (launch=false).
//   - Any args -> switch to next account AND launch native `agy` passing all native flags verbatim
//     (e.g. `agy-pro next --dangerously-skip-permissions`, `agy-pro next -c`, `agy-pro next --conversation=<id>`).
//   - Bare `--resume` or `-r` with no following conversation ID -> keeps shorthand `resumeLast=true`.
func parseNextArgs(rest []string) (runOptions, []string, bool) {
	if len(rest) == 0 {
		return runOptions{}, nil, false
	}
	resumeLast := false
	noPicker := false
	cleaned := make([]string, 0, len(rest))
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if a == "--" {
			cleaned = append(cleaned, rest[i:]...)
			break
		}
		if a == "--auto" || a == "--no-picker" {
			noPicker = true
			continue
		}
		if a == "--resume" || a == "-r" {
			// Bare `--resume` / `-r` (no following value, or followed by another flag) -> resumeLast shorthand.
			// If followed by a conversation ID (non-flag), preserve both tokens for native agy!
			if i+1 >= len(rest) || strings.HasPrefix(rest[i+1], "-") {
				resumeLast = true
				continue
			}
			cleaned = append(cleaned, a, rest[i+1])
			i++
			continue
		}
		cleaned = append(cleaned, a)
	}
	if len(cleaned) == 0 && !resumeLast {
		return runOptions{noPicker: noPicker, forceNext: true}, nil, false
	}
	opts, pass := parseRunFlags(cleaned)
	opts.forceNext = true
	opts.resumeLast = resumeLast
	opts.noPicker = noPicker
	return opts, pass, true
}

func isKnownSubcommand(s string) bool {
	for _, c := range validSubcommands {
		if c == s {
			return true
		}
	}
	return false
}

func bootstrapFirstRun(v *vault.Vault, argv []string, explicitDir bool) {
	_ = explicitDir
	if len(argv) > 0 {
		switch argv[0] {
		case "-h", "--help", "help", "-V", "--version", "_verify", "_warm", "_hook":
			return
		}
		// Never mutate state on unknown/typo subcommands
		if !strings.HasPrefix(argv[0], "-") && !isKnownSubcommand(argv[0]) {
			return
		}
	}
	// Strictly zero-dotfile side effects on first run: persist default Auto-compact only in state.json
	// (passed via child env to agy). Users can opt into syncing shell rc via `config auto-compact ... --sync-shell`.
	configured, _, err := v.EnsureFirstRunConfig("", false)
	if err != nil || !configured || shouldQuietFirstRun(argv) {
		return
	}
	msg := i18n.T("run.first_run_init", vault.DefaultAutoCompact)
	fmt.Fprintf(os.Stderr, "%s %s %s\n", ui.Brand("agy-pro"), ui.SDim.Render("·"), ui.SGood.Render(msg))
}

func cmdResume(v *vault.Vault, rest []string) int {
	if len(rest) == 1 && (rest[0] == "-h" || rest[0] == "--help") {
		fmt.Println(i18n.T("resume.usage.1"))
		fmt.Println(i18n.T("resume.usage.2"))
		fmt.Println(i18n.T("resume.usage.3"))
		return 0
	}
	opts, pass := parseRunFlags(rest)
	if opts.flagErr != "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), opts.flagErr)
		return 2
	}
	if len(pass) > 0 && !strings.HasPrefix(pass[0], "-") {
		conv := pass[0]
		return cmdRun(v, append([]string{"--resume", conv}, pass[1:]...), opts)
	}

	if !isPrintModeArgs(pass) && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
		list, err := sessions.List("", 300)
		if err == nil && len(list) > 0 {
			cwd, _ := os.Getwd()
			accounts := v.ListAccounts()
			st := v.LoadState()
			order := v.OrderedEmails(accounts, st)
			activeEmail := st.Active
			if opts.explicitAccount != "" {
				if matched, _ := matchEmail(order, opts.explicitAccount); matched != "" {
					activeEmail = matched
				} else {
					activeEmail = opts.explicitAccount
				}
			} else if _, ok := accounts[activeEmail]; !ok && len(order) > 0 {
				activeEmail = order[0]
			}

			picked, pickErr := tui.RunSessionPicker(list, cwd, activeEmail)
			if pickErr != nil {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("resume.picker_err", pickErr))
				return 1
			}
			if !picked.Selected {
				return 0
			}
			if picked.UseNextAccount {
				opts.forceNext = true
				opts.explicitAccount = ""
			}
			return cmdRun(v, append([]string{"--resume", picked.ConversationID}, pass...), opts)
		}
	}

	opts.resumeLast = true
	return cmdRun(v, pass, opts)
}

func runCLI(argv []string, stateDir string) int {
	// Ultra-fast zero-IO dispatch for Antigravity PreInvocation hook (`agy-pro _hook`):
	// avoids touching state.json or initializing i18n on the 99.9% of turns that aren't `/next`.
	if len(argv) > 0 && argv[0] == "_hook" {
		return slash.RunHook(stateDir, os.Stdin, os.Stdout)
	}
	explicitDir := stateDir != "" || os.Getenv("AGY_PRO_STATE_DIR") != ""
	if stateDir == "" {
		stateDir = os.Getenv("AGY_PRO_STATE_DIR")
	}
	v := vault.New(stateDir)
	// Load language preference without creating state directories on --help/--version or typos.
	savedLang := ""
	if _, err := os.Stat(v.StateFile); err == nil {
		savedLang = v.LoadState().Language
	}
	i18n.Init(savedLang, v.StateDir)
	bootstrapFirstRun(v, argv, explicitDir)
	if len(argv) == 0 {
		return cmdRun(v, nil, runOptions{autoSwitch: true})
	}

	cmd := argv[0]
	rest := argv[1:]

	switch cmd {
	case "-h", "--help", "help":
		fmt.Print(renderHelp())
		return 0
	case "-V", "--version":
		fmt.Print(renderVersion())
		return 0
	case "--":
		return cmdRun(v, rest, runOptions{autoSwitch: true})
	case "_verify":
		return cmdInternalVerify(v, rest)
	case "_warm":
		return cmdInternalWarm(v, rest)
	case "ui":
		return cmdUI(v, rest)
	case "status":
		return cmdStatus(v, rest)
	case "colab":
		return cmdColab(v, rest)
	case "web":
		return cmdWeb(v, rest)
	case "chrome":
		return cmdChrome(v, rest)
	case "app":
		return cmdApp(v, rest)
	case "mcp":
		return cmdMCP(v, rest)
	case "plugin":
		return cmdPlugin(rest)
	case "usage":
		return cmdUsage(v, rest)
	case "resume":
		return cmdResume(v, rest)
	case "search":
		return cmdSearch(rest)
	case "history":
		return cmdHistory(v, rest)
	case "export":
		return cmdExport(rest)
	case "handoff":
		return cmdHandoff(rest)
	case "next":
		if len(rest) == 1 && (rest[0] == "-h" || rest[0] == "--help") {
			fmt.Println(i18n.T("next.usage"))
			return 0
		}
		opts, pass, launch := parseNextArgs(rest)
		if opts.flagErr != "" {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), opts.flagErr)
			return 2
		}
		isInteractiveTTY := !opts.noPicker && opts.explicitAccount == "" && !isPrintModeArgs(pass) &&
			term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
		if isInteractiveTTY {
			accounts := v.ListAccounts()
			st := v.LoadState()
			order := v.OrderedEmails(accounts, st)
			if len(order) == 0 {
				fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")),
					i18n.T("common.pool_empty_err", ui.SHeadDim.Render("agy-pro auth login"), ui.SHeadDim.Render("agy-pro auth import <dir>")))
				return 1
			}
			effReserve := st.ReservePct
			if opts.hasReserve {
				effReserve = opts.reservePct
			}
			picked, pickErr := tui.RunAccountPicker(v, vault.FindAgyBinary(), effReserve, launch)
			if pickErr != nil {
				fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), pickErr)
				return 1
			}
			if !picked.Selected || picked.Email == "" {
				return 0
			}
			if launch {
				opts.explicitAccount = picked.Email
				opts.forceNext = false
				opts.pinInitial = true
				return cmdRun(v, pass, opts)
			}
			old := st.Active
			if old == "" {
				old = i18n.T("common.none")
			}
			_ = v.UpdateState(func(s *vault.State) {
				s.Active = picked.Email
				s.Order = order
				delete(s.Cooldowns, picked.Email)
				delete(s.PoolCooldowns, picked.Email)
			})
			if acct := accounts[picked.Email]; acct != nil {
				_ = v.ActivateToken(acct)
			}
			m := ui.MaskEnabled()
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("next.ok", ui.SDim.Render(ui.DisplayEmail(old, m)), ui.SAccentB.Render("→"), ui.SBold.Render(ui.DisplayEmail(picked.Email, m))))
			return 0
		}
		if launch {
			return cmdRun(v, pass, opts)
		}
		accounts := v.ListAccounts()
		st := v.LoadState()
		order := v.OrderedEmails(accounts, st)
		now := float64(time.Now().UnixNano()) / 1e9
		quotas := quota.Effective(st, now)
		old := st.Active
		if old == "" {
			old = i18n.T("common.none")
		}
		nxt, msg := router.Pick(order, st, quotas, true, st.ReservePct, now)
		if nxt == "" {
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SAmberB.Render("!"), msg)
			return 2
		}
		_ = v.UpdateState(func(s *vault.State) {
			s.Active = nxt
			s.Order = order
		})
		if acct := accounts[nxt]; acct != nil {
			_ = v.ActivateToken(acct)
		}
		fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("next.ok", ui.SDim.Render(old), ui.SAccentB.Render("→"), ui.SBold.Render(nxt)))
		return 0
	case "use":
		return cmdUse(v, rest)
	case "auth":
		return cmdAuth(v, rest)
	case "config":
		return cmdConfig(v, rest)
	case "clean":
		return cmdClean(rest)
	case "update":
		return cmdUpdate(rest)
	case "doctor":
		return cmdDoctor(v, rest)
	}

	if !strings.HasPrefix(cmd, "-") {
		sort.Strings(validSubcommands)
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_subcmd", cmd))
		if sug := suggestSubcommand(cmd); sug != "" {
			fmt.Fprintf(os.Stderr, "%s\n", i18n.T("common.did_you_mean", ui.SHeadDim.Render(sug)))
		}
		fmt.Fprintf(os.Stderr, "%s\n", ui.SDim.Render(i18n.T("common.see_help")))
		return 2
	}

	opts, pass := parseRunFlags(argv)
	return cmdRun(v, pass, opts)
}

func main() {
	restoreConsole := initConsole()
	code := runCLI(os.Args[1:], "")
	restoreConsole()
	os.Exit(code)
}
