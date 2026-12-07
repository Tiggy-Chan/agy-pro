package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Tiggy-Chan/agy-pro/internal/colab"
	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

type colabLoadedMsg struct {
	statuses map[string]*colab.AccountStatus
	manual   bool
}

type colabStoppedMsg struct {
	target  string // email or "*" for all
	stopped int
	burn    float64
	err     error
}

func refreshColabCmd(v *vault.Vault, agyBin string, order []string, manual bool) tea.Cmd {
	emails := append([]string(nil), order...)
	return func() tea.Msg {
		client := colab.NewClient()
		store := colab.NewStore(v.StateDir)
		tokProv := colab.NewVaultTokenProvider(v, agyBin)
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		res := client.ProbeAll(ctx, emails, tokProv.Token, store, colab.DefaultProbeMaxWorkers, nil)
		return colabLoadedMsg{statuses: res, manual: manual}
	}
}

func stopColabCmd(v *vault.Vault, agyBin string, targets []string, label string) tea.Cmd {
	list := append([]string(nil), targets...)
	return func() tea.Msg {
		client := colab.NewClient()
		store := colab.NewStore(v.StateDir)
		tokProv := colab.NewVaultTokenProvider(v, agyBin)
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()

		var mu sync.Mutex
		totalStopped := 0
		totalBurn := 0.0
		var firstErr error
		sem := make(chan struct{}, colab.DefaultProbeMaxWorkers)
		var wg sync.WaitGroup
		for _, email := range list {
			wg.Add(1)
			go func(e string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				n, after, err := client.StopAllForAccount(ctx, e, tokProv.Token, store)
				mu.Lock()
				defer mu.Unlock()
				if err != nil && firstErr == nil {
					firstErr = err
				}
				totalStopped += n
				if after != nil {
					totalBurn += after.BurnRate()
				}
			}(email)
		}
		wg.Wait()
		return colabStoppedMsg{target: label, stopped: totalStopped, burn: totalBurn, err: firstErr}
	}
}

func (m *model) reloadColabCache() {
	if m.colabStore == nil {
		return
	}
	ps := m.colabStore.LoadState()
	if m.colabStatuses == nil {
		m.colabStatuses = map[string]*colab.AccountStatus{}
	}
	for k, v := range ps.Snapshots {
		if v != nil {
			cp := *v
			m.colabStatuses[k] = &cp
		}
	}
	if m.colabCursor >= len(m.order) && len(m.order) > 0 {
		m.colabCursor = len(m.order) - 1
	}
	if m.colabCursor < 0 {
		m.colabCursor = 0
	}
}

func (m model) colabTotals() (totalCU float64, totalBurn float64, activeVMs int, proAccounts int) {
	for _, e := range m.order {
		st := m.colabStatuses[e]
		if st == nil || st.CCU == nil {
			continue
		}
		totalCU += st.CCU.CurrentBalance
		totalBurn += st.BurnRate()
		activeVMs += st.ActiveCount()
		if st.CCU.CurrentBalance > 0.01 || st.CCU.HasPremiumGPU() {
			proAccounts++
		}
	}
	return
}

func (m model) renderColabBody(innerW int) string {
	if len(m.order) == 0 {
		return "\n" + ui.SAmber.Render(i18n.T("ui.pool_empty_hint")) + "\n\n"
	}
	if m.colabLoading && len(m.colabStatuses) == 0 {
		return "\n  " + m.spinner.View() + " " + ui.SHeadDim.Render(i18n.T("ui.colab.loading")) + "\n"
	}

	var b strings.Builder
	totalCU, totalBurn, activeVMs, proAccounts := m.colabTotals()

	kpi := ui.SHeadDim.Render(i18n.T("ui.colab.kpi_total")) + ui.SBold.Render(fmt.Sprintf("%.2f CU", totalCU)) +
		ui.SDim.Render("  ·  ") + ui.SHeadDim.Render(i18n.T("ui.colab.kpi_pro")) + ui.SBold.Render(fmt.Sprintf("%d/%d", proAccounts, len(m.order))) +
		ui.SDim.Render("  ·  ")
	if activeVMs > 0 || totalBurn > 0.001 {
		kpi += ui.SRedB.Render(fmt.Sprintf("● %d VM · %.2f CU/h", activeVMs, totalBurn))
	} else {
		kpi += ui.SGood.Render(i18n.T("colab.status.idle_zero_burn"))
	}
	if m.colabLoading {
		kpi += "  " + m.spinner.View()
	}
	b.WriteString("  " + kpi + "\n")

	if activeVMs > 0 || totalBurn > 0.001 {
		b.WriteString("  " + ui.SAmberB.Render("! "+i18n.T("ui.colab.burn_warning", activeVMs, totalBurn)) + "\n")
	}
	b.WriteString(ui.Hairline(innerW) + "\n")

	compact := innerW < 88
	var rows [][]string
	for idx, e := range m.order {
		st := m.colabStatuses[e]
		isSel := idx == m.colabCursor
		ptr := " "
		if isSel {
			ptr = ui.SAccentB.Render("❯")
		}
		dot := ui.SDim.Render("○")
		if e == m.state.Active {
			dot = ui.SGoodB.Render("●")
		}
		idxCell := fmt.Sprintf("%s %s", ptr, dot)

		shown := m.dispEmail(e)
		emCell := shown
		if isSel {
			emCell = ui.SAccentB.Render(shown)
		} else if e == m.state.Active {
			emCell = ui.SBold.Render(shown)
		}

		var cuCell, burnCell, vmCell, gpuCell, expCell string
		if st == nil {
			cuCell, burnCell, vmCell, gpuCell, expCell = ui.SDim.Render("-"), ui.SDim.Render("-"), ui.SDim.Render("-"), ui.SDim.Render("-"), ui.SDim.Render("-")
		} else if st.Error != "" && st.CCU == nil {
			cuCell = ui.SAmber.Render("! err")
			burnCell = ui.SDim.Render("-")
			vmCell = ui.SDim.Render("-")
			gpuCell = ui.SDim.Render(ui.Truncate(st.Error, 20))
			expCell = ui.SDim.Render("-")
		} else if st.CCU != nil {
			if st.CCU.CurrentBalance >= 10 {
				cuCell = ui.SGoodB.Render(fmt.Sprintf("%.2f", st.CCU.CurrentBalance))
			} else if st.CCU.CurrentBalance > 0.01 {
				cuCell = ui.SAmberB.Render(fmt.Sprintf("%.2f", st.CCU.CurrentBalance))
			} else {
				cuCell = ui.SDim.Render("0.00")
			}
			if st.BurnRate() > 0.001 {
				burnCell = ui.SRedB.Render(fmt.Sprintf("%.2f/h", st.BurnRate()))
			} else {
				burnCell = ui.SDim.Render("0.00/h")
			}
			if st.ActiveCount() > 0 {
				vmCell = ui.SAmberB.Render(fmt.Sprintf("● %d", st.ActiveCount()))
			} else {
				vmCell = ui.SDim.Render("0")
			}
			gpus := colab.FormatEligibleGPUs(st.CCU)
			if st.CCU.HasPremiumGPU() {
				gpuCell = ui.SHeadDim.Render(gpus)
			} else {
				gpuCell = ui.SDim.Render(gpus)
			}
			if st.Expiry != nil {
				s := fmt.Sprintf("%.1f CU / %dd", st.Expiry.Units, st.Expiry.DaysUntilExpiry)
				if st.Expiry.DaysUntilExpiry <= 14 {
					expCell = ui.SAmber.Render(s)
				} else {
					expCell = ui.SDim.Render(s)
				}
			} else {
				expCell = ui.SDim.Render("-")
			}
		}

		if compact {
			rows = append(rows, []string{idxCell, emCell, cuCell, burnCell, vmCell, gpuCell})
		} else {
			rows = append(rows, []string{idxCell, emCell, cuCell, burnCell, vmCell, gpuCell, expCell})
		}
	}

	if compact {
		b.WriteString(ui.RenderTable(
			[]string{"", "ACCOUNT", "CU", "BURN", "VM", "GPUS"},
			rows,
			[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft},
			innerW, 1,
		))
	} else {
		b.WriteString(ui.RenderTable(
			[]string{"", "ACCOUNT", "CU", "BURN", "VM", "ELIGIBLE GPUS", "90D EXPIRY"},
			rows,
			[]ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight, ui.AlignLeft, ui.AlignRight},
			innerW, 1,
		))
	}
	b.WriteByte('\n')

	// ---- Selected Account Colab Detail Strip ----
	curIdx := m.colabCursor
	if curIdx >= len(m.order) {
		curIdx = len(m.order) - 1
	}
	if curIdx < 0 {
		curIdx = 0
	}
	selEmail := m.order[curIdx]
	selSt := m.colabStatuses[selEmail]
	b.WriteString(ui.Hairline(innerW) + "\n")

	var detail1, detail2 string
	if selSt != nil && len(selSt.Assignments) > 0 {
		parts := make([]string, 0, len(selSt.Assignments))
		for _, a := range selSt.Assignments {
			parts = append(parts, fmt.Sprintf("%s (%s · %s)", colab.HardwareLabel(a.Accelerator), a.MachineShape.DisplayLabel(), a.Endpoint))
		}
		detail1 = ui.SAmberB.Render(i18n.T("ui.colab.detail_vms")) + ui.SBold.Render(ui.Truncate(strings.Join(parts, " · "), innerW-12))
	} else {
		detail1 = ui.SHeadDim.Render(i18n.T("ui.colab.detail_vms")) + ui.SDim.Render(i18n.T("ui.colab.detail_none"))
	}

	if selSt != nil && selSt.Expiry != nil {
		detail2 = ui.SHeadDim.Render(i18n.T("ui.colab.detail_expiry")) +
			ui.SDim.Render(i18n.T("ui.colab.detail_expiry_val", selSt.Expiry.Units, selSt.Expiry.ExpiresAt, selSt.Expiry.DaysUntilExpiry))
	} else {
		detail2 = ui.SHeadDim.Render(i18n.T("ui.colab.detail_cmd")) +
			ui.SDim.Render(fmt.Sprintf("agy-pro colab run --account %s --gpu L4 script.py", m.dispEmail(selEmail)))
	}
	b.WriteString(detail1 + "\n" + detail2)
	return strings.TrimRight(b.String(), "\n")
}

func renderColabTabPill(active bool, activeVMs int) string {
	lbl := i18n.T("ui.tab.colab")
	if activeVMs > 0 {
		lbl = fmt.Sprintf("%s ●%d", lbl, activeVMs)
	}
	if active {
		if activeVMs > 0 {
			return ui.BadgeFull.Render(lbl)
		}
		return ui.BadgeActive.Render(lbl)
	}
	if activeVMs > 0 {
		return ui.SAmberB.Render(lbl)
	}
	return ui.SDim.Render(lbl)
}

func renderColabRightHead(totalCU, totalBurn float64, activeVMs int) string {
	if activeVMs > 0 || totalBurn > 0.001 {
		return ui.BadgeFull.Render(fmt.Sprintf("● %d VM · %.2f/h", activeVMs, totalBurn))
	}
	return ui.SGoodB.Render(fmt.Sprintf("%.2f CU", totalCU))
}

var _ = lipgloss.Width
