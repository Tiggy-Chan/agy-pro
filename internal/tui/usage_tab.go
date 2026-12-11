package tui

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/usage"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

var usageRangeOrder = []usage.RangeKind{
	usage.RangeToday,
	usage.Range7Days,
	usage.Range30Days,
	usage.RangeMonth,
	usage.RangeAll,
}

func stepUsageRange(cur usage.RangeKind, delta int) usage.RangeKind {
	idx := 0
	for i, rk := range usageRangeOrder {
		if rk == cur {
			idx = i
			break
		}
	}
	n := len(usageRangeOrder)
	idx = (idx + delta%n + n) % n
	return usageRangeOrder[idx]
}

type usageLoadedMsg struct {
	rep       usage.Report
	accounts  []usage.AccountDispatchRow
	autoTried bool
	manual    bool
}

func scanUsageCmd(v *vault.Vault, cliSc, deskSc *usage.Scanner, rk usage.RangeKind, autoTried, forceRescan bool) tea.Cmd {
	return func() tea.Msg {
		if forceRescan {
			if cliSc != nil {
				cliSc.ClearCache()
			}
			if deskSc != nil {
				deskSc.ClearCache()
			}
		}
		now := time.Now()
		rep := cliSc.Scan(rk, now)
		if deskSc != nil {
			if _, err := os.Stat(usage.DesktopConversationsDir()); err == nil {
				deskRep := deskSc.Scan(rk, now)
				rep = usage.MergeReports(rk, rep, deskRep)
			}
		}
		var accts []usage.AccountDispatchRow
		if v != nil {
			accts = usage.ScanAccountDispatch(v.StateDir, v.LogsDir, usage.Window{Kind: rk}, now)
		}
		return usageLoadedMsg{rep: rep, accounts: accts, autoTried: autoTried, manual: forceRescan}
	}
}

func (m model) renderUsageBody(innerW int) string {
	if m.usageLoading && m.usageReport == nil {
		return "\n  " + m.spinner.View() + " " + ui.SHeadDim.Render(i18n.T("usage.loading")) + "\n"
	}
	rep := m.usageReport
	if rep == nil || rep.Total.Calls == 0 {
		return "\n" + ui.SAmber.Render(i18n.T("usage.empty", m.usageRange.Label())) + "\n"
	}

	var b strings.Builder

	// ---- KPI Summary Strip ----
	tot := rep.Total
	kpi1 := ui.SHeadDim.Render(i18n.T("usage.kpi.total")) + ui.SBold.Render(usage.FmtTokens(tot.TotalTokens())) +
		ui.SDim.Render(i18n.T("usage.kpi.tokens_calls")) + ui.SAccentB.Render(fmt.Sprintf("%d", tot.Calls)) + ui.SDim.Render(i18n.T("usage.kpi.calls_unit")) +
		ui.SBold.Render(fmt.Sprintf("%d", rep.ActiveConvs)) + ui.SDim.Render(i18n.T("usage.kpi.convs_unit"))
	if m.usageLoading {
		kpi1 += "  " + m.spinner.View()
	} else {
		kpi1 += ui.SDim.Render(fmt.Sprintf("  (%dms)", rep.ElapsedMs))
	}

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

	b.WriteString("  " + kpi1 + "\n")
	b.WriteString("  " + kpi2 + "\n")
	b.WriteString("  " + kpiCost + "\n")
	if spark, peakTok, peakDate := usage.RenderSparkline(rep.Daily); peakTok > 0 && len(rep.Daily) > 0 {
		span := rep.Daily[0].Date + ".." + rep.Daily[len(rep.Daily)-1].Date
		trendLine := ui.SHeadDim.Render(i18n.T("usage.trend", len(rep.Daily))) +
			ui.SAccentB.Render(spark) + "  " +
			ui.SDim.Render(fmt.Sprintf("%s · peak %s (%s)", span, usage.FmtTokens(peakTok), peakDate))
		b.WriteString("  " + trendLine + "\n")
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
			missStyle.Render(fmt.Sprintf("miss %d", rep.Health.CacheMissCalls))
		if rep.Health.MediaHighCtxCalls > 0 {
			healthLine += ui.SDim.Render(" · ") + ui.SAmberB.Render(fmt.Sprintf("media≥180k %dt (%dc)", rep.Health.MediaHighCtxCalls, rep.Health.MediaHighCtxConvs))
		}
		b.WriteString("  " + healthLine + "\n")
	}
	b.WriteString(ui.Hairline(innerW) + "\n")

	// ---- By Model Table (up to 6 rows; roll up tail into "other (+N)" so sums always equal KPI total) ----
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
		b.WriteString(ui.RenderTable(
			[]string{"MODEL", "CALLS", "TOTAL", "EST.USD", "SHARE"},
			mRows,
			[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
			innerW, 0,
		))
	} else {
		b.WriteString(ui.RenderTable(
			[]string{"MODEL", "CALLS", "TOTAL", "INPUT", "CACHE", "HIT%", "OUTPUT", "EST.USD", "SHARE"},
			mRows,
			[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
			innerW, 0,
		))
	}
	b.WriteByte('\n')

	// ---- Bottom Table: Top Sessions (0) / By Workspace (1) / By Account (2) via `v` ----
	if m.usageViewMode == 2 {
		b.WriteString(ui.Hairline(innerW) + "\n")
		if len(m.usageAccounts) == 0 {
			b.WriteString("  " + ui.SDim.Render(i18n.T("usage.cli.no_account_dispatch")) + "\n")
		} else {
			maxA := 5
			if len(m.usageAccounts) < maxA {
				maxA = len(m.usageAccounts)
			}
			var aRows [][]string
			for i := 0; i < maxA; i++ {
				a := m.usageAccounts[i]
				aRows = append(aRows, []string{
					ui.SBold.Render(m.dispEmail(a.Email)),
					ui.SBold.Render(fmt.Sprintf("%d", a.TotalCalls)),
					ui.SGood.Render(fmt.Sprintf("%.1f%%", a.SharePct)),
					ui.SDim.Render(fmt.Sprintf("%d", a.GeminiCalls)),
					ui.SDim.Render(fmt.Sprintf("%d", a.ClaudeCalls)),
					ui.SAmber.Render(fmt.Sprintf("%d", a.FailoversOut)),
				})
			}
			b.WriteString(ui.RenderTable(
				[]string{"ACCOUNT (SEAMLESS)", "CALLS", "SHARE", "GEMINI", "CLAUDE", "SWAPS"},
				aRows,
				[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight},
				innerW, 0,
			))
		}
	} else if m.usageViewMode == 1 && len(rep.ByWorkspace) > 0 {
		b.WriteString(ui.Hairline(innerW) + "\n")
		maxW := 5
		if len(rep.ByWorkspace) < maxW {
			maxW = len(rep.ByWorkspace)
		}
		wsMaxW := innerW - 48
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
		b.WriteString(ui.RenderTable(
			[]string{"WORKSPACE", "SESS", "CALLS", "TOTAL", "HIT%", "EST.USD"},
			wRows,
			[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight},
			innerW, 0,
		))
	} else if len(rep.BySession) > 0 {
		b.WriteString(ui.Hairline(innerW) + "\n")
		maxSess := 5
		if len(rep.BySession) < maxSess {
			maxSess = len(rep.BySession)
		}
		titleMaxW := innerW - 44
		if titleMaxW < 18 {
			titleMaxW = 18
		}
		var sRows [][]string
		for i := 0; i < maxSess; i++ {
			sr := rep.BySession[i]
			isSel := i == m.usageCursor
			ptr := " "
			if isSel {
				ptr = ui.SAccentB.Render("❯")
			}
			title := ui.Truncate(sr.Title, titleMaxW)
			if isSel {
				title = ui.SAccentB.Render(title)
			}
			sRows = append(sRows, []string{
				ptr,
				title,
				ui.SDim.Render(i18n.T("usage.calls_short", sr.Stats.Calls)),
				ui.SBold.Render(usage.FmtTokens(sr.Stats.TotalTokens())),
				ui.SGood.Render(fmt.Sprintf("%.0f%%", sr.Stats.CacheHitPct())),
				ui.SGood.Render(usage.FmtUSD(sr.Stats.CostUSD)),
			})
		}
		b.WriteString(ui.RenderTable(
			[]string{"", "TOP SESSIONS", "CALLS", "TOTAL", "HIT%", "EST.USD"},
			sRows,
			[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight},
			innerW, 1,
		))
	}

	_ = lipgloss.Width("")
	return b.String()
}
