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
)

type usageLoadedMsg struct {
	rep       usage.Report
	autoTried bool
	manual    bool
}

func scanUsageCmd(cliSc, deskSc *usage.Scanner, rk usage.RangeKind, autoTried, forceRescan bool) tea.Cmd {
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
		return usageLoadedMsg{rep: rep, autoTried: autoTried, manual: forceRescan}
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

	b.WriteString("  " + kpi1 + "\n")
	b.WriteString("  " + kpi2 + "\n")
	if spark, peakTok, peakDate := usage.RenderSparkline(rep.Daily); peakTok > 0 && len(rep.Daily) > 0 {
		span := rep.Daily[0].Date + ".." + rep.Daily[len(rep.Daily)-1].Date
		trendLine := ui.SHeadDim.Render(i18n.T("usage.trend", len(rep.Daily))) +
			ui.SAccentB.Render(spark) + "  " +
			ui.SDim.Render(fmt.Sprintf("%s · peak %s (%s)", span, usage.FmtTokens(peakTok), peakDate))
		b.WriteString("  " + trendLine + "\n")
	}
	b.WriteString(ui.Hairline(innerW) + "\n")

	// ---- By Model Table (up to 6 rows; roll up tail into "other (+N)" so sums always equal KPI total) ----
	displayModels := usage.RollupModels(rep.ByModel, 6, func(n int) string {
		return i18n.T("usage.other_models", n)
	})
	compact := innerW < 88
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
		shareCell := ui.RenderShareBar(share, barW)
		if compact {
			mRows = append(mRows, []string{nameCell, callsCell, totCell, outCell, shareCell})
		} else {
			mRows = append(mRows, []string{nameCell, callsCell, totCell, inCell, crCell, hitCell, outCell, shareCell})
		}
	}
	if compact {
		b.WriteString(ui.RenderTable(
			[]string{"MODEL", "CALLS", "TOTAL", "OUTPUT", "SHARE"},
			mRows,
			[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
			innerW, 0,
		))
	} else {
		b.WriteString(ui.RenderTable(
			[]string{"MODEL", "CALLS", "TOTAL", "INPUT", "CACHE", "HIT%", "OUTPUT", "SHARE"},
			mRows,
			[]ui.Align{ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
			innerW, 0,
		))
	}
	b.WriteByte('\n')

	// ---- Bottom Table: Top Sessions (default) or By Workspace (`v` toggle) ----
	if m.usageByWorkspace && len(rep.ByWorkspace) > 0 {
		b.WriteString(ui.Hairline(innerW) + "\n")
		maxW := 5
		if len(rep.ByWorkspace) < maxW {
			maxW = len(rep.ByWorkspace)
		}
		wsMaxW := innerW - 44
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
				ui.SDim.Render(usage.FmtTokens(wr.Stats.Output)),
			})
		}
		b.WriteString(ui.RenderTable(
			[]string{"WORKSPACE", "SESS", "CALLS", "TOTAL", "HIT%", "OUTPUT"},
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
		titleMaxW := innerW - 40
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
				ui.SDim.Render(usage.FmtTokens(sr.Stats.Output)),
			})
		}
		b.WriteString(ui.RenderTable(
			[]string{"", "TOP SESSIONS", "CALLS", "TOTAL", "HIT%", "OUTPUT"},
			sRows,
			[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignRight},
			innerW, 1,
		))
	}

	_ = lipgloss.Width("")
	return b.String()
}
