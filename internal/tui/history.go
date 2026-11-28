package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

type HistoryPickAction int

const (
	HistoryPickNone HistoryPickAction = iota
	HistoryPickCopy
	HistoryPickResume
)

type HistoryPickResult struct {
	Action HistoryPickAction
	Entry  sessions.PromptEntry
}

type historyModel struct {
	all        []sessions.PromptEntry
	filtered   []sessions.PromptEntry
	cwd        string
	homeDir    string
	showAll    bool
	hideSlash  bool
	query      string
	cursor     int
	offset     int
	width      int
	height     int
	result     HistoryPickResult
}

func newHistoryModel(entries []sessions.PromptEntry, cwd, homeDir, initialQuery string) historyModel {
	m := historyModel{
		all:       entries,
		cwd:       cwd,
		homeDir:   homeDir,
		showAll:   true,
		hideSlash: true, // hide noisy /usage, /compact slash commands by default; Ctrl+S toggles
		query:     strings.TrimSpace(initialQuery),
		width:     ui.TerminalColumns(104),
		height:    26,
	}
	m.applyFilter()
	if len(m.filtered) == 0 && m.hideSlash && len(m.all) > 0 {
		m.hideSlash = false
		m.applyFilter()
	}
	return m
}

func (m *historyModel) applyFilter() {
	out := make([]sessions.PromptEntry, 0, len(m.all))
	for _, e := range m.all {
		if !m.showAll && !e.MatchesDir(m.cwd) {
			continue
		}
		if m.hideSlash && e.IsSlash() {
			continue
		}
		if !e.MatchesQuery(m.query) {
			continue
		}
		out = append(out, e)
	}
	m.filtered = out
	if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.clampOffset()
}

func (m *historyModel) pageRows() int {
	rows := m.height - 15
	if rows < 5 {
		rows = 5
	}
	if rows > 14 {
		rows = 14
	}
	return rows
}

func (m *historyModel) clampOffset() {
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

func (m historyModel) Init() tea.Cmd { return nil }

func (m historyModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.clampOffset()
		return m, nil

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC:
			m.result = HistoryPickResult{}
			return m, tea.Quit
		case tea.KeyEsc:
			if m.query != "" {
				m.query = ""
				m.cursor = 0
				m.offset = 0
				m.applyFilter()
				return m, nil
			}
			m.result = HistoryPickResult{}
			return m, tea.Quit
		case tea.KeyTab:
			m.showAll = !m.showAll
			m.cursor = 0
			m.offset = 0
			m.applyFilter()
			return m, nil
		case tea.KeyCtrlS:
			m.hideSlash = !m.hideSlash
			m.cursor = 0
			m.offset = 0
			m.applyFilter()
			return m, nil
		case tea.KeyUp, tea.KeyCtrlP:
			if m.cursor > 0 {
				m.cursor--
				m.clampOffset()
			}
			return m, nil
		case tea.KeyDown, tea.KeyCtrlJ:
			if m.cursor < len(m.filtered)-1 {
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
			if m.cursor >= len(m.filtered) {
				m.cursor = len(m.filtered) - 1
			}
			if m.cursor < 0 {
				m.cursor = 0
			}
			m.clampOffset()
			return m, nil
		case tea.KeyEnter:
			if len(m.filtered) > 0 {
				m.result = HistoryPickResult{
					Action: HistoryPickCopy,
					Entry:  m.filtered[m.cursor],
				}
				return m, tea.Quit
			}
			return m, nil
		case tea.KeyCtrlR:
			if len(m.filtered) > 0 && m.filtered[m.cursor].ConversationID != "" {
				m.result = HistoryPickResult{
					Action: HistoryPickResume,
					Entry:  m.filtered[m.cursor],
				}
				return m, tea.Quit
			}
			return m, nil
		case tea.KeyBackspace:
			if len(m.query) > 0 {
				r := []rune(m.query)
				m.query = string(r[:len(r)-1])
				m.cursor = 0
				m.offset = 0
				m.applyFilter()
			}
			return m, nil
		case tea.KeyCtrlU:
			if m.query != "" {
				m.query = ""
				m.cursor = 0
				m.offset = 0
				m.applyFilter()
			}
			return m, nil
		case tea.KeyRunes, tea.KeySpace:
			if msg.Type == tea.KeySpace {
				m.query += " "
			} else {
				m.query += string(msg.Runes)
			}
			m.cursor = 0
			m.offset = 0
			m.applyFilter()
			return m, nil
		}
	}
	return m, nil
}

func (m historyModel) View() string {
	cardW := m.width - 2
	if cardW > 116 {
		cardW = 116
	}
	if cardW < 64 {
		cardW = 64
	}
	innerW := cardW - 6

	scopeCur := ui.SDim.Render(i18n.T("picker.scope_cwd"))
	scopeAll := ui.SDim.Render(i18n.T("picker.scope_all"))
	if !m.showAll {
		scopeCur = ui.BadgeActive.Render(i18n.T("picker.scope_cwd"))
	} else {
		scopeAll = ui.BadgeActive.Render(i18n.T("picker.scope_all"))
	}
	slashTag := ui.SDim.Render(i18n.T("history.slash_all"))
	if m.hideSlash {
		slashTag = ui.SHeadDim.Render(i18n.T("history.slash_prompts"))
	}

	leftHead := ui.Brand("agy-pro") + " " + ui.SDim.Render("history") + "  " + scopeCur + " " + scopeAll + "  " + slashTag
	rightHead := ui.SDim.Render(fmt.Sprintf("%d/%d", len(m.filtered), len(m.all)))
	headLine := leftHead
	if gap := innerW - lipgloss.Width(leftHead) - lipgloss.Width(rightHead); gap > 1 {
		headLine += strings.Repeat(" ", gap) + rightHead
	} else {
		headLine += "  " + rightHead
	}

	searchLine := ui.SAccentB.Render("❯ ") + ui.SDim.Render(i18n.T("history.search_hint"))
	if m.query != "" {
		searchLine = ui.SAccentB.Render("❯ ") + ui.SBold.Render(m.query) + ui.SAccent.Render("▏")
	}

	var body strings.Builder
	body.WriteString(headLine + "\n")
	body.WriteString(searchLine + "\n")
	body.WriteString(ui.Hairline(innerW) + "\n")

	now := time.Now()
	if len(m.filtered) == 0 {
		body.WriteString("\n" + ui.SAmber.Render(i18n.T("history.empty_match")) + "\n\n")
	} else {
		page := m.pageRows()
		end := m.offset + page
		if end > len(m.filtered) {
			end = len(m.filtered)
		}
		showWS := m.showAll && innerW >= 82
		wsColW := 22
		if !showWS {
			wsColW = 0
		}
		promptMaxW := innerW - 14 - wsColW
		if promptMaxW < 20 {
			promptMaxW = 20
		}

		var rows [][]string
		for idx := m.offset; idx < end; idx++ {
			e := m.filtered[idx]
			isSel := idx == m.cursor
			ptr := " "
			if isSel {
				ptr = ui.SAccentB.Render("❯")
			}
			txt := ui.Truncate(e.OneLine(), promptMaxW)
			if isSel {
				txt = ui.SAccentB.Render(txt)
			} else if e.IsSlash() {
				txt = ui.SDim.Render(txt)
			}
			age := ui.SDim.Render(sessions.FmtRelativeTime(e.Timestamp, now))
			if showWS {
				ws := ui.SHeadDim.Render(ui.Truncate(e.ShortWorkspace(m.homeDir), wsColW))
				rows = append(rows, []string{ptr, txt, ws, age})
			} else {
				rows = append(rows, []string{ptr, txt, age})
			}
		}

		headers := []string{"", "PROMPT"}
		aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft}
		if showWS {
			headers = append(headers, "WORKSPACE")
			aligns = append(aligns, ui.AlignLeft)
		}
		headers = append(headers, "TIME")
		aligns = append(aligns, ui.AlignRight)
		body.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 1))
		body.WriteByte('\n')

		sel := m.filtered[m.cursor]
		body.WriteString(ui.Hairline(innerW) + "\n")
		idShort := sel.ConversationID
		if len(idShort) > 8 {
			idShort = idShort[:8]
		}
		if idShort == "" {
			idShort = "-"
		}
		meta := ui.SHeadDim.Render(i18n.T("picker.detail_dir")) + ui.SDim.Render(sel.ShortWorkspace(m.homeDir)) +
			ui.SDim.Render("  ·  ID ") + ui.SHeadDim.Render(idShort) +
			ui.SDim.Render("  ·  "+fmt.Sprintf("%d chars", len([]rune(sel.Text))))
		fullPreview := ui.Truncate(sel.OneLine(), innerW*2-4)
		body.WriteString(meta + "\n" + ui.SDim.Render(fullPreview))
	}

	card := ui.RenderCard(body.String(), cardW, ui.ColorRule)
	keys := []string{
		ui.KeyHint("↑↓", i18n.T("ui.key.select")),
		ui.KeyHint("enter", i18n.T("history.key.copy")),
		ui.KeyHint("ctrl+r", i18n.T("history.key.resume")),
		ui.KeyHint("tab", i18n.T("picker.key.scope")),
		ui.KeyHint("ctrl+s", i18n.T("history.key.slash")),
		ui.KeyHint("esc", i18n.T("picker.key.esc")),
	}
	footer := "  " + strings.Join(keys, ui.SDim.Render("  ·  "))
	return "\n" + card + "\n" + footer + "\n"
}

// RunHistoryPicker launches the interactive fuzzy prompt history browser.
func RunHistoryPicker(entries []sessions.PromptEntry, cwd, initialQuery string) (HistoryPickResult, error) {
	m := newHistoryModel(entries, cwd, vault.HomeDir(), initialQuery)
	p := tea.NewProgram(m, tea.WithAltScreen())
	final, err := p.Run()
	if err != nil {
		return HistoryPickResult{}, err
	}
	fm, ok := final.(historyModel)
	if !ok {
		return HistoryPickResult{}, nil
	}
	return fm.result, nil
}
