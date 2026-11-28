package runner

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Tiggy-Chan/agy-pro/internal/ui"
)

type TabState int

const (
	TabIdle TabState = iota
	TabRunning
	TabWaiting
	TabSwitching
)

var tabSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const (
	tabIdlePrefix         = "✦"
	tabWaitingPrefix      = "⏸"
	tabSwitchingPrefix    = "↻"
	tabTitleMaxCols       = 28
	tabHighContextMinPct  = 75
)

// TabTitleSync updates the terminal window/tab title via OSC 0 (\x1b]0;...\x07)
// without wrapping agy in a PTY proxy, and cleanly restores the prior title on exit.
type TabTitleSync struct {
	w             io.Writer
	enabled       bool
	pushed        bool
	fallbackTitle string
	customTitle   string
	baselineDB    string
	hasBaseline   bool
	currentTitle  string
	state         TabState
	contextPct    int
	frame         int
	lastEmitted   string
}

func NewTabTitleSync(w io.Writer, isTTY bool, customTitle, fallbackTitle string) *TabTitleSync {
	enabled := isTTY && w != nil &&
		os.Getenv("AGY_PRO_NO_TITLE") != "1" &&
		!strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")

	s := &TabTitleSync{
		w:             w,
		enabled:       enabled,
		fallbackTitle: sanitizeTabTitle(fallbackTitle),
		customTitle:   sanitizeTabTitle(customTitle),
	}
	if s.fallbackTitle == "" {
		s.fallbackTitle = "agy"
	}
	if s.customTitle != "" {
		s.currentTitle = s.customTitle
	} else {
		s.currentTitle = s.fallbackTitle
	}
	return s
}

func sanitizeTabTitle(raw string) string {
	raw = strings.ToValidUTF8(raw, "")
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			// Never emit C0, DEL, or C1 control bytes inside OSC 0
			continue
		default:
			b.WriteRune(r)
		}
	}
	clean := strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
	if clean == "" {
		return ""
	}
	return ui.Truncate(clean, tabTitleMaxCols)
}

func (s *TabTitleSync) ensurePushed() {
	if !s.pushed {
		// Always push the terminal's existing title BEFORE our first OSC 0 write.
		_, _ = s.w.Write([]byte("\x1b[22;0t"))
		s.pushed = true
	}
}

func (s *TabTitleSync) Start() {
	if s == nil || !s.enabled {
		return
	}
	s.ensurePushed()
	s.emitIfChanged()
}

// Update syncs the tab title and live run status from conversation_summaries.db.
// If the user passed --title at launch, it stays pinned until the conversation title changes
// in the DB (e.g. via `/rename <name>` inside agy), at which point the new title takes over.
func (s *TabTitleSync) Update(dbTitle, dbPreview string, running bool) {
	if s == nil || !s.enabled {
		return
	}
	cleanDB := sanitizeTabTitle(dbTitle)
	cleanPrev := sanitizeTabTitle(dbPreview)

	if s.customTitle != "" {
		if !s.hasBaseline {
			if cleanDB != "" {
				s.baselineDB = cleanDB
				s.hasBaseline = true
			}
		} else if cleanDB != "" && cleanDB != s.baselineDB {
			// User renamed the conversation via /rename (or switched sessions): follow live title.
			s.customTitle = ""
			s.currentTitle = cleanDB
		}
	}

	if s.customTitle == "" {
		switch {
		case cleanDB != "":
			s.currentTitle = cleanDB
		case cleanPrev != "":
			s.currentTitle = cleanPrev
		default:
			s.currentTitle = s.fallbackTitle
		}
	}

	if running {
		if s.state != TabRunning && s.state != TabWaiting {
			s.state = TabRunning
			s.frame = 0
		}
	} else {
		s.state = TabIdle
	}
	s.emitIfChanged()
}

// SetWaiting toggles the paused-for-user indicator (`⏸ <title>`) while waiting on
// an approval gate or ask_question prompt.
func (s *TabTitleSync) SetWaiting(waiting bool) {
	if s == nil || !s.enabled {
		return
	}
	if waiting {
		if s.state != TabSwitching {
			s.state = TabWaiting
			s.emitIfChanged()
		}
		return
	}
	if s.state == TabWaiting {
		s.state = TabRunning
		s.emitIfChanged()
	}
}

// TickSpinner advances the braille spinner frame smoothly while running (no-op when idle).
func (s *TabTitleSync) TickSpinner() {
	if s == nil || !s.enabled || s.state != TabRunning {
		return
	}
	s.frame = (s.frame + 1) % len(tabSpinnerFrames)
	s.emitIfChanged()
}

// OnConversationSwitch clears any launch-time --title pin when the user switches sessions in-place.
func (s *TabTitleSync) OnConversationSwitch() {
	if s == nil {
		return
	}
	s.customTitle = ""
	s.hasBaseline = false
	s.baselineDB = ""
	s.contextPct = 0
}

// ContextWindowForModel returns the approximate context window size for common agy models.
func ContextWindowForModel(model string) int64 {
	low := strings.ToLower(strings.TrimSpace(model))
	if strings.Contains(low, "claude") && !strings.Contains(low, "1m") {
		return 200_000
	}
	return 1_000_000
}

// SetContext updates the live context utilization percentage for the terminal tab badge.
// Percentages below 75% emit zero suffix to keep tab titles clean and uncluttered.
func (s *TabTitleSync) SetContext(tokens int64, model string) {
	if s == nil || !s.enabled {
		return
	}
	pct := 0
	if tokens > 0 {
		win := ContextWindowForModel(model)
		pct = int(tokens * 100 / win)
		if pct > 99 {
			pct = 99
		}
	}
	if pct < tabHighContextMinPct {
		pct = 0
	}
	if pct == s.contextPct {
		return
	}
	s.contextPct = pct
	s.emitIfChanged()
}

// SetSwitching displays a brief account-switch indicator during 429 failover.
func (s *TabTitleSync) SetSwitching() {
	if s == nil || !s.enabled {
		return
	}
	s.state = TabSwitching
	s.emitIfChanged()
}

func (s *TabTitleSync) CurrentTitle() string {
	if s == nil {
		return ""
	}
	if s.currentTitle != "" {
		return s.currentTitle
	}
	return s.fallbackTitle
}

func (s *TabTitleSync) formatted() string {
	title := s.currentTitle
	if title == "" {
		title = s.fallbackTitle
	}
	suffix := ""
	if s.contextPct >= tabHighContextMinPct && s.state != TabSwitching {
		suffix = fmt.Sprintf(" [%d%%]", s.contextPct)
		maxTitle := tabTitleMaxCols - len(suffix)
		if maxTitle < 12 {
			maxTitle = 12
		}
		title = ui.Truncate(title, maxTitle)
	}
	switch s.state {
	case TabRunning:
		return tabSpinnerFrames[s.frame%len(tabSpinnerFrames)] + " " + title + suffix
	case TabWaiting:
		return tabWaitingPrefix + " " + title + suffix
	case TabSwitching:
		return tabSwitchingPrefix + " " + title
	default:
		return tabIdlePrefix + " " + title + suffix
	}
}

func (s *TabTitleSync) emitIfChanged() {
	txt := s.formatted()
	if txt == s.lastEmitted {
		return
	}
	s.ensurePushed()
	s.lastEmitted = txt
	// Single atomic write (<120 bytes) so kernel TTY lock serializes cleanly against child output.
	_, _ = s.w.Write([]byte("\x1b]0;" + txt + "\x07"))
}

func (s *TabTitleSync) Restore() {
	if s == nil || !s.enabled || !s.pushed {
		return
	}
	s.pushed = false
	s.lastEmitted = ""
	// Clear OSC 0 first as a fallback for terminals without xterm title-stack support
	// (e.g. macOS Terminal.app, tmux), then pop the saved title on terminals that support it.
	_, _ = s.w.Write([]byte("\x1b]0;\x07\x1b[23;0t"))
}
