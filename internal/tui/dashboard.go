package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Tiggy-Chan/agy-pro/internal/colab"
	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/usage"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

type ActionKind int

const (
	ActionNone ActionKind = iota
	ActionLaunch
	ActionLogin
	ActionResume
)

type Result struct {
	Action         ActionKind
	Email          string
	ConversationID string
	UseNextAccount bool
}

type probeDoneMsg struct {
	email string
	q     *vault.Quota
}

type autoRefreshStartMsg struct{}
type sessionTickMsg struct{}

const (
	autoRefreshStaleAge = 180.0 // auto-refresh cached rows older than 3m when opening `agy-pro ui`
	maxConcurrentProbes = 8
	tabPool             = 0
	tabSessions         = 1
	tabUsage            = 2
	tabColab            = 3
	tabWeb              = 4
	tabCount            = 5
)

type model struct {
	vault         *vault.Vault
	agyBin        string
	accounts      map[string]*vault.Account
	state         *vault.State
	order         []string
	quotas        map[string]*vault.Quota
	cursor        int
	poolOffset    int
	maskEmails    bool
	tab           int
	showAllSess   bool
	openCount     int
	sessionsList     []sessions.Session
	liveMeta         map[string]vault.LiveSession
	sessCursor       int
	sessOffset       int
	showSessFiles    bool
	sessFilesCache   map[string]sessions.SessionArtifacts
	usageScanner     *usage.Scanner
	usageDesktop     *usage.Scanner
	usageRange       usage.RangeKind
	usageReport      *usage.Report
	usageAccounts    []usage.AccountDispatchRow
	usageLoading     bool
	usageCursor      int
	usageViewMode    int // 0=sessions, 1=workspace, 2=account
	colabStore       *colab.Store
	colabStatuses    map[string]*colab.AccountStatus
	colabLoaded      bool
	colabLoading     bool
	colabCursor      int
	confirmStopColab string
	webStore         *webagent.Store
	webSnap          webSnapshot
	webCursor        int
	webLoaded        bool
	webLoading       bool
	homeDir          string
	width         int
	height        int
	spinner       spinner.Model
	refreshing    map[string]bool
	refreshQueue  []string
	autoRefreshOn bool
	confirmDel    string
	toast         string
	toastStyle    lipgloss.Style
	result        Result
}

func newModel(v *vault.Vault, agyBin string) model {
	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = ui.SAccentB

	m := model{
		vault:         v,
		agyBin:        agyBin,
		homeDir:       vault.HomeDir(),
		maskEmails:    ui.MaskEnabled(),
		liveMeta:      map[string]vault.LiveSession{},
		usageScanner:  usage.NewScanner("", ""),
		usageDesktop:  usage.NewScanner(usage.DesktopConversationsDir(), usage.DesktopSummaryDBPath()),
		usageRange:    usage.RangeToday,
		colabStore:    colab.NewStore(v.StateDir),
		colabStatuses: map[string]*colab.AccountStatus{},
		webStore:      webagent.NewStore(v.StateDir),
		spinner:       sp,
		refreshing:    map[string]bool{},
		autoRefreshOn: true,
		width:         ui.TerminalColumns(100),
		height:        24,
		toastStyle:    ui.SDim,
	}
	m.reload()
	m.reloadSessions()
	m.reloadColabCache()
	m.reloadWebCache()
	for i, e := range m.order {
		if e == m.state.Active {
			m.cursor = i
			break
		}
	}
	m.clampPoolOffset()
	return m
}

func (m model) dispEmail(email string) string {
	return ui.DisplayEmail(email, m.maskEmails)
}

func (m *model) poolPageRows() int {
	rows := m.height - 14
	if rows < 5 {
		rows = 5
	}
	if rows > 16 {
		rows = 16
	}
	return rows
}

func (m *model) clampPoolOffset() {
	page := m.poolPageRows()
	if m.cursor < m.poolOffset {
		m.poolOffset = m.cursor
	}
	if m.cursor >= m.poolOffset+page {
		m.poolOffset = m.cursor - page + 1
	}
	if maxOff := len(m.order) - page; maxOff >= 0 && m.poolOffset > maxOff {
		m.poolOffset = maxOff
	}
	if m.poolOffset < 0 {
		m.poolOffset = 0
	}
}

func (m *model) reloadSessions() {
	m.liveMeta = m.vault.ListLiveSessions()
	openList, _ := sessions.ListOpenAllSurfaces()
	m.openCount = len(openList)
	openSet := make(map[string]bool, len(openList))
	for _, s := range openList {
		openSet[s.ID] = true
	}

	if !m.showAllSess {
		m.sessionsList = openList
	} else {
		allList, err := sessions.ListSurfaces(sessions.SurfaceAll, 300)
		if err != nil {
			m.sessionsList = openList
		} else {
			// Keep every genuinely open session (even brand-new 0-step windows) pinned first,
			// followed by non-open historical conversations across CLI & Desktop.
			merged := make([]sessions.Session, 0, len(openList)+len(allList))
			merged = append(merged, openList...)
			for _, s := range allList {
				if !openSet[s.ID] {
					merged = append(merged, s)
				}
			}
			m.sessionsList = merged
		}
	}
	if m.sessCursor >= len(m.sessionsList) && len(m.sessionsList) > 0 {
		m.sessCursor = len(m.sessionsList) - 1
	}
	if m.sessCursor < 0 {
		m.sessCursor = 0
	}
	m.clampSessionOffset()
}

func (m *model) sessionPageRows() int {
	rows := m.height - 15
	if rows < 5 {
		rows = 5
	}
	if rows > 13 {
		rows = 13
	}
	return rows
}

func (m *model) clampSessionOffset() {
	page := m.sessionPageRows()
	if m.sessCursor < m.sessOffset {
		m.sessOffset = m.sessCursor
	}
	if m.sessCursor >= m.sessOffset+page {
		m.sessOffset = m.sessCursor - page + 1
	}
	if m.sessOffset < 0 {
		m.sessOffset = 0
	}
}

func sessionTickCmd() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return sessionTickMsg{} })
}

func (m *model) needsAutoRefresh(email string, now float64) bool {
	q := m.quotas[email]
	if q == nil || q.At <= 0 || q.Error != "" {
		return true
	}
	if now-q.At > autoRefreshStaleAge {
		return true
	}
	// Also re-check accounts marked exhausted/cooling so early official resets clear automatically
	if ok, _ := router.AccountAvailability(email, m.state, m.quotas, now); !ok && now-q.At > 60 {
		return true
	}
	return false
}

func (m *model) enqueueProbes(emails []string) []tea.Cmd {
	for _, e := range emails {
		if m.refreshing[e] || m.accounts[e] == nil {
			continue
		}
		queued := false
		for _, q := range m.refreshQueue {
			if q == e {
				queued = true
				break
			}
		}
		if !queued {
			m.refreshQueue = append(m.refreshQueue, e)
		}
	}
	return m.drainRefreshQueue()
}

func (m *model) drainRefreshQueue() []tea.Cmd {
	var cmds []tea.Cmd
	for len(m.refreshing) < maxConcurrentProbes && len(m.refreshQueue) > 0 {
		e := m.refreshQueue[0]
		m.refreshQueue = m.refreshQueue[1:]
		if m.refreshing[e] {
			continue
		}
		acct := m.accounts[e]
		if acct == nil {
			continue
		}
		m.refreshing[e] = true
		cmds = append(cmds, probeCmd(acct, m.agyBin))
	}
	return cmds
}

func (m *model) pendingRefreshCount() int {
	return len(m.refreshing) + len(m.refreshQueue)
}

func (m *model) reload() {
	m.accounts = m.vault.ListAccounts()
	m.state = m.vault.LoadState()
	m.order = m.vault.OrderedEmails(m.accounts, m.state)
	now := float64(time.Now().UnixNano()) / 1e9
	router.PruneExpiredCooldowns(m.state, now)
	m.quotas = quota.Effective(m.state, now)
	if m.cursor >= len(m.order) && len(m.order) > 0 {
		m.cursor = len(m.order) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.colabCursor >= len(m.order) && len(m.order) > 0 {
		m.colabCursor = len(m.order) - 1
	}
	if m.colabCursor < 0 {
		m.colabCursor = 0
	}
	m.clampPoolOffset()
}

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.spinner.Tick, sessionTickCmd()}
	if m.autoRefreshOn && len(m.order) > 0 {
		cmds = append(cmds, func() tea.Msg { return autoRefreshStartMsg{} })
	}
	return tea.Batch(cmds...)
}

func probeCmd(acct *vault.Account, agyBin string) tea.Cmd {
	return func() tea.Msg {
		q := quota.ProbeAccount(acct, agyBin, 35*time.Second)
		return probeDoneMsg{email: acct.Email, q: q}
	}
}

func mergeQuota(prev, fresh *vault.Quota) *vault.Quota {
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

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.clampPoolOffset()
		m.clampSessionOffset()
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case sessionTickMsg:
		m.reloadSessions()
		return m, sessionTickCmd()

	case usageLoadedMsg:
		m.usageLoading = false
		if msg.rep.Range != m.usageRange {
			return m, nil
		}
		// If Today has 0 calls on initial open, auto-fallback once to Last 7 Days
		if !msg.autoTried && m.usageRange == usage.RangeToday && msg.rep.Total.Calls == 0 {
			m.usageRange = usage.Range7Days
			m.usageLoading = true
			return m, scanUsageCmd(m.vault, m.usageScanner, m.usageDesktop, m.usageRange, true, false)
		}
		rep := msg.rep
		m.usageReport = &rep
		m.usageAccounts = msg.accounts
		if msg.manual {
			m.toast = i18n.T("ui.toast.usage_rescanned", rep.ElapsedMs)
			m.toastStyle = ui.SGood
		} else if m.toast == i18n.T("ui.toast.usage_scanning") {
			m.toast = ""
		}
		if maxS := len(rep.BySession); maxS > 5 {
			maxS = 5
		} else if m.usageCursor >= maxS && maxS > 0 {
			m.usageCursor = maxS - 1
		}
		if m.usageCursor < 0 {
			m.usageCursor = 0
		}
		return m, nil

	case autoRefreshStartMsg:
		if !m.autoRefreshOn || len(m.order) == 0 {
			return m, nil
		}
		now := float64(time.Now().UnixNano()) / 1e9
		var stale []string
		for _, e := range m.order {
			if m.needsAutoRefresh(e, now) {
				stale = append(stale, e)
			}
		}
		if cmds := m.enqueueProbes(stale); len(cmds) > 0 {
			m.toast = i18n.T("ui.toast.auto_refresh", m.pendingRefreshCount())
			m.toastStyle = ui.SHeadDim
			return m, tea.Batch(cmds...)
		}
		return m, nil

	case probeDoneMsg:
		delete(m.refreshing, msg.email)
		clearedCooldown := false
		_ = m.vault.UpdateState(func(s *vault.State) {
			s.Quotas[msg.email] = mergeQuota(s.Quotas[msg.email], msg.q)
			clearedCooldown = router.ReconcileCooldownWithQuota(s, msg.email, msg.q)
		})
		m.reload()
		nextCmds := m.drainRefreshQueue()
		rem := m.pendingRefreshCount()
		if rem == 0 {
			if msg.q != nil && msg.q.Error != "" {
				m.toast = fmt.Sprintf("! %s: %s", m.dispEmail(msg.email), msg.q.Error)
				m.toastStyle = ui.SAmber
			} else if clearedCooldown {
				m.toast = i18n.T("ui.toast.recovered", m.dispEmail(msg.email))
				m.toastStyle = ui.SGood
			} else {
				m.toast = i18n.T("ui.toast.refreshed")
				m.toastStyle = ui.SGood
			}
		} else {
			m.toast = i18n.T("ui.toast.refreshing_rem", rem)
			m.toastStyle = ui.SHeadDim
		}
		if len(nextCmds) > 0 {
			return m, tea.Batch(nextCmds...)
		}
		return m, nil

	case colabLoadedMsg:
		m.colabLoading = false
		m.colabLoaded = true
		if m.colabStatuses == nil {
			m.colabStatuses = map[string]*colab.AccountStatus{}
		}
		for k, v := range msg.statuses {
			m.colabStatuses[k] = v
		}
		_, burn, vms, _ := m.colabTotals()
		if vms > 0 || burn > 0.001 {
			m.toast = i18n.T("ui.colab.burn_warning", vms, burn)
			m.toastStyle = ui.SAmberB
		} else if msg.manual {
			m.toast = i18n.T("ui.toast.colab_refreshed")
			m.toastStyle = ui.SGood
		} else if m.toast == i18n.T("ui.toast.colab_refreshing") {
			m.toast = ""
		}
		return m, nil

	case colabStoppedMsg:
		m.colabLoading = false
		m.reloadColabCache()
		if msg.err != nil {
			m.toast = fmt.Sprintf("! %v", msg.err)
			m.toastStyle = ui.SAmber
		} else if msg.stopped == 0 {
			m.toast = i18n.T("colab.stop.none_running")
			m.toastStyle = ui.SDim
		} else {
			m.toast = i18n.T("ui.toast.colab_stopped", msg.stopped, msg.burn)
			m.toastStyle = ui.SGood
		}
		return m, nil

	case webLoadedMsg:
		m.webLoading = false
		m.webLoaded = true
		m.webSnap = msg.snap
		if msg.err != nil {
			m.toast = fmt.Sprintf("! %v", msg.err)
			m.toastStyle = ui.SAmber
		} else if msg.manual {
			m.toast = i18n.T("ui.toast.web_refreshed")
			m.toastStyle = ui.SGood
		} else if m.toast == i18n.T("ui.toast.web_refreshing") {
			m.toast = ""
		}
		return m, nil

	case webRollbackMsg:
		if msg.err != nil {
			m.toast = fmt.Sprintf("! %v", msg.err)
			m.toastStyle = ui.SAmber
		} else if msg.res != nil {
			m.toast = i18n.T("ui.toast.web_rolled_back", msg.res.SnapshotID)
			m.toastStyle = ui.SGood
		}
		return m, nil

	case webLoginLaunchedMsg:
		if msg.err != nil {
			m.toast = fmt.Sprintf("! %v", msg.err)
			m.toastStyle = ui.SAmber
		} else if msg.addAccount {
			m.toast = i18n.T("ui.toast.web_add_launched")
			m.toastStyle = ui.SGood
		} else {
			m.toast = i18n.T("ui.toast.web_login_launched")
			m.toastStyle = ui.SGood
		}
		return m, nil

	case tea.KeyMsg:
		k := msg.String()
		if m.confirmStopColab != "" {
			if k == "y" || k == "Y" {
				target := m.confirmStopColab
				m.confirmStopColab = ""
				m.colabLoading = true
				targets := []string{target}
				if target == "*" {
					targets = m.order
				}
				m.toast = i18n.T("ui.toast.colab_stopping")
				m.toastStyle = ui.SAmber
				return m, stopColabCmd(m.vault, m.agyBin, targets, target)
			}
			m.confirmStopColab = ""
			m.toast = i18n.T("ui.toast.colab_stop_cancelled")
			m.toastStyle = ui.SDim
			return m, nil
		}
		if m.confirmDel != "" {
			if k == "y" || k == "Y" || k == "d" || k == "enter" {
				target := m.confirmDel
				m.confirmDel = ""
				m.vault.RemoveAccount(target)
				m.reload()
				m.toast = i18n.T("ui.toast.removed", m.dispEmail(target))
				m.toastStyle = ui.SGood
				return m, nil
			}
			m.confirmDel = ""
			m.toast = i18n.T("ui.toast.remove_cancelled")
			m.toastStyle = ui.SDim
			return m, nil
		}
		switch k {
		case "q", "esc", "ctrl+c":
			m.result = Result{Action: ActionNone}
			return m, tea.Quit

		case "m":
			m.maskEmails = !m.maskEmails
			if m.maskEmails {
				m.toast = i18n.T("ui.toast.mask_on")
			} else {
				m.toast = i18n.T("ui.toast.mask_off")
			}
			m.toastStyle = ui.SGood
			return m, nil

		case "g":
			nextLang := i18n.NextPref(m.state.Language)
			_ = m.vault.UpdateState(func(s *vault.State) { s.Language = nextLang })
			i18n.SetPref(nextLang)
			m.reload()
			m.toast = i18n.T("ui.toast.lang_set", i18n.DisplayPref(nextLang))
			m.toastStyle = ui.SGood
			return m, nil

		case "tab":
			return m.switchTab((m.tab + 1) % tabCount)

		case "shift+tab":
			return m.switchTab((m.tab + tabCount - 1) % tabCount)

		case "1":
			return m.switchTab(tabPool)

		case "2":
			return m.switchTab(tabSessions)

		case "3":
			return m.switchTab(tabUsage)

		case "4":
			return m.switchTab(tabColab)

		case "5":
			return m.switchTab(tabWeb)
		}

		if m.tab == tabWeb {
			switch k {
			case "up", "k":
				if len(m.webSnap.Accounts) > 0 && m.webCursor > 0 {
					m.webCursor--
				}
				return m, nil
			case "down", "j":
				if len(m.webSnap.Accounts) > 0 && m.webCursor < len(m.webSnap.Accounts)-1 {
					m.webCursor++
				}
				return m, nil
			case "s", "enter":
				if len(m.webSnap.Accounts) > 0 && m.webCursor < len(m.webSnap.Accounts) {
					sel := m.webSnap.Accounts[m.webCursor]
					key := sel.Account
					if key == "" {
						key = fmt.Sprintf("u:%d", sel.AuthUser)
					}
					if _, err := m.webStore.SetActiveAccount(key); err == nil {
						m.reloadWebCache()
						m.toast = i18n.T("ui.toast.set_active", m.dispEmail(key))
						m.toastStyle = ui.SGood
					}
				}
				return m, nil
			case "b":
				nextStrat := webagent.WebStrategyDrain
				if m.webSnap.Strategy == webagent.WebStrategyDrain {
					nextStrat = webagent.WebStrategyBalanced
				}
				m.webStore.SetStrategy(nextStrat)
				m.reloadWebCache()
				m.toast = fmt.Sprintf("✓ Web strategy: %s", nextStrat)
				m.toastStyle = ui.SGood
				return m, nil
			case "l":
				return m, launchWebLoginCmd(m.vault, false)
			case "a":
				return m, launchWebLoginCmd(m.vault, true)
			case "r":
				if !m.webLoading {
					m.webLoading = true
					m.toast = i18n.T("ui.toast.web_refreshing")
					m.toastStyle = ui.SHeadDim
					return m, loadWebSnapshotCmd(m.vault, true, true)
				}
				return m, nil
			case "u":
				return m, rollbackWebPatchCmd(m.vault)
			}
			return m, nil
		}

		if m.tab == tabColab {
			switch k {
			case "up", "k":
				if len(m.order) > 0 && m.colabCursor > 0 {
					m.colabCursor--
				}
				return m, nil
			case "down", "j":
				if len(m.order) > 0 && m.colabCursor < len(m.order)-1 {
					m.colabCursor++
				}
				return m, nil
			case "r":
				if len(m.order) > 0 && !m.colabLoading {
					m.colabLoading = true
					m.toast = i18n.T("ui.toast.colab_refreshing")
					m.toastStyle = ui.SHeadDim
					return m, refreshColabCmd(m.vault, m.agyBin, m.order, true)
				}
				return m, nil
			case "x":
				if len(m.order) > 0 {
					if m.colabCursor >= len(m.order) {
						m.colabCursor = len(m.order) - 1
					}
					if m.colabCursor < 0 {
						m.colabCursor = 0
					}
					target := m.order[m.colabCursor]
					m.confirmStopColab = target
					m.toast = i18n.T("ui.toast.confirm_stop_colab", m.dispEmail(target))
					m.toastStyle = ui.SAmberB
				}
				return m, nil
			case "X":
				if len(m.order) > 0 {
					m.confirmStopColab = "*"
					m.toast = i18n.T("ui.toast.confirm_stop_colab_all")
					m.toastStyle = ui.SAmberB
				}
				return m, nil
			}
			return m, nil
		}

		if m.tab == tabUsage {
			switch k {
			case "left", "h":
				m.usageRange = stepUsageRange(m.usageRange, -1)
				m.usageCursor = 0
				m.usageLoading = true
				m.toast = ""
				return m, scanUsageCmd(m.vault, m.usageScanner, m.usageDesktop, m.usageRange, true, false)
			case "right", "l", "t":
				m.usageRange = stepUsageRange(m.usageRange, +1)
				m.usageCursor = 0
				m.usageLoading = true
				m.toast = ""
				return m, scanUsageCmd(m.vault, m.usageScanner, m.usageDesktop, m.usageRange, true, false)
			case "r":
				m.usageLoading = true
				m.toast = i18n.T("ui.toast.usage_scanning")
				m.toastStyle = ui.SHeadDim
				return m, scanUsageCmd(m.vault, m.usageScanner, m.usageDesktop, m.usageRange, true, true)
			case "v":
				m.usageViewMode = (m.usageViewMode + 1) % 3
				switch m.usageViewMode {
				case 1:
					m.toast = i18n.T("ui.toast.usage_ws")
				case 2:
					m.toast = i18n.T("ui.toast.usage_acct")
				default:
					m.toast = i18n.T("ui.toast.usage_sess")
				}
				m.toastStyle = ui.SHeadDim
				return m, nil
			case "up", "k":
				if m.usageCursor > 0 {
					m.usageCursor--
				}
				return m, nil
			case "down", "j":
				if m.usageReport != nil {
					maxS := len(m.usageReport.BySession)
					if maxS > 5 {
						maxS = 5
					}
					if m.usageCursor < maxS-1 {
						m.usageCursor++
					}
				}
				return m, nil
			case "enter":
				if m.usageViewMode == 0 && m.usageReport != nil && m.usageCursor < len(m.usageReport.BySession) {
					sel := m.usageReport.BySession[m.usageCursor]
					m.result = Result{Action: ActionResume, ConversationID: sel.ConvID, UseNextAccount: false}
					return m, tea.Quit
				}
				return m, nil
			case "ctrl+n":
				if m.usageViewMode == 0 && m.usageReport != nil && m.usageCursor < len(m.usageReport.BySession) {
					sel := m.usageReport.BySession[m.usageCursor]
					m.result = Result{Action: ActionResume, ConversationID: sel.ConvID, UseNextAccount: true}
					return m, tea.Quit
				}
				return m, nil
			}
			return m, nil
		}

		if m.tab == tabSessions {
			switch k {
			case "up", "k":
				if len(m.sessionsList) > 0 && m.sessCursor > 0 {
					m.sessCursor--
					m.clampSessionOffset()
				}
				return m, nil
			case "down", "j":
				if len(m.sessionsList) > 0 && m.sessCursor < len(m.sessionsList)-1 {
					m.sessCursor++
					m.clampSessionOffset()
				}
				return m, nil
			case "r":
				m.reloadSessions()
				m.toast = i18n.T("ui.toast.sessions_refreshed")
				m.toastStyle = ui.SGood
				return m, nil
			case "a":
				m.showAllSess = !m.showAllSess
				m.sessCursor = 0
				m.sessOffset = 0
				m.showSessFiles = false
				m.reloadSessions()
				if m.showAllSess {
					m.toast = i18n.T("ui.toast.scope_all")
				} else {
					m.toast = i18n.T("ui.toast.scope_open")
				}
				m.toastStyle = ui.SHeadDim
				return m, nil
			case "f":
				if len(m.sessionsList) > 0 {
					m.showSessFiles = !m.showSessFiles
					if m.showSessFiles {
						sel := m.sessionsList[m.sessCursor]
						if m.sessFilesCache == nil {
							m.sessFilesCache = map[string]sessions.SessionArtifacts{}
						}
						if art, err := sessions.InspectSessionFiles(sel.SurfaceDir(), sel.ID); err == nil {
							m.sessFilesCache[sel.ID] = art
						}
					}
				}
				return m, nil
			case "e":
				if len(m.sessionsList) > 0 {
					sel := m.sessionsList[m.sessCursor]
					md, err := sessions.ExportMarkdown(sel.SurfaceDir(), sel.ID, sel, false)
					if err != nil {
						m.toast = fmt.Sprintf("! %v", err)
						m.toastStyle = ui.SAmber
						return m, nil
					}
					shortID := sel.ID
					if len(shortID) > 8 {
						shortID = shortID[:8]
					}
					outFile := fmt.Sprintf("agy-session-%s.md", shortID)
					if werr := os.WriteFile(outFile, []byte(md), 0o644); werr != nil {
						m.toast = fmt.Sprintf("! %v", werr)
						m.toastStyle = ui.SRed
						return m, nil
					}
					m.toast = i18n.T("ui.toast.exported", outFile)
					m.toastStyle = ui.SGood
				}
				return m, nil
			case "enter":
				if len(m.sessionsList) > 0 {
					sel := m.sessionsList[m.sessCursor]
					m.result = Result{Action: ActionResume, ConversationID: sel.ID, UseNextAccount: false}
					return m, tea.Quit
				}
				return m, nil
			case "ctrl+n":
				if len(m.sessionsList) > 0 {
					sel := m.sessionsList[m.sessCursor]
					m.result = Result{Action: ActionResume, ConversationID: sel.ID, UseNextAccount: true}
					return m, tea.Quit
				}
				return m, nil
			}
			return m, nil
		}

		switch k {
		case "up", "k":
			if len(m.order) > 0 && m.cursor > 0 {
				m.cursor--
				m.clampPoolOffset()
			}
			return m, nil

		case "down", "j":
			if len(m.order) > 0 && m.cursor < len(m.order)-1 {
				m.cursor++
				m.clampPoolOffset()
			}
			return m, nil

		case "K": // Move selected account up in drain priority
			if len(m.order) > 1 && m.cursor > 0 {
				m.order[m.cursor], m.order[m.cursor-1] = m.order[m.cursor-1], m.order[m.cursor]
				m.cursor--
				m.clampPoolOffset()
				newOrd := append([]string(nil), m.order...)
				_ = m.vault.UpdateState(func(s *vault.State) { s.Order = newOrd })
				m.reload()
				m.toast = i18n.T("ui.toast.order_up")
				m.toastStyle = ui.SGood
			}
			return m, nil

		case "J": // Move selected account down in drain priority
			if len(m.order) > 1 && m.cursor < len(m.order)-1 {
				m.order[m.cursor], m.order[m.cursor+1] = m.order[m.cursor+1], m.order[m.cursor]
				m.cursor++
				m.clampPoolOffset()
				newOrd := append([]string(nil), m.order...)
				_ = m.vault.UpdateState(func(s *vault.State) { s.Order = newOrd })
				m.reload()
				m.toast = i18n.T("ui.toast.order_down")
				m.toastStyle = ui.SGood
			}
			return m, nil

		case "enter":
			if len(m.order) > 0 {
				chosen := m.order[m.cursor]
				ord := append([]string(nil), m.order...)
				_ = m.vault.UpdateState(func(s *vault.State) {
					s.Active = chosen
					s.Order = ord
					delete(s.Cooldowns, chosen)
					delete(s.PoolCooldowns, chosen)
				})
				m.result = Result{Action: ActionLaunch, Email: chosen}
				return m, tea.Quit
			}
			return m, nil

		case "s", " ":
			if len(m.order) > 0 {
				chosen := m.order[m.cursor]
				ord := append([]string(nil), m.order...)
				_ = m.vault.UpdateState(func(s *vault.State) {
					s.Active = chosen
					s.Order = ord
					delete(s.Cooldowns, chosen)
					delete(s.PoolCooldowns, chosen)
				})
				m.reload()
				m.toast = i18n.T("ui.toast.set_active", m.dispEmail(chosen))
				m.toastStyle = ui.SGood
			}
			return m, nil

		case "b":
			nextStrat := vault.StrategyBalanced
			if vault.EffectiveStrategy(m.state) == vault.StrategyBalanced {
				nextStrat = vault.StrategyDrain
			}
			_ = m.vault.UpdateState(func(s *vault.State) {
				s.Strategy = nextStrat
			})
			m.reload()
			if nextStrat == vault.StrategyBalanced {
				m.toast = i18n.T("ui.toast.strategy_balanced")
			} else {
				m.toast = i18n.T("ui.toast.strategy_drain")
			}
			m.toastStyle = ui.SGood
			return m, nil

		case "r":
			if len(m.order) == 0 {
				return m, nil
			}
			cmds := m.enqueueProbes(m.order)
			if len(cmds) > 0 {
				m.toast = i18n.T("ui.toast.refreshing_n", m.pendingRefreshCount())
				m.toastStyle = ui.SHeadDim
				return m, tea.Batch(cmds...)
			}
			return m, nil

		case "R":
			if len(m.order) > 0 {
				e := m.order[m.cursor]
				cmds := m.enqueueProbes([]string{e})
				if len(cmds) > 0 {
					m.toast = i18n.T("ui.toast.refreshing_one", m.dispEmail(e))
					m.toastStyle = ui.SHeadDim
					return m, tea.Batch(cmds...)
				}
			}
			return m, nil

		case "c":
			_ = m.vault.UpdateState(func(s *vault.State) {
				s.Cooldowns = map[string]*vault.Cooldown{}
				s.PoolCooldowns = map[string]map[string]*vault.Cooldown{}
				for e, q := range s.Quotas {
					if q != nil && ((q.H5Rem != nil && *q.H5Rem <= 0.5) ||
						(q.D7Rem != nil && *q.D7Rem <= 0.5) ||
						(q.C5Rem != nil && *q.C5Rem <= 0.5) ||
						(q.C7Rem != nil && *q.C7Rem <= 0.5)) {
						delete(s.Quotas, e)
					}
				}
			})
			m.reload()
			m.toast = i18n.T("ui.toast.cleared_cd")
			m.toastStyle = ui.SGood
			return m, nil

		case "+", "=":
			nextVal := vault.StepReservePct(m.state.ReservePct, +1)
			_ = m.vault.UpdateState(func(s *vault.State) {
				s.ReservePct = nextVal
				s.ReserveConfigured = true
			})
			m.reload()
			m.toast = i18n.T("ui.toast.reserve_set", nextVal)
			m.toastStyle = ui.SGood
			return m, nil

		case "-", "_":
			nextVal := vault.StepReservePct(m.state.ReservePct, -1)
			_ = m.vault.UpdateState(func(s *vault.State) {
				s.ReservePct = nextVal
				s.ReserveConfigured = true
			})
			m.reload()
			m.toast = i18n.T("ui.toast.reserve_set", nextVal)
			m.toastStyle = ui.SGood
			return m, nil

		case "[":
			m.applyAutoCompact(vault.StepAutoCompact(m.state.AutoCompact, -5))
			return m, nil

		case "]":
			m.applyAutoCompact(vault.StepAutoCompact(m.state.AutoCompact, +5))
			return m, nil

		case "a":
			cur := vault.EffectiveAutoCompact(m.state)
			if cur == vault.DefaultAutoCompact {
				m.applyAutoCompact("off")
			} else {
				m.applyAutoCompact(vault.DefaultAutoCompact)
			}
			return m, nil

		case "d":
			if len(m.order) > 0 {
				target := m.order[m.cursor]
				m.confirmDel = target
				m.toast = i18n.T("ui.toast.confirm_del", m.dispEmail(target))
				m.toastStyle = ui.SAmberB
			}
			return m, nil

		case "l":
			m.result = Result{Action: ActionLogin}
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m *model) applyAutoCompact(raw string) {
	// Never touch user shell dotfiles from TUI; persist strictly inside agy-pro state.json.
	norm, _, err := m.vault.SetAutoCompact(raw, "", false)
	if err != nil {
		m.toast = fmt.Sprintf("! %v", err)
		m.toastStyle = ui.SAmber
		return
	}
	m.reload()
	if norm == "off" {
		m.toast = i18n.T("ui.toast.compact_off")
	} else {
		m.toast = i18n.T("ui.toast.compact_set", norm)
	}
	m.toastStyle = ui.SGood
}

func (m model) switchTab(target int) (tea.Model, tea.Cmd) {
	m.tab = target
	m.toast = ""
	switch target {
	case tabSessions:
		m.reloadSessions()
		return m, nil
	case tabUsage:
		if m.usageReport == nil && !m.usageLoading {
			m.usageLoading = true
			return m, scanUsageCmd(m.vault, m.usageScanner, m.usageDesktop, m.usageRange, false, false)
		}
		return m, nil
	case tabColab:
		m.reloadColabCache()
		if !m.colabLoaded && !m.colabLoading && len(m.order) > 0 {
			m.colabLoading = true
			m.toast = i18n.T("ui.toast.colab_refreshing")
			m.toastStyle = ui.SHeadDim
			return m, refreshColabCmd(m.vault, m.agyBin, m.order, false)
		}
		return m, nil
	case tabWeb:
		m.reloadWebCache()
		if !m.webLoading {
			now := float64(time.Now().UnixNano()) / 1e9
			st := m.webStore.LoadState()
			needLive := m.webSnap.HasProfile && webagent.NeedsAutoRefresh(st, now)
			if !m.webLoaded || needLive {
				m.webLoading = true
				if needLive {
					m.toast = i18n.T("ui.toast.web_refreshing")
					m.toastStyle = ui.SHeadDim
				}
				return m, loadWebSnapshotCmd(m.vault, needLive, false)
			}
		}
		return m, nil
	default:
		return m, nil
	}
}

func (m model) runningSessionCount() int {
	n := 0
	for _, s := range m.sessionsList {
		if s.Running {
			n++
		}
	}
	return n
}

func (m model) View() string {
	cardW := m.width - 2
	if cardW > 112 {
		cardW = 112
	}
	if cardW < 64 {
		cardW = 64
	}
	innerW := cardW - 6

	now := float64(time.Now().UnixNano()) / 1e9
	dp := router.SummarizeDualPool(m.order, m.state, m.quotas, now)
	oldestAt := 0.0
	for _, e := range m.order {
		if q := m.quotas[e]; q != nil && q.At > 0 && (oldestAt == 0 || q.At < oldestAt) {
			oldestAt = q.At
		}
	}

	// ---- Header with 4 Tabs: Pool / Open Sessions / Token Usage / Colab ----
	runCnt := m.runningSessionCount()
	sessLabel := i18n.T("ui.tab.open")
	if m.openCount > 0 {
		sessLabel = i18n.T("ui.tab.open_n", m.openCount)
	}
	colabCU, colabBurn, colabVMs, _ := m.colabTotals()
	pillPool := ui.SDim.Render(i18n.T("ui.tab.pool"))
	pillSess := ui.SDim.Render(sessLabel)
	pillUsage := ui.SDim.Render(i18n.T("ui.tab.usage"))
	pillColab := renderColabTabPill(m.tab == tabColab, colabVMs)
	pillWeb := renderWebTabPill(m.tab == tabWeb, m.webSnap)
	switch m.tab {
	case tabPool:
		pillPool = ui.BadgeActive.Render(i18n.T("ui.tab.pool"))
	case tabSessions:
		pillSess = ui.BadgeActive.Render(sessLabel)
	case tabUsage:
		pillUsage = ui.BadgeActive.Render(i18n.T("ui.tab.usage"))
	}

	brandHead := ui.Brand("agy-pro")
	if innerW >= 104 {
		brandHead += " " + ui.SDim.Render("v"+vault.Version)
	}
	leftHead := brandHead + "  " + pillPool + " " + pillSess + " " + pillUsage + " " + pillColab + " " + pillWeb
	var headerLine string
	switch m.tab {
	case tabPool:
		gReadyStyle := ui.SGoodB
		if dp.GeminiReady == 0 {
			gReadyStyle = ui.SRedB
		}
		cReadyStyle := ui.SGoodB
		if dp.ClaudeReady == 0 {
			cReadyStyle = ui.SRedB
		}
		rightHead := gReadyStyle.Render(fmt.Sprintf("G %d/%d", dp.GeminiReady, dp.TotalAccounts)) +
			ui.SDim.Render(" · ") +
			cReadyStyle.Render(fmt.Sprintf("C %d/%d", dp.ClaudeReady, dp.TotalAccounts))
		metaParts := []string{
			ui.SAccent.Render(vault.EffectiveStrategy(m.state)),
			ui.SDim.Render("compact " + vault.DisplayAutoCompact(m.state)),
		}
		if len(m.order) > m.poolPageRows() {
			pEnd := m.poolOffset + m.poolPageRows()
			if pEnd > len(m.order) {
				pEnd = len(m.order)
			}
			metaParts = append(metaParts, ui.SDim.Render(fmt.Sprintf("%d-%d/%d", m.poolOffset+1, pEnd, len(m.order))))
		}
		if m.state.ReservePct > 0 {
			metaParts = append(metaParts, ui.SDim.Render(fmt.Sprintf("reserve %.0f%%", m.state.ReservePct)))
		}
		if m.maskEmails {
			metaParts = append(metaParts, ui.SHeadDim.Render("mask"))
		}
		if oldestAt > 0 {
			cand := append(append([]string(nil), metaParts...), ui.SDim.Render(i18n.T("ui.hdr.quota_age", vault.FmtAge(oldestAt, now))))
			candLine := leftHead + "  " + strings.Join(cand, ui.SDim.Render(" · "))
			if lipgloss.Width(candLine)+lipgloss.Width(rightHead)+2 <= innerW {
				metaParts = cand
			}
		}
		for len(metaParts) > 0 {
			candLine := leftHead + "  " + strings.Join(metaParts, ui.SDim.Render(" · "))
			if lipgloss.Width(candLine)+lipgloss.Width(rightHead)+2 <= innerW {
				break
			}
			metaParts = metaParts[:len(metaParts)-1]
		}
		headerLine = leftHead
		if len(metaParts) > 0 {
			headerLine += "  " + strings.Join(metaParts, ui.SDim.Render(" · "))
		}
		if gap := innerW - lipgloss.Width(headerLine) - lipgloss.Width(rightHead); gap > 1 {
			headerLine += strings.Repeat(" ", gap) + rightHead
		} else {
			headerLine += "  " + rightHead
		}
	case tabSessions:
		scopeTag := i18n.T("ui.scope.open_only")
		if m.showAllSess {
			scopeTag = i18n.T("ui.scope.with_history")
		}
		rightHead := ui.SDim.Render(i18n.T("ui.open_summary", scopeTag, runCnt, m.openCount))
		headerLine = leftHead
		if gap := innerW - lipgloss.Width(leftHead) - lipgloss.Width(rightHead); gap > 1 {
			headerLine += strings.Repeat(" ", gap) + rightHead
		} else {
			headerLine += "  " + rightHead
		}
	case tabUsage:
		rangePills := make([]string, 0, len(usageRangeOrder))
		for _, rk := range usageRangeOrder {
			if rk == m.usageRange {
				rangePills = append(rangePills, ui.SAccentB.Render("["+rk.Label()+"]"))
			} else {
				rangePills = append(rangePills, ui.SDim.Render(rk.Label()))
			}
		}
		rightHead := strings.Join(rangePills, " ")
		headerLine = leftHead
		if gap := innerW - lipgloss.Width(leftHead) - lipgloss.Width(rightHead); gap > 1 {
			headerLine += strings.Repeat(" ", gap) + rightHead
		} else {
			headerLine += "  " + rightHead
		}
	case tabColab:
		rightHead := renderColabRightHead(colabCU, colabBurn, colabVMs)
		headerLine = leftHead
		if gap := innerW - lipgloss.Width(leftHead) - lipgloss.Width(rightHead); gap > 1 {
			headerLine += strings.Repeat(" ", gap) + rightHead
		} else {
			headerLine += "  " + rightHead
		}
	case tabWeb:
		rightHead := renderWebRightHead(m.webSnap)
		headerLine = leftHead
		if gap := innerW - lipgloss.Width(leftHead) - lipgloss.Width(rightHead); gap > 1 {
			headerLine += strings.Repeat(" ", gap) + rightHead
		} else {
			headerLine += "  " + rightHead
		}
	}

	// ---- Body ----
	var body strings.Builder
	body.WriteString(headerLine + "\n")
	body.WriteString(ui.Hairline(innerW) + "\n")

	if m.tab == tabWeb {
		body.WriteString(m.renderWebBody(innerW))
	} else if m.tab == tabColab {
		body.WriteString(m.renderColabBody(innerW))
	} else if m.tab == tabUsage {
		body.WriteString(m.renderUsageBody(innerW))
	} else if m.tab == tabSessions {
		body.WriteString(m.renderSessionsBody(innerW))
	} else if len(m.order) == 0 {
		body.WriteString("\n" + ui.SAmber.Render(i18n.T("ui.pool_empty_hint")) + "\n\n")
	} else {
		compact := innerW < 84
		barW := 8
		if compact {
			barW = 5
		}

		page := m.poolPageRows()
		start := m.poolOffset
		if start < 0 {
			start = 0
		}
		if start >= len(m.order) {
			start = 0
		}
		end := start + page
		if end > len(m.order) {
			end = len(m.order)
		}

		var rows [][]string
		for i := start; i < end; i++ {
			e := m.order[i]
			isSel := i == m.cursor
			isActive := e == m.state.Active
			q := m.quotas[e]
			gOK, _ := router.AccountAvailabilityForPool(e, router.PoolGemini, m.state, m.quotas, now)
			cOK, _ := router.AccountAvailabilityForPool(e, router.PoolClaude, m.state, m.quotas, now)
			gKind := router.PoolStatusKind(e, router.PoolGemini, m.state, m.quotas, now)
			cKind := router.PoolStatusKind(e, router.PoolClaude, m.state, m.quotas, now)
			gCDRem, _ := router.PoolCooldownRemaining(e, router.PoolGemini, m.state, now)
			cCDRem, _ := router.PoolCooldownRemaining(e, router.PoolClaude, m.state, now)

			// Selection + priority + active dot
			ptr := " "
			if isSel {
				ptr = ui.SAccentB.Render("❯")
			}
			dot := ui.SDim.Render("○")
			if isActive {
				dot = ui.SGoodB.Render("●")
			}
			idxCell := fmt.Sprintf("%s %s", ptr, dot)

			shownEmail := m.dispEmail(e)
			emailCell := shownEmail
			switch {
			case isSel:
				emailCell = ui.SAccentB.Render(shownEmail)
			case isActive:
				emailCell = ui.SBold.Render(shownEmail)
			case !gOK && !cOK:
				emailCell = ui.SDim.Render(shownEmail)
			}

			var g5Cell, g7Cell, claudeCell string
			if m.refreshing[e] {
				spin := m.spinner.View() + " " + ui.SDim.Render("probing...")
				g5Cell, g7Cell, claudeCell = spin, ui.SDim.Render("…"), ui.SDim.Render("…")
			} else if q != nil {
				g5Cell = ui.RenderBar(q.H5Used, barW)
				g7Cell = ui.RenderBar(q.D7Used, barW)
				claudeCell = ui.RenderCompactPct(q.C5Used) + ui.SDim.Render("/") + ui.RenderCompactPct(q.C7Used)
			} else {
				g5Cell = ui.RenderBar(nil, barW)
				g7Cell = ui.RenderBar(nil, barW)
				claudeCell = ui.SDim.Render("-/-")
			}
			if !m.refreshing[e] && cCDRem > 0 {
				claudeCell = ui.SAmber.Render("❄" + vault.FmtDuration(cCDRem))
			}

			badge := renderStatusBadge(isActive, gOK, gKind, q, m.state.ReservePct, m.refreshing[e])
			if !m.refreshing[e] {
				if gOK && !cOK {
					if cCDRem > 0 {
						badge += " " + ui.SAmber.Render("C❄"+vault.FmtDuration(cCDRem))
					} else if cKind == "7d" || cKind == "5h" {
						badge += " " + ui.SAmber.Render("C·"+strings.ToUpper(cKind))
					}
				} else if !gOK && cOK {
					if gCDRem > 0 {
						badge = ui.BadgeCooling.Render("G❄"+vault.FmtDuration(gCDRem)) + " " + ui.SGood.Render("C✓")
					} else {
						badge += " " + ui.SGood.Render("C✓")
					}
				}
			}
			if compact {
				rows = append(rows, []string{idxCell, emailCell, g5Cell, g7Cell, badge})
			} else {
				rows = append(rows, []string{idxCell, emailCell, g5Cell, g7Cell, claudeCell, badge})
			}
		}

		// Dual-pool aggregate totals strip
		gSum := ui.SHeadDim.Render("Gemini ") + ui.SGoodB.Render(fmt.Sprintf("%d/%d", dp.GeminiReady, dp.TotalAccounts))
		if dp.GeminiKnown > 0 {
			gSum += ui.SDim.Render(fmt.Sprintf(" (5h Σ%.0f%% · 7d Σ%.0f%%)", dp.Gemini5hSum, dp.Gemini7dSum))
		}
		if dp.GeminiCooling > 0 {
			gSum += " " + ui.SAmber.Render(fmt.Sprintf("❄%d", dp.GeminiCooling))
		}
		cSum := ui.SHeadDim.Render("Claude ") + ui.SGoodB.Render(fmt.Sprintf("%d/%d", dp.ClaudeReady, dp.TotalAccounts))
		if dp.ClaudeKnown > 0 {
			cSum += ui.SDim.Render(fmt.Sprintf(" (5h Σ%.0f%% · 7d Σ%.0f%%)", dp.Claude5hSum, dp.Claude7dSum))
		}
		if dp.ClaudeCooling > 0 {
			cSum += " " + ui.SAmber.Render(fmt.Sprintf("❄%d", dp.ClaudeCooling))
		}
		dualOneLine := "  " + gSum + ui.SDim.Render("   │   ") + cSum
		if lipgloss.Width(dualOneLine) <= innerW {
			body.WriteString(dualOneLine + "\n")
		} else {
			body.WriteString("  " + gSum + "\n  " + cSum + "\n")
		}
		body.WriteString(ui.Hairline(innerW) + "\n")

		if compact {
			headers := []string{"", "ACCOUNT", "GEMINI 5H", "GEMINI 7D", "STATUS"}
			aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft}
			body.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 1))
		} else {
			headers := []string{"", "ACCOUNT", "GEMINI 5H", "GEMINI 7D", "CLAUDE", "STATUS"}
			aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignLeft}
			body.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 1))
		}
		body.WriteByte('\n')

		// ---- Selected Account Detail Strip ----
		selEmail := m.order[m.cursor]
		body.WriteString(ui.Hairline(innerW) + "\n")
		body.WriteString(m.renderDetailStrip(selEmail, now, innerW))
	}

	// ---- Toast Feedback ----
	if m.toast != "" {
		body.WriteString("\n" + m.toastStyle.Render(m.toast))
	} else if m.tab == tabPool && len(m.refreshing) > 0 {
		body.WriteString("\n" + m.spinner.View() + " " + ui.SHeadDim.Render(i18n.T("ui.probing_n", len(m.refreshing))))
	}

	card := ui.RenderCard(body.String(), cardW, ui.ColorRule)

	// ---- Footer Keybinds ----
	var keys []string
	switch m.tab {
	case tabWeb:
		keys = []string{
			ui.KeyHint("tab/1-5", i18n.T("ui.key.tabs")),
			ui.KeyHint("↑↓", i18n.T("ui.key.select")),
			ui.KeyHint("s", i18n.T("ui.key.set_active")),
			ui.KeyHint("b", i18n.T("ui.key.strategy")),
			ui.KeyHint("l/a", i18n.T("ui.key.web_login_add")),
			ui.KeyHint("r", i18n.T("ui.key.web_refresh")),
			ui.KeyHint("u", i18n.T("ui.key.web_rollback")),
			ui.KeyHint("m", i18n.T("ui.key.mask")),
			ui.KeyHint("q", i18n.T("ui.key.quit")),
		}
	case tabColab:
		keys = []string{
			ui.KeyHint("tab/1-5", i18n.T("ui.key.tabs")),
			ui.KeyHint("↑↓", i18n.T("ui.key.select")),
			ui.KeyHint("r", i18n.T("ui.key.refresh")),
			ui.KeyHint("x", i18n.T("ui.key.colab_stop_one")),
			ui.KeyHint("X", i18n.T("ui.key.colab_stop_all")),
			ui.KeyHint("m", i18n.T("ui.key.mask")),
			ui.KeyHint("g", i18n.T("ui.key.lang")),
			ui.KeyHint("q", i18n.T("ui.key.quit")),
		}
	case tabUsage:
		keys = []string{
			ui.KeyHint("tab/1-5", i18n.T("ui.key.tabs")),
			ui.KeyHint("←/→/t", i18n.T("ui.key.range")),
			ui.KeyHint("v", i18n.T("ui.key.usage_view")),
			ui.KeyHint("↑↓", i18n.T("ui.key.pick_sess")),
			ui.KeyHint("enter", i18n.T("ui.key.resume_cur")),
			ui.KeyHint("ctrl+n", i18n.T("ui.key.resume_next")),
			ui.KeyHint("r", i18n.T("ui.key.rescan")),
			ui.KeyHint("g", i18n.T("ui.key.lang")),
			ui.KeyHint("q", i18n.T("ui.key.quit")),
		}
	case tabSessions:
		keys = []string{
			ui.KeyHint("tab/1-5", i18n.T("ui.key.tabs")),
			ui.KeyHint("↑↓", i18n.T("ui.key.select")),
			ui.KeyHint("a", i18n.T("ui.key.scope_open_hist")),
			ui.KeyHint("f", i18n.T("ui.key.sess_files")),
			ui.KeyHint("e", i18n.T("ui.key.sess_export")),
			ui.KeyHint("enter", i18n.T("ui.key.resume_cur")),
			ui.KeyHint("ctrl+n", i18n.T("ui.key.resume_next")),
			ui.KeyHint("r", i18n.T("ui.key.refresh")),
			ui.KeyHint("m", i18n.T("ui.key.mask")),
			ui.KeyHint("g", i18n.T("ui.key.lang")),
			ui.KeyHint("q", i18n.T("ui.key.quit")),
		}
	default:
		keys = []string{
			ui.KeyHint("tab/1-5", i18n.T("ui.key.tabs")),
			ui.KeyHint("↑↓", i18n.T("ui.key.select")),
			ui.KeyHint("enter", i18n.T("ui.key.launch")),
			ui.KeyHint("s", i18n.T("ui.key.set_active")),
			ui.KeyHint("r/R", i18n.T("ui.key.refresh_all_one")),
			ui.KeyHint("J/K", i18n.T("ui.key.reorder")),
			ui.KeyHint("b", i18n.T("ui.key.strategy")),
			ui.KeyHint("+/-", i18n.T("ui.key.reserve")),
			ui.KeyHint("[/]/a", i18n.T("ui.key.compact")),
			ui.KeyHint("c", i18n.T("ui.key.clear_cd")),
			ui.KeyHint("l/d", i18n.T("ui.key.login_rm")),
			ui.KeyHint("m", i18n.T("ui.key.mask")),
			ui.KeyHint("g", i18n.T("ui.key.lang")),
			ui.KeyHint("q", i18n.T("ui.key.quit")),
		}
	}
	sep := ui.SDim.Render("  ·  ")
	sepW := lipgloss.Width(sep)
	var footerLines []string
	curLine := "  "
	curW := 2
	for _, k := range keys {
		kw := lipgloss.Width(k)
		if curW > 2 && curW+sepW+kw > cardW {
			footerLines = append(footerLines, curLine)
			curLine = "  " + k
			curW = 2 + kw
		} else {
			if curW > 2 {
				curLine += sep
				curW += sepW
			}
			curLine += k
			curW += kw
		}
	}
	if curW > 2 {
		footerLines = append(footerLines, curLine)
	}
	footer := strings.Join(footerLines, "\n")

	return "\n" + card + "\n" + footer + "\n"
}

func shortAccountLabel(email string, masked bool) string {
	if email == "" {
		return "native"
	}
	shown := ui.DisplayEmail(email, masked)
	if local, _, ok := strings.Cut(shown, "@"); ok && local != "" {
		return local
	}
	return shown
}

func renderContextCell(tokens int64) string {
	if tokens <= 0 {
		return ui.SDim.Render("-")
	}
	txt := sessions.FmtContextTokens(tokens)
	switch {
	case tokens >= 750_000:
		return ui.SRed.Render(txt)
	case tokens >= 500_000:
		return ui.SAmber.Render(txt)
	default:
		return ui.SHeadDim.Render(txt)
	}
}

func formatSessionStatsSummary(s sessions.Session) string {
	var parts []string
	if s.Turns > 0 {
		parts = append(parts, i18n.T("ui.sessions.stat_turns", s.Turns))
	}
	parts = append(parts, i18n.T("ui.sessions.steps", s.Steps))
	if s.Compacts > 0 {
		parts = append(parts, ui.SAmber.Render(i18n.T("ui.sessions.stat_cmp", s.Compacts)))
	}
	if s.ContextTokens > 0 {
		parts = append(parts, i18n.T("ui.sessions.stat_ctx", renderContextCell(s.ContextTokens)))
	}
	if s.Model != "" {
		parts = append(parts, i18n.T("ui.sessions.stat_model", ui.SHeadDim.Render(s.Model)))
	}
	if s.Subagents > 0 {
		parts = append(parts, ui.SAccent.Render(i18n.T("ui.sessions.stat_sub", s.Subagents)))
	}
	if sz := sessions.SessionDiskUsage("", s.ID); sz >= 100_000 {
		parts = append(parts, ui.SDim.Render(i18n.T("ui.sessions.stat_disk", sessions.FmtBytes(sz))))
	}
	return strings.Join(parts, ui.SDim.Render(" · "))
}

func (m model) renderSessionsBody(innerW int) string {
	if len(m.sessionsList) == 0 {
		if !m.showAllSess {
			return "\n" + ui.SAmber.Render(i18n.T("ui.sessions.empty_open")) + "\n"
		}
		return "\n" + ui.SAmber.Render(i18n.T("ui.sessions.empty_all")) + "\n"
	}
	var b strings.Builder
	now := time.Now()
	page := m.sessionPageRows()
	end := m.sessOffset + page
	if end > len(m.sessionsList) {
		end = len(m.sessionsList)
	}

	showWS := innerW >= 92
	wsColW := 20
	if !showWS {
		wsColW = 0
	}
	showAcct := innerW >= 78
	acctColW := 13
	if !showAcct {
		acctColW = 0
	}
	showCtx := innerW >= 68
	ctxColW := 7
	if !showCtx {
		ctxColW = 0
	}
	titleMaxW := innerW - 32 - wsColW - acctColW - ctxColW
	if titleMaxW < 16 {
		titleMaxW = 16
	}

	var rows [][]string
	for idx := m.sessOffset; idx < end; idx++ {
		s := m.sessionsList[idx]
		isSel := idx == m.sessCursor

		ptr := " "
		if isSel {
			ptr = ui.SAccentB.Render("❯")
		}
		var stCell string
		switch {
		case s.Open && s.Running:
			stCell = ui.SGoodB.Render(m.spinner.View() + " " + i18n.T("ui.sessions.state_running"))
		case s.Open:
			stCell = ui.SHeadDim.Render(i18n.T("ui.sessions.state_open"))
		default:
			stCell = ui.SDim.Render(i18n.T("ui.sessions.state_history"))
		}

		title := ui.Truncate(s.Title, titleMaxW)
		if isSel {
			title = ui.SAccentB.Render(title)
		} else if s.Running {
			title = ui.SBold.Render(title)
		} else if !s.Open {
			title = ui.SDim.Render(title)
		}

		live, hasLive := m.liveMeta[s.ID]
		acctCell := ui.SDim.Render("-")
		if s.Surface == sessions.SurfaceDesktop {
			acctCell = ui.SAccent.Render("app")
		} else if s.Open {
			if hasLive {
				acctCell = ui.SGood.Render(ui.Truncate(shortAccountLabel(live.Email, m.maskEmails), acctColW))
			} else {
				acctCell = ui.SDim.Render("native")
			}
		}

		stepsCell := ui.SDim.Render(i18n.T("ui.sessions.steps", s.Steps))
		cmpCell := ui.SDim.Render("-")
		if s.Compacts > 0 {
			cmpCell = ui.SAmber.Render(i18n.T("ui.sessions.compacts", s.Compacts))
		}
		ageCell := ui.SDim.Render(sessions.FmtRelativeTime(s.ModifiedAt, now))
		row := []string{ptr, stCell, title}
		if showAcct {
			row = append(row, acctCell)
		}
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

	headers := []string{"", "STATE", "SESSION"}
	aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignLeft}
	if showAcct {
		headers = append(headers, "ACCOUNT")
		aligns = append(aligns, ui.AlignLeft)
	}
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
	b.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 2))
	b.WriteByte('\n')

	sel := m.sessionsList[m.sessCursor]
	b.WriteString(ui.Hairline(innerW) + "\n")
	idShort := sel.ID
	if len(idShort) > 8 {
		idShort = idShort[:8]
	}
	var metaParts []string
	if live, ok := m.liveMeta[sel.ID]; ok {
		if live.TTY != "" {
			metaParts = append(metaParts, i18n.T("ui.sessions.detail_tty", live.TTY))
		}
		if live.Email != "" {
			metaParts = append(metaParts, i18n.T("ui.sessions.detail_acct", m.dispEmail(live.Email)))
		}
	} else if sel.Open {
		metaParts = append(metaParts, i18n.T("ui.sessions.detail_presence"))
	}
	metaParts = append(metaParts, "ID "+idShort)
	dirLabel := i18n.T("ui.sessions.detail_dir")
	rightMeta := ui.SDim.Render("  ·  " + strings.Join(metaParts, "  ·  "))
	wsMax := innerW - lipgloss.Width(dirLabel) - lipgloss.Width(rightMeta)
	if wsMax < 12 {
		wsMax = 12
	}
	line1 := ui.SHeadDim.Render(dirLabel) + ui.SDim.Render(ui.Truncate(sel.PrimaryWorkspace(m.homeDir), wsMax)) + rightMeta
	lineStats := ui.SHeadDim.Render(i18n.T("ui.sessions.detail_stats")) + ui.SDim.Render(formatSessionStatsSummary(sel))
	prev := sel.Preview
	if prev == "" {
		prev = sel.Title
	}
	line2 := ui.SHeadDim.Render(i18n.T("ui.sessions.detail_preview")) + ui.SDim.Render(ui.Truncate(prev, innerW-8))
	b.WriteString(line1 + "\n" + lineStats + "\n" + line2)

	if m.showSessFiles {
		art, ok := m.sessFilesCache[sel.ID]
		if !ok {
			if loaded, err := sessions.InspectSessionFiles(sel.SurfaceDir(), sel.ID); err == nil {
				art = loaded
			}
		}
		b.WriteString("\n" + ui.Hairline(innerW) + "\n")
		var mod []sessions.TouchedFile
		for _, tf := range art.TouchedFiles {
			if tf.Modified() {
				mod = append(mod, tf)
			}
		}
		b.WriteString(ui.SHead.Render(i18n.T("ui.sessions.files_panel", len(mod), len(art.Artifacts))) + "\n")
		if len(mod) == 0 && len(art.Artifacts) == 0 {
			b.WriteString("  " + ui.SDim.Render(i18n.T("export.files_empty")))
		} else {
			maxShow := 6
			if len(mod) < maxShow {
				maxShow = len(mod)
			}
			for i := 0; i < maxShow; i++ {
				tf := mod[i]
				disp := tf.Path
				if m.homeDir != "" && strings.HasPrefix(disp, m.homeDir+string(os.PathSeparator)) {
					disp = "~" + disp[len(m.homeDir):]
				}
				b.WriteString(fmt.Sprintf("  %s %s %s\n",
					ui.SGood.Render("M"),
					ui.Truncate(disp, innerW-22),
					ui.SDim.Render(fmt.Sprintf("(%de/%dw)", tf.Edits, tf.Writes))))
			}
			if len(mod) > maxShow {
				b.WriteString("  " + ui.SDim.Render(fmt.Sprintf("… +%d more", len(mod)-maxShow)) + "\n")
			}
			for i := 0; i < len(art.Artifacts) && i < 3; i++ {
				b.WriteString("  " + ui.SAccent.Render("✦ ") + filepath.Base(art.Artifacts[i]) + "\n")
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m model) renderDetailStrip(email string, now float64, width int) string {
	acct := m.accounts[email]
	q := m.quotas[email]

	var resetParts []string
	if q != nil {
		if q.H5Reset > 0 {
			resetParts = append(resetParts, "G5h ↻ "+vault.FmtLocalTime(q.H5Reset))
		}
		if q.D7Reset > 0 {
			resetParts = append(resetParts, "G7d ↻ "+vault.FmtLocalTime(q.D7Reset))
		}
		if q.C5Reset > 0 && q.C5Used != nil && *q.C5Used > 0 {
			resetParts = append(resetParts, "C5h ↻ "+vault.FmtLocalTime(q.C5Reset))
		}
		if q.C7Reset > 0 && q.C7Used != nil && *q.C7Used > 0 {
			resetParts = append(resetParts, "C7d ↻ "+vault.FmtLocalTime(q.C7Reset))
		}
	}
	line1 := ui.SHeadDim.Render(i18n.T("ui.detail.reset_label")) + ui.SDim.Render(i18n.T("ui.detail.reset_empty"))
	if len(resetParts) > 0 {
		line1 = ui.SHeadDim.Render(i18n.T("ui.detail.reset_label")) + ui.SDim.Render(strings.Join(resetParts, "  ·  "))
	}

	tokInfo := ui.SDim.Render(i18n.T("ui.detail.tok_unknown"))
	if acct != nil {
		if meta, err := vault.ReadTokenMeta(acct.TokenFile); err == nil {
			if meta.HasRefresh {
				if meta.Expiry > now {
					tokInfo = ui.SGood.Render(i18n.T("ui.detail.tok_ok")) + ui.SDim.Render(i18n.T("ui.detail.tok_access_rem", vault.FmtDuration(meta.Expiry-now)))
				} else {
					tokInfo = ui.SGood.Render(i18n.T("ui.detail.tok_ok")) + ui.SDim.Render(i18n.T("ui.detail.tok_silent_renew"))
				}
			} else {
				tokInfo = ui.SRed.Render(i18n.T("ui.detail.tok_missing_refresh"))
			}
		}
	}
	var cdParts []string
	if cd := m.state.Cooldowns[email]; cd != nil && cd.Until > now {
		cdParts = append(cdParts, i18n.T("ui.detail.cooling_rem", vault.FmtDuration(cd.Until-now), cd.Reason))
	}
	if m.state.PoolCooldowns != nil {
		if pm := m.state.PoolCooldowns[email]; pm != nil {
			if cd := pm[string(router.PoolGemini)]; cd != nil && cd.Until > now {
				cdParts = append(cdParts, "G❄ "+vault.FmtDuration(cd.Until-now)+" ("+cd.Reason+")")
			}
			if cd := pm[string(router.PoolClaude)]; cd != nil && cd.Until > now {
				cdParts = append(cdParts, "C❄ "+vault.FmtDuration(cd.Until-now)+" ("+cd.Reason+")")
			}
		}
	}
	if len(cdParts) > 0 {
		tokInfo += "  " + ui.SAmber.Render(strings.Join(cdParts, " · "))
	} else if q != nil && q.Error != "" {
		tokInfo += "  " + ui.SAmber.Render("! "+q.Error)
	}
	line2 := ui.SHeadDim.Render(i18n.T("ui.detail.cred_label")) + tokInfo
	_ = width
	return line1 + "\n" + line2
}

func renderStatusBadge(isActive, ok bool, kind string, q *vault.Quota, reservePct float64, refreshing bool) string {
	if refreshing {
		return ui.SHeadDim.Render("SYNC")
	}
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

// Run launches the interactive BubbleTea dashboard and returns the chosen follow-up action.
func Run(v *vault.Vault, agyBin string, forceMask bool) (Result, error) {
	m := newModel(v, agyBin)
	if forceMask {
		m.maskEmails = true
	}
	p := tea.NewProgram(m, tea.WithAltScreen())
	final, err := p.Run()
	if err != nil {
		return Result{Action: ActionNone}, err
	}
	fm, ok := final.(model)
	if !ok {
		return Result{Action: ActionNone}, nil
	}
	return fm.result, nil
}
