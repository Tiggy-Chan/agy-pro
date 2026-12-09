package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// AccountPickResult captures the outcome of the interactive `agy-pro next` account selector.
type AccountPickResult struct {
	Selected bool
	Email    string
}

type acctPickerRefreshMsg struct {
	results map[string]*vault.Quota
}

type accountPickerModel struct {
	vault       *vault.Vault
	agyBin      string
	reservePct  float64
	launchMode  bool
	accounts    map[string]*vault.Account
	state       *vault.State
	order       []string
	recommended string
	cursor      int
	offset      int
	width       int
	height      int
	maskEmails  bool
	refreshing  bool
	spinner     spinner.Model
	toast       string
	result      AccountPickResult
}

func newAccountPickerModel(v *vault.Vault, agyBin string, reservePct float64, launchMode bool) accountPickerModel {
	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = ui.SAccent

	m := accountPickerModel{
		vault:      v,
		agyBin:     agyBin,
		reservePct: reservePct,
		launchMode: launchMode,
		width:      ui.TerminalColumns(100),
		height:     26,
		maskEmails: ui.MaskEnabled(),
		spinner:    sp,
	}
	m.reload(true)
	return m
}

func (m *accountPickerModel) reload(selectRecommended bool) {
	m.accounts = m.vault.ListAccounts()
	m.state = m.vault.LoadState()
	m.order = m.vault.OrderedEmails(m.accounts, m.state)

	now := float64(time.Now().UnixNano()) / 1e9
	quotas := quota.Effective(m.state, now)
	stCopy := *m.state
	picked, _ := router.Pick(m.order, &stCopy, quotas, true, m.reservePct, now)
	m.recommended = picked

	if selectRecommended && picked != "" {
		for i, e := range m.order {
			if e == picked {
				m.cursor = i
				break
			}
		}
	}
	if m.cursor >= len(m.order) {
		m.cursor = len(m.order) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.clampOffset()
}

func (m *accountPickerModel) pageRows() int {
	rows := m.height - 15
	if rows < 5 {
		rows = 5
	}
	if rows > 14 {
		rows = 14
	}
	return rows
}

func (m *accountPickerModel) clampOffset() {
	page := m.pageRows()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+page {
		m.offset = m.cursor - page + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m accountPickerModel) Init() tea.Cmd { return nil }

func (m accountPickerModel) refreshAllCmd() tea.Cmd {
	targets := make([]*vault.Account, 0, len(m.order))
	for _, e := range m.order {
		if a := m.accounts[e]; a != nil {
			targets = append(targets, a)
		}
	}
	agyBin := m.agyBin
	return func() tea.Msg {
		res := quota.RefreshAll(targets, agyBin, quota.DefaultProbeMaxWorkers, 35*time.Second, nil)
		return acctPickerRefreshMsg{results: res}
	}
}

func (m accountPickerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.clampOffset()
		return m, nil

	case spinner.TickMsg:
		if m.refreshing {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
		return m, nil

	case acctPickerRefreshMsg:
		m.refreshing = false
		_ = m.vault.UpdateState(func(s *vault.State) {
			for e, q := range msg.results {
				if q == nil {
					continue
				}
				if q.Error != "" && q.H5Used == nil && q.D7Used == nil && q.C5Used == nil && q.C7Used == nil && s.Quotas[e] != nil {
					cp := *s.Quotas[e]
					cp.Error = q.Error
					s.Quotas[e] = &cp
				} else {
					s.Quotas[e] = q
				}
				router.ReconcileCooldownWithQuota(s, e, q)
			}
		})
		m.reload(false)
		m.toast = i18n.T("ui.toast.refreshed")
		return m, nil

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC, tea.KeyEsc:
			m.result = AccountPickResult{}
			return m, tea.Quit

		case tea.KeyUp, tea.KeyCtrlP:
			if m.cursor > 0 {
				m.cursor--
				m.clampOffset()
			}
			return m, nil

		case tea.KeyDown, tea.KeyCtrlJ:
			if m.cursor < len(m.order)-1 {
				m.cursor++
				m.clampOffset()
			}
			return m, nil

		case tea.KeyPgUp:
			m.cursor -= m.pageRows()
			if m.cursor < 0 {
				m.cursor = 0
			}
			m.clampOffset()
			return m, nil

		case tea.KeyPgDown:
			m.cursor += m.pageRows()
			if m.cursor >= len(m.order) {
				m.cursor = len(m.order) - 1
			}
			if m.cursor < 0 {
				m.cursor = 0
			}
			m.clampOffset()
			return m, nil

		case tea.KeyEnter:
			if len(m.order) > 0 {
				m.result = AccountPickResult{
					Selected: true,
					Email:    m.order[m.cursor],
				}
				return m, tea.Quit
			}
			return m, nil

		case tea.KeyRunes:
			switch string(msg.Runes) {
			case "q":
				m.result = AccountPickResult{}
				return m, tea.Quit
			case "k":
				if m.cursor > 0 {
					m.cursor--
					m.clampOffset()
				}
				return m, nil
			case "j":
				if m.cursor < len(m.order)-1 {
					m.cursor++
					m.clampOffset()
				}
				return m, nil
			case "m":
				m.maskEmails = !m.maskEmails
				return m, nil
			case "r":
				if !m.refreshing && len(m.order) > 0 {
					m.refreshing = true
					m.toast = ""
					return m, tea.Batch(m.spinner.Tick, m.refreshAllCmd())
				}
				return m, nil
			}
		}
	}
	return m, nil
}

func (m accountPickerModel) View() string {
	cardW := m.width - 2
	if cardW > 112 {
		cardW = 112
	}
	if cardW < 64 {
		cardW = 64
	}
	innerW := cardW - 6

	now := float64(time.Now().UnixNano()) / 1e9
	router.PruneExpiredCooldowns(m.state, now)
	quotas := quota.Effective(m.state, now)
	dp := router.SummarizeDualPool(m.order, m.state, quotas, now)

	leftHead := ui.Brand("agy-pro") + " " + ui.BadgeActive.Render("next") + "  " +
		ui.SAccent.Render(vault.EffectiveStrategy(m.state)) +
		ui.SDim.Render(fmt.Sprintf(" · reserve %.0f%%", m.reservePct))
	if m.refreshing {
		leftHead += "  " + m.spinner.View() + " " + ui.SDim.Render(i18n.T("next.picker.refreshing"))
	}
	rightHead := ui.SGoodB.Render(fmt.Sprintf("G %d/%d", dp.GeminiReady, dp.TotalAccounts)) +
		ui.SDim.Render(" · ") +
		ui.SGoodB.Render(fmt.Sprintf("C %d/%d", dp.ClaudeReady, dp.TotalAccounts))
	headLine := leftHead
	if gap := innerW - lipgloss.Width(leftHead) - lipgloss.Width(rightHead); gap > 1 {
		headLine += strings.Repeat(" ", gap) + rightHead
	} else {
		headLine += "  " + rightHead
	}

	var body strings.Builder
	body.WriteString(headLine + "\n")
	body.WriteString(ui.Hairline(innerW) + "\n")

	if len(m.order) == 0 {
		body.WriteString("\n" + ui.SAmber.Render(i18n.T("doctor.pool_empty")) + "\n\n")
	} else {
		page := m.pageRows()
		end := m.offset + page
		if end > len(m.order) {
			end = len(m.order)
		}
		compact := innerW < 84
		barW := 8
		if compact {
			barW = 6
		}
		var rows [][]string
		for i := m.offset; i < end; i++ {
			e := m.order[i]
			isSel := i == m.cursor
			isActive := e == m.state.Active
			isRec := e == m.recommended

			ptr := " "
			if isSel {
				ptr = ui.SAccentB.Render("❯")
			}
			dot := ui.SDim.Render("○")
			if isActive {
				dot = ui.SGoodB.Render("●")
			}
			lead := ptr + " " + dot

			shown := ui.DisplayEmail(e, m.maskEmails)
			emailCell := shown
			if isSel {
				emailCell = ui.SAccentB.Render(shown)
			} else if isActive {
				emailCell = ui.SBold.Render(shown)
			}

			q := quotas[e]
			gOK, _ := router.AccountAvailabilityForPool(e, router.PoolGemini, m.state, quotas, now)
			cOK, _ := router.AccountAvailabilityForPool(e, router.PoolClaude, m.state, quotas, now)
			gKind := router.PoolStatusKind(e, router.PoolGemini, m.state, quotas, now)

			g5Cell := ui.RenderBar(nil, barW)
			g7Cell := ui.RenderBar(nil, barW)
			claudeCell := ui.SDim.Render("-/-")
			if q != nil {
				g5Cell = ui.RenderBar(q.H5Used, barW)
				g7Cell = ui.RenderBar(q.D7Used, barW)
				claudeCell = ui.RenderCompactPct(q.C5Used) + ui.SDim.Render("/") + ui.RenderCompactPct(q.C7Used)
			}

			badge := renderStatusBadge(isActive, gOK, gKind, q, m.reservePct, false)
			if isRec {
				badge += " " + ui.SGoodB.Render("★")
			} else if !gOK && cOK {
				badge += " " + ui.SGood.Render("C✓")
			}

			if compact {
				rows = append(rows, []string{lead, emailCell, g5Cell, g7Cell, badge})
			} else {
				rows = append(rows, []string{lead, emailCell, g5Cell, g7Cell, claudeCell, badge})
			}
		}

		headers := []string{"", "ACCOUNT", "GEMINI 5H", "GEMINI 7D", "CLAUDE", "STATUS"}
		aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignLeft}
		if compact {
			headers = []string{"", "ACCOUNT", "GEMINI 5H", "GEMINI 7D", "STATUS"}
			aligns = []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft}
		}
		body.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 2))
		body.WriteByte('\n')

		// Selected account detail strip
		selEmail := m.order[m.cursor]
		q := quotas[selEmail]
		body.WriteString(ui.Hairline(innerW) + "\n")
		var remParts []string
		if q != nil {
			if q.H5Rem != nil {
				remParts = append(remParts, fmt.Sprintf("G5h %s %.0f%%", i18n.T("next.picker.rem"), *q.H5Rem))
			}
			if q.D7Rem != nil {
				remParts = append(remParts, fmt.Sprintf("G7d %s %.0f%%", i18n.T("next.picker.rem"), *q.D7Rem))
			}
			if q.C5Rem != nil || q.C7Rem != nil {
				c5, c7 := "-", "-"
				if q.C5Rem != nil {
					c5 = fmt.Sprintf("%.0f%%", *q.C5Rem)
				}
				if q.C7Rem != nil {
					c7 = fmt.Sprintf("%.0f%%", *q.C7Rem)
				}
				remParts = append(remParts, fmt.Sprintf("Claude %s/%s", c5, c7))
			}
		}
		detailLine := ui.SHeadDim.Render(i18n.T("next.picker.selected")) + " " + ui.SBold.Render(ui.DisplayEmail(selEmail, m.maskEmails))
		if len(remParts) > 0 {
			detailLine += "  " + ui.SDim.Render(strings.Join(remParts, " · "))
		}
		body.WriteString(detailLine + "\n")

		gOK, _ := router.AccountAvailabilityForPool(selEmail, router.PoolGemini, m.state, quotas, now)
		if gOK && m.reservePct > 0 && !router.AboveReserve(q, m.reservePct) {
			body.WriteString(ui.SAmber.Render(i18n.T("next.picker.low_hint", m.reservePct)) + "\n")
		} else if selEmail == m.recommended {
			body.WriteString(ui.SGood.Render(i18n.T("next.picker.rec_hint")) + "\n")
		} else if m.toast != "" {
			body.WriteString(ui.SGood.Render(m.toast) + "\n")
		} else {
			body.WriteString(ui.SDim.Render(i18n.T("next.picker.tip")) + "\n")
		}
	}

	card := ui.RenderCard(body.String(), cardW, ui.ColorRule)
	enterLabel := i18n.T("next.picker.key.switch")
	if m.launchMode {
		enterLabel = i18n.T("next.picker.key.launch")
	}
	keys := []string{
		ui.KeyHint("↑↓", i18n.T("ui.key.select")),
		ui.KeyHint("enter", enterLabel),
		ui.KeyHint("r", i18n.T("next.picker.key.refresh")),
		ui.KeyHint("m", i18n.T("ui.key.mask")),
		ui.KeyHint("esc", i18n.T("picker.key.esc")),
	}
	footer := "  " + strings.Join(keys, ui.SDim.Render("  ·  "))
	return "\n" + card + "\n" + footer + "\n"
}

// RunAccountPicker opens the interactive BubbleTea account selector for `agy-pro next`.
func RunAccountPicker(v *vault.Vault, agyBin string, reservePct float64, launchMode bool) (AccountPickResult, error) {
	m := newAccountPickerModel(v, agyBin, reservePct, launchMode)
	p := tea.NewProgram(m, tea.WithAltScreen())
	final, err := p.Run()
	if err != nil {
		return AccountPickResult{}, err
	}
	fm, ok := final.(accountPickerModel)
	if !ok {
		return AccountPickResult{}, nil
	}
	return fm.result, nil
}
