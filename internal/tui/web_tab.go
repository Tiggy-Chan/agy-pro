package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

type webSnapshot struct {
	Accounts      []*webagent.WebQuota
	ActiveAccount string
	Strategy      string
	HasProfile    bool
	Gateway       *webagent.ControlStatusPayload
	CDPURL        string
	CDPBrowser    string
	CDPTabs       int
	CDPOnline     bool
	Tasks         []*webagent.DelegateTask
	RecentAudit   []webagent.AuditEntry
}

type webLoadedMsg struct {
	snap   webSnapshot
	manual bool
	err    error
}

type webRollbackMsg struct {
	res *webagent.RollbackResult
	err error
}

type webLoginLaunchedMsg struct {
	addAccount bool
	cdpURL     string
	err        error
}

func loadWebSnapshotCmd(v *vault.Vault, probeQuota bool, manual bool) tea.Cmd {
	stateDir := v.StateDir
	return func() tea.Msg {
		store := webagent.NewStore(stateDir)
		st := store.LoadState()
		hasProfile := store.HasBrowserProfile()
		cdpURL := st.CDPURL
		if cdpURL == "" {
			cdpURL = fmt.Sprintf("http://127.0.0.1:%d", webagent.DefaultCDPPort)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 32*time.Second)
		defer cancel()

		var probeErr error
		if probeQuota {
			if _, err := webagent.ProbeAllWebQuotas(ctx, webagent.QuotaProbeOptions{
				CDPURL: cdpURL,
				Store:  store,
			}); err != nil {
				probeErr = err
			}
		}

		live, _ := webagent.QueryLiveGatewayStatus(ctx, store)
		pCtx, pCancel := context.WithTimeout(ctx, 2*time.Second)
		ver, targets, cErr := webagent.DiscoverCDP(pCtx, cdpURL)
		pCancel()

		st = store.LoadState()
		snap := webSnapshot{
			Accounts:      st.Accounts,
			ActiveAccount: st.ActiveAccount,
			Strategy:      st.Strategy,
			HasProfile:    hasProfile || cErr == nil,
			Gateway:       live,
			CDPURL:        cdpURL,
			CDPOnline:     cErr == nil,
			CDPTabs:       len(targets),
			Tasks:         st.Tasks,
			RecentAudit:   st.Audit,
		}
		if ver != nil {
			snap.CDPBrowser = ver.Browser
		}
		if live != nil && len(live.RecentAudit) > 0 {
			snap.RecentAudit = live.RecentAudit
		}
		return webLoadedMsg{snap: snap, manual: manual, err: probeErr}
	}
}

func launchWebLoginCmd(v *vault.Vault, addAccount bool) tea.Cmd {
	stateDir := v.StateDir
	return func() tea.Msg {
		store := webagent.NewStore(stateDir)
		startURL := webagent.GeminiAppURL
		if addAccount {
			startURL = webagent.GoogleAddSessionURL
		}
		_, _, cdpURL, err := webagent.LaunchIsolatedBrowser(store, webagent.DefaultCDPPort, startURL)
		if err == nil {
			_ = store.UpdateState(func(st *webagent.WebState) { st.CDPURL = cdpURL })
		}
		return webLoginLaunchedMsg{addAccount: addAccount, cdpURL: cdpURL, err: err}
	}
}

func rollbackWebPatchCmd(v *vault.Vault) tea.Cmd {
	stateDir := v.StateDir
	return func() tea.Msg {
		store := webagent.NewStore(stateDir)
		res, err := webagent.RequestGatewayRollback(context.Background(), store, "")
		return webRollbackMsg{res: res, err: err}
	}
}

func (m *model) reloadWebCache() {
	if m.webStore == nil {
		return
	}
	st := m.webStore.LoadState()
	m.webSnap.Accounts = st.Accounts
	m.webSnap.ActiveAccount = st.ActiveAccount
	m.webSnap.Strategy = st.Strategy
	m.webSnap.HasProfile = m.webStore.HasBrowserProfile()
	m.webSnap.Tasks = st.Tasks
	m.webSnap.RecentAudit = st.Audit
	if st.CDPURL != "" {
		m.webSnap.CDPURL = st.CDPURL
	} else {
		m.webSnap.CDPURL = fmt.Sprintf("http://127.0.0.1:%d", webagent.DefaultCDPPort)
	}
	if m.webCursor >= len(m.webSnap.Accounts) && len(m.webSnap.Accounts) > 0 {
		m.webCursor = len(m.webSnap.Accounts) - 1
	}
	if m.webCursor < 0 {
		m.webCursor = 0
	}
}

func renderWebTabPill(active bool, snap webSnapshot) string {
	label := i18n.T("ui.tab.web")
	if len(snap.Accounts) > 0 {
		sum := webagent.SummarizePool(snap.Accounts, float64(time.Now().UnixNano())/1e9)
		label = fmt.Sprintf("%s %d", label, sum.ReadyAccounts)
	}
	if active {
		return ui.BadgeActive.Render(label)
	}
	if len(snap.Accounts) > 0 {
		return ui.SGood.Render(label)
	}
	return ui.SDim.Render(label)
}

func renderWebRightHead(snap webSnapshot) string {
	now := float64(time.Now().UnixNano()) / 1e9
	sum := webagent.SummarizePool(snap.Accounts, now)
	var parts []string
	if sum.TotalAccounts > 0 {
		stStyle := ui.SGoodB
		if sum.ReadyAccounts == 0 {
			stStyle = ui.SRedB
		}
		parts = append(parts, stStyle.Render(fmt.Sprintf("%d/%d ready", sum.ReadyAccounts, sum.TotalAccounts)))
		if snap.Strategy != "" {
			parts = append(parts, ui.SAccent.Render(snap.Strategy))
		}
	}
	if snap.Gateway != nil && snap.Gateway.Gateway != nil {
		parts = append(parts, ui.SGood.Render("GW ●"))
	}
	if snap.CDPOnline {
		parts = append(parts, ui.SGood.Render("CDP ●"))
	} else if snap.HasProfile {
		parts = append(parts, ui.SHeadDim.Render("headless"))
	} else {
		parts = append(parts, ui.SDim.Render("login needed"))
	}
	return strings.Join(parts, ui.SDim.Render(" · "))
}

func (m model) renderWebBody(innerW int) string {
	var b strings.Builder
	now := float64(time.Now().UnixNano()) / 1e9
	sum := webagent.SummarizePool(m.webSnap.Accounts, now)

	// Top KPI summary strip
	kpi := ui.SHeadDim.Render(i18n.T("ui.web.pool_label")) +
		ui.SBold.Render(fmt.Sprintf("%d/%d ready", sum.ReadyAccounts, sum.TotalAccounts))
	if sum.PaidAccounts > 0 {
		kpi += ui.SDim.Render(" · ") + ui.SAccentB.Render(fmt.Sprintf("Pro×%d", sum.PaidAccounts))
	}
	if sum.KnownCount > 0 {
		kpi += ui.SDim.Render(fmt.Sprintf(" · 5h Σ%.0f%% · 7d Σ%.0f%%", sum.H5Sum, sum.D7Sum))
	}
	if m.webLoading {
		kpi += "  " + m.spinner.View()
	} else if sum.OldestAt > 0 {
		kpi += ui.SDim.Render(" · " + vault.FmtAge(sum.OldestAt, now))
	}
	b.WriteString("  " + kpi + "\n")
	b.WriteString(ui.Hairline(innerW) + "\n")

	// Multi-account web pool table
	if len(m.webSnap.Accounts) == 0 {
		if m.webLoading {
			b.WriteString("  " + m.spinner.View() + " " + ui.SHeadDim.Render(i18n.T("ui.toast.web_refreshing")) + "\n")
		} else if !m.webSnap.HasProfile {
			b.WriteString("  " + ui.SAmber.Render(i18n.T("ui.web.signin_needed")) + "\n")
		} else {
			b.WriteString("  " + ui.SDim.Render(i18n.T("ui.web.no_quota")) + "\n")
		}
	} else {
		barW := 8
		if innerW < 88 {
			barW = 5
		}
		var rows [][]string
		for idx, a := range m.webSnap.Accounts {
			if a == nil {
				continue
			}
			isSel := idx == m.webCursor
			isAct := m.webSnap.ActiveAccount != "" && strings.EqualFold(a.Account, m.webSnap.ActiveAccount)
			ptr := " "
			if isSel {
				ptr = ui.SAccentB.Render("❯")
			}
			dot := ui.SDim.Render("○")
			if isAct {
				dot = ui.SGoodB.Render("●")
			}
			slotCell := fmt.Sprintf("%s %s u:%d", ptr, dot, a.AuthUser)

			name := a.Account
			if name == "" {
				name = fmt.Sprintf("slot-%d", a.AuthUser)
			} else {
				name = m.dispEmail(name)
			}
			if isSel {
				name = ui.SAccentB.Render(name)
			} else if isAct {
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
				slotCell,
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

		// Detail strip for selected web account
		if m.webCursor >= 0 && m.webCursor < len(m.webSnap.Accounts) {
			sel := m.webSnap.Accounts[m.webCursor]
			var resets []string
			if sel.H5ResetText != "" {
				resets = append(resets, "5h ↻ "+sel.H5ResetText)
			}
			if sel.D7ResetText != "" {
				resets = append(resets, "7d ↻ "+sel.D7ResetText)
			}
			if len(resets) > 0 {
				b.WriteString("  " + ui.SDim.Render(strings.Join(resets, " · ")) + "\n")
			}
			if sel.LimitBanner != "" {
				b.WriteString("  " + ui.SAmber.Render("! "+ui.Truncate(sel.LimitBanner, innerW-6)) + "\n")
			}
		}
	}

	b.WriteString(ui.Hairline(innerW) + "\n")

	// Compact Bridge / Gateway status + latest tasks
	if m.webSnap.Gateway != nil && m.webSnap.Gateway.Gateway != nil {
		gw := m.webSnap.Gateway.Gateway
		ep := gw.PublicMCPURL
		if ep == "" {
			ep = gw.LocalMCPURL
		}
		b.WriteString(fmt.Sprintf("  %s %s  %s\n",
			ui.SHeadDim.Render("DevMode  "), ui.SGoodB.Render("● LIVE"), ui.SAccent.Render(ui.Truncate(ep, innerW-22))))
	} else {
		b.WriteString("  " + ui.SHeadDim.Render("Bridge   ") + ui.SGood.Render(i18n.T("ui.web.bridge_ready")) + "\n")
	}

	if len(m.webSnap.Tasks) == 0 {
		b.WriteString("  " + ui.SDim.Render(i18n.T("ui.web.tasks_empty")) + "\n")
		return b.String()
	}

	b.WriteString(ui.Hairline(innerW) + "\n")
	var tRows [][]string
	for i := len(m.webSnap.Tasks) - 1; i >= 0 && len(tRows) < 4; i-- {
		t := m.webSnap.Tasks[i]
		if t == nil {
			continue
		}
		stTxt := string(t.Status)
		switch t.Status {
		case webagent.TaskCompleted:
			stTxt = ui.SGood.Render(stTxt)
		case webagent.TaskRunning:
			stTxt = ui.SAccentB.Render(stTxt)
		case webagent.TaskNeedsHuman:
			stTxt = ui.SAmberB.Render(stTxt)
		default:
			stTxt = ui.SRed.Render(stTxt)
		}
		acct := t.Account
		if acct != "" {
			acct = shortAccountLabel(acct, m.maskEmails)
		} else {
			acct = fmt.Sprintf("u:%d", t.AuthUser)
		}
		badge := webagent.FormatTaskArtifactBadges(t)
		tRows = append(tRows, []string{
			ui.SAccent.Render(t.ID),
			acct,
			stTxt,
			ui.SDim.Render(ui.Truncate(badge, 12)),
			ui.Truncate(t.Prompt, max(18, innerW-58)),
		})
	}
	tHeaders := []string{"TASK", "ACCT", "STATUS", "OUTPUT", "BRIEF"}
	tAligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft}
	b.WriteString(ui.RenderTable(tHeaders, tRows, tAligns, innerW, 1))
	// Surface the latest saved artifact path or continuation URL right below the table.
	for i := len(m.webSnap.Tasks) - 1; i >= 0; i-- {
		t := m.webSnap.Tasks[i]
		if t == nil {
			continue
		}
		var detail string
		switch {
		case len(t.SavedVideos) > 0:
			detail = "video: " + t.SavedVideos[0]
		case len(t.SavedAudio) > 0:
			detail = "audio: " + t.SavedAudio[0]
		case len(t.SavedImages) > 0:
			detail = "image: " + t.SavedImages[0]
		case t.SavedTo != "":
			detail = "saved: " + t.SavedTo
		case t.CanvasTitle != "":
			detail = "canvas: " + t.CanvasTitle
		case t.PageURL != "":
			detail = "chat: " + t.PageURL
		}
		if detail != "" {
			b.WriteString(fmt.Sprintf("  %s %s %s\n",
				ui.SDim.Render("↳"),
				ui.SAccent.Render(t.ID),
				ui.SDim.Render(ui.Truncate(detail, max(24, innerW-20)))))
			break
		}
	}
	return b.String()
}
