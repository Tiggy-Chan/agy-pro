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

type SessionPickResult struct {
	Selected       bool
	ConversationID string
	UseNextAccount bool
}

type sessionModel struct {
	all           []sessions.Session
	filtered      []sessions.Session
	cwd           string
	homeDir       string
	activeAccount string
	dbPath        string
	showAll       bool
	ftsMode       bool
	ftsSnippets   map[string]string
	query         string
	cursor        int
	offset        int
	width         int
	height        int
	result        SessionPickResult
}

func newSessionModel(list []sessions.Session, cwd, homeDir, activeAccount string) sessionModel {
	m := sessionModel{
		all:           list,
		cwd:           cwd,
		homeDir:       homeDir,
		activeAccount: activeAccount,
		showAll:       false,
		ftsSnippets:   map[string]string{},
		width:         ui.TerminalColumns(100),
		height:        26,
	}
	m.applyFilter()
	// If current directory has no conversations yet, automatically open in All-workspaces view
	if len(m.filtered) == 0 && len(m.all) > 0 {
		m.showAll = true
		m.applyFilter()
	}
	return m
}

func (m *sessionModel) applyFilter() {
	m.ftsSnippets = map[string]string{}
	if m.ftsMode && strings.TrimSpace(m.query) != "" {
		hits, err := sessions.SearchFullText(m.dbPath, m.query, 100)
		if err == nil {
			out := make([]sessions.Session, 0, len(hits))
			for _, h := range hits {
				if !m.showAll && !h.Session.MatchesDir(m.cwd) {
					continue
				}
				m.ftsSnippets[h.Session.ID] = h.Snippet
				out = append(out, h.Session)
			}
			m.filtered = out
			if m.cursor >= len(m.filtered) {
				m.cursor = len(m.filtered) - 1
			}
			if m.cursor < 0 {
				m.cursor = 0
			}
			m.clampOffset()
			return
		}
	}

	out := make([]sessions.Session, 0, len(m.all))
	for _, s := range m.all {
		if !m.showAll && !s.MatchesDir(m.cwd) {
			continue
		}
		if !s.MatchesQuery(m.query) {
			continue
		}
		out = append(out, s)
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

func (m *sessionModel) pageRows() int {
	// Card header + search + 3-line detail strip + footer take ~15 rows
	rows := m.height - 15
	if rows < 5 {
		rows = 5
	}
	if rows > 15 {
		rows = 15
	}
	return rows
}

func (m *sessionModel) clampOffset() {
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

func (m sessionModel) Init() tea.Cmd { return nil }

func (m sessionModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.clampOffset()
		return m, nil

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC:
			m.result = SessionPickResult{}
			return m, tea.Quit

		case tea.KeyEsc:
			if m.query != "" {
				m.query = ""
				m.cursor = 0
				m.offset = 0
				m.applyFilter()
				return m, nil
			}
			m.result = SessionPickResult{}
			return m, tea.Quit

		case tea.KeyTab:
			m.showAll = !m.showAll
			m.cursor = 0
			m.offset = 0
			m.applyFilter()
			return m, nil

		case tea.KeyCtrlF:
			m.ftsMode = !m.ftsMode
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
				m.result = SessionPickResult{
					Selected:       true,
					ConversationID: m.filtered[m.cursor].ID,
					UseNextAccount: false,
				}
				return m, tea.Quit
			}
			return m, nil

		case tea.KeyCtrlN:
			if len(m.filtered) > 0 {
				m.result = SessionPickResult{
					Selected:       true,
					ConversationID: m.filtered[m.cursor].ID,
					UseNextAccount: true,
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

func (m sessionModel) View() string {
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

	leftHead := ui.Brand("agy-pro") + " " + ui.SDim.Render("resume") + "  " + scopeCur + " " + scopeAll
	if m.ftsMode {
		leftHead += "  " + ui.BadgeActive.Render(i18n.T("picker.fts_badge"))
	}
	rightHead := ui.SDim.Render(fmt.Sprintf("%d/%d sessions", len(m.filtered), len(m.all)))
	headLine := leftHead
	if gap := innerW - lipgloss.Width(leftHead) - lipgloss.Width(rightHead); gap > 1 {
		headLine += strings.Repeat(" ", gap) + rightHead
	} else {
		headLine += "  " + rightHead
	}

	searchHint := ui.SDim.Render(i18n.T("picker.search_hint"))
	if m.ftsMode {
		searchHint = ui.SDim.Render(i18n.T("picker.search_hint_fts"))
	}
	searchLine := ui.SAccentB.Render("❯ ") + searchHint
	if m.query != "" {
		searchLine = ui.SAccentB.Render("❯ ") + ui.SBold.Render(m.query) + ui.SAccent.Render("▏")
	}

	var body strings.Builder
	body.WriteString(headLine + "\n")
	body.WriteString(searchLine + "\n")
	body.WriteString(ui.Hairline(innerW) + "\n")

	now := time.Now()
	if len(m.filtered) == 0 {
		body.WriteString("\n" + ui.SAmber.Render(i18n.T("picker.empty")) + "\n\n")
	} else {
		page := m.pageRows()
		end := m.offset + page
		if end > len(m.filtered) {
			end = len(m.filtered)
		}

		showWS := m.showAll && innerW >= 88
		wsColW := 24
		if !showWS {
			wsColW = 0
		}
		showCtx := innerW >= 72
		ctxColW := 7
		if !showCtx {
			ctxColW = 0
		}
		metaW := 24 + ctxColW // steps + cmp + ctx + age + padding
		titleMaxW := innerW - 6 - metaW - wsColW
		if titleMaxW < 20 {
			titleMaxW = 20
		}

		var rows [][]string
		for idx := m.offset; idx < end; idx++ {
			s := m.filtered[idx]
			isSel := idx == m.cursor

			ptr := " "
			if isSel {
				ptr = ui.SAccentB.Render("❯")
			}
			dot := ui.SDim.Render("○")
			if s.Running {
				dot = ui.SGoodB.Render("●")
			}
			lead := ptr + " " + dot

			title := ui.Truncate(s.Title, titleMaxW)
			if isSel {
				title = ui.SAccentB.Render(title)
			} else if s.Running {
				title = ui.SBold.Render(title)
			}

			stepsCell := ui.SDim.Render(i18n.T("ui.sessions.steps", s.Steps))
			cmpCell := ui.SDim.Render("-")
			if s.Compacts > 0 {
				cmpCell = ui.SAmber.Render(i18n.T("ui.sessions.compacts", s.Compacts))
			}
			ageCell := ui.SDim.Render(sessions.FmtRelativeTime(s.ModifiedAt, now))

			row := []string{lead, title}
			if showWS {
				row = append(row, ui.SHeadDim.Render(ui.Truncate(s.PrimaryWorkspace(m.homeDir), wsColW)))
			}
			row = append(row, stepsCell, cmpCell)
			if showCtx {
				row = append(row, renderContextCell(s.ContextTokens))
			}
			row = append(row, ageCell)
			rows = append(rows, row)
		}

		headers := []string{"", "SESSION"}
		aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft}
		if showWS {
			headers = append(headers, "WORKSPACE")
			aligns = append(aligns, ui.AlignLeft)
		}
		headers = append(headers, "STEPS", "CMP")
		aligns = append(aligns, ui.AlignRight, ui.AlignRight)
		if showCtx {
			headers = append(headers, "CTX")
			aligns = append(aligns, ui.AlignRight)
		}
		headers = append(headers, "TIME")
		aligns = append(aligns, ui.AlignRight)
		body.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 1))
		body.WriteByte('\n')

		// Selected session detail strip
		sel := m.filtered[m.cursor]
		body.WriteString(ui.Hairline(innerW) + "\n")
		wsDisp := sel.PrimaryWorkspace(m.homeDir)
		idShort := sel.ID
		if len(idShort) > 8 {
			idShort = idShort[:8]
		}
		acctInfo := ui.DisplayEmail(m.activeAccount, ui.MaskEnabled())
		if acctInfo == "" {
			acctInfo = i18n.T("common.auto_pick")
		}
		dirLabel := i18n.T("picker.detail_dir")
		rightMeta := ui.SDim.Render("  ·  ID ") + ui.SHeadDim.Render(idShort) +
			ui.SDim.Render(i18n.T("picker.detail_acct")) + ui.SGood.Render(acctInfo)
		wsMax := innerW - lipgloss.Width(dirLabel) - lipgloss.Width(rightMeta)
		if wsMax < 12 {
			wsMax = 12
		}
		line1 := ui.SHeadDim.Render(dirLabel) + ui.SDim.Render(ui.Truncate(wsDisp, wsMax)) + rightMeta
		lineStats := ui.SHeadDim.Render(i18n.T("ui.sessions.detail_stats")) + ui.SDim.Render(formatSessionStatsSummary(sel))
		prevText := sel.Preview
		if prevText == "" {
			prevText = sel.Title
		}
		var line2 string
		if snip, ok := m.ftsSnippets[sel.ID]; ok && snip != "" {
			line2 = ui.SHeadDim.Render(i18n.T("picker.detail_match")) + RenderHighlightedSnippet(snip, innerW-8)
		} else {
			line2 = ui.SHeadDim.Render(i18n.T("picker.detail_preview")) + ui.SDim.Render(ui.Truncate(prevText, innerW-8))
		}
		body.WriteString(line1 + "\n" + lineStats + "\n" + line2)
	}

	card := ui.RenderCard(body.String(), cardW, ui.ColorRule)
	keys := []string{
		ui.KeyHint("↑↓", i18n.T("ui.key.select")),
		ui.KeyHint("tab", i18n.T("picker.key.scope")),
		ui.KeyHint("ctrl+f", i18n.T("picker.key.fts")),
		ui.KeyHint("enter", i18n.T("ui.key.resume_cur")),
		ui.KeyHint("ctrl+n", i18n.T("ui.key.resume_next")),
		ui.KeyHint("esc", i18n.T("picker.key.esc")),
	}
	footer := "  " + strings.Join(keys, ui.SDim.Render("  ·  "))
	return "\n" + card + "\n" + footer + "\n"
}

// RenderHighlightedSnippet formats an FTS5 snippet containing «match» markers,
// highlighting matched terms in accent bold while truncating cleanly to maxW.
func RenderHighlightedSnippet(raw string, maxW int) string {
	clean := strings.ReplaceAll(strings.ReplaceAll(raw, sessions.SnippetMarkOpen, ""), sessions.SnippetMarkClose, "")
	if maxW > 0 && ui.DisplayWidth(clean) > maxW {
		// Keep a window centered around the first match marker if possible.
		if idx := strings.Index(raw, sessions.SnippetMarkOpen); idx > 0 {
			prefixRunes := []rune(raw[:idx])
			if len(prefixRunes) > maxW/3 {
				raw = "…" + string(prefixRunes[len(prefixRunes)-maxW/3:]) + raw[idx:]
			}
		}
	}
	var out strings.Builder
	usedW := 0
	inMark := false
	for _, r := range raw {
		s := string(r)
		if s == sessions.SnippetMarkOpen {
			inMark = true
			continue
		}
		if s == sessions.SnippetMarkClose {
			inMark = false
			continue
		}
		rw := ui.DisplayWidth(s)
		if maxW > 1 && usedW+rw > maxW-1 {
			out.WriteString(ui.SDim.Render("…"))
			break
		}
		if inMark {
			out.WriteString(ui.SAccentB.Render(s))
		} else {
			out.WriteString(ui.SDim.Render(s))
		}
		usedW += rw
	}
	return out.String()
}

// RunSessionPicker opens the interactive BubbleTea session picker and returns the chosen conversation.
func RunSessionPicker(list []sessions.Session, cwd, activeAccount string) (SessionPickResult, error) {
	m := newSessionModel(list, cwd, vault.HomeDir(), activeAccount)
	p := tea.NewProgram(m, tea.WithAltScreen())
	final, err := p.Run()
	if err != nil {
		return SessionPickResult{}, err
	}
	fm, ok := final.(sessionModel)
	if !ok {
		return SessionPickResult{}, nil
	}
	return fm.result, nil
}
