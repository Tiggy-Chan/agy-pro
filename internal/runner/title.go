package runner

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"unicode/utf8"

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
	// Default crisp four-point star ('✦', U+2726) for modern UTF-8-first terminals
	// (GNOME Terminal/VTE, Konsole, Kitty, Ghostty, WezTerm, Alacritty, iTerm2,
	// VS Code, Windows Terminal, etc.).
	tabIdlePrefix = "✦"
	// Fallback 4-sided diamond ('⬥', U+2B25 = UTF-8 E2 AC A5, zero 0x9C and zero
	// 0x80..0x9F C1 bytes) ONLY for legacy 8-bit C1 terminals like macOS Terminal.app.
	tabIdlePrefixC1Safe  = "⬥"
	tabWaitingPrefix     = "⏸"
	tabSwitchingPrefix   = "↻"
	tabTitleMaxCols      = 28
	tabHighContextMinPct = 75
)

// isC1UnsafeTerminal reports whether the current terminal is known to misparse raw
// UTF-8 continuation byte 0x9C inside OSC 0 sequences as an 8-bit C1 String Terminator
// (ST) — most notably macOS Terminal.app (TERM_PROGRAM=Apple_Terminal).
func isC1UnsafeTerminal() bool {
	tp := strings.TrimSpace(os.Getenv("TERM_PROGRAM"))
	if strings.EqualFold(tp, "Apple_Terminal") {
		return true
	}
	// On macOS without an explicit modern UTF-8 terminal identifier, err on the safe side.
	if runtime.GOOS == "darwin" && tp == "" &&
		os.Getenv("KITTY_WINDOW_ID") == "" &&
		os.Getenv("GHOSTTY_RESOURCES_DIR") == "" &&
		os.Getenv("WEZTERM_PANE") == "" &&
		os.Getenv("ALACRITTY_SOCKET") == "" &&
		os.Getenv("ALACRITTY_WINDOW_ID") == "" &&
		os.Getenv("TMUX") == "" {
		return true
	}
	return false
}

// TabTitleSync tracks the active session title & run state and updates the terminal
// window/tab title cleanly:
//   - Windows: out-of-band Win32 SetConsoleTitleW (0 bytes on stdout/ConPTY).
//   - POSIX: single atomic OSC 0 write gated by TIOCOUTQ == 0 backpressure check while
//     child `agy` is active, plus automatic 0x9C stripping on macOS Terminal.app.
//   - Users can pause mid-session updates via AGY_PRO_LIVE_TITLE=0 or disable via AGY_PRO_NO_TITLE=1.
type TabTitleSync struct {
	w             io.Writer
	backend       *platformTitleBackend
	enabled       bool
	liveWrites    bool
	c1Unsafe      bool
	childActive   bool
	writesPaused  bool
	pushed        bool
	ttyQueuedFn   func(io.Writer) int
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

	// Live tab title & spinner updates are ON by default; set AGY_PRO_LIVE_TITLE=0/false to pause mid-session writes.
	liveEnv := strings.TrimSpace(os.Getenv("AGY_PRO_LIVE_TITLE"))
	liveWrites := !(liveEnv == "0" || strings.EqualFold(liveEnv, "false"))

	s := &TabTitleSync{
		w:             w,
		backend:       newPlatformTitleBackend(w),
		enabled:       enabled,
		liveWrites:    liveWrites,
		c1Unsafe:      isC1UnsafeTerminal(),
		ttyQueuedFn:   ttyOutputQueued,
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
		if s.backend != nil && s.backend.Save() {
			s.pushed = true
			return
		}
		// Always push the terminal's existing title BEFORE our first OSC 0 write.
		_, _ = s.w.Write([]byte("\x1b[22;0t"))
		s.pushed = true
	}
}

// LiveWritesEnabled reports whether continuous mid-session tab spinner/title updates are active.
func (s *TabTitleSync) LiveWritesEnabled() bool {
	return s != nil && s.enabled && s.liveWrites
}

// SetChildActive informs TabTitleSync whether child `agy` currently owns the TTY.
// When AGY_PRO_LIVE_TITLE=0 is set, OSC 0 writes pause while child is active; otherwise
// live updates continue safely with TIOCOUTQ backpressure gating (or Win32 out-of-band API).
func (s *TabTitleSync) SetChildActive(active bool) {
	if s == nil {
		return
	}
	s.childActive = active
	if active && !s.liveWrites {
		s.writesPaused = true
		return
	}
	s.writesPaused = false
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

// SetRunning updates only the running/idle state while preserving the current title.
func (s *TabTitleSync) SetRunning(running bool) {
	if s == nil || !s.enabled {
		return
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

// claudeMajorVersion extracts the primary major version (e.g. 3, 4, 5) from a
// lowercased Claude model ID, ignoring dates (e.g. @20250929, -20241022).
func claudeMajorVersion(low string) int {
	if idx := strings.Index(low, "claude"); idx >= 0 {
		low = low[idx:]
	}
	base, _, _ := strings.Cut(low, "@")
	parts := strings.FieldsFunc(base, func(r rune) bool {
		return r == '-' || r == '.' || r == '_' || r == '/'
	})
	for _, p := range parts {
		if len(p) == 0 || len(p) > 2 {
			continue
		}
		v := 0
		digits := true
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				digits = false
				break
			}
			v = v*10 + int(p[i]-'0')
		}
		if digits && v > 0 {
			return v
		}
	}
	return 0
}

// ContextWindowForModel returns the approximate context window size for common agy models.
// Claude 5+ (e.g. claude-opus-5-5-high, claude-sonnet-5-5-high) and explicit -1m variants
// use a 1M context window, whereas legacy Claude <=4 models default to 200K.
func ContextWindowForModel(model string) int64 {
	low := strings.ToLower(strings.TrimSpace(model))
	if strings.Contains(low, "claude") && !strings.Contains(low, "1m") {
		if claudeMajorVersion(low) < 5 {
			return 200_000
		}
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

func containsOSCUnsafeByte(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == 0x1b || b == 0x07 || b == 0x9c {
			return true
		}
	}
	return false
}

func stripOSCUnsafeRunes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	var buf [utf8.UTFMax]byte
	for _, r := range s {
		n := utf8.EncodeRune(buf[:], r)
		unsafe := false
		for i := 0; i < n; i++ {
			if buf[i] == 0x1b || buf[i] == 0x07 || buf[i] == 0x9c {
				unsafe = true
				break
			}
		}
		if !unsafe {
			b.Write(buf[:n])
		}
	}
	return strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
}

func (s *TabTitleSync) oscSafeTitle(title string) string {
	if !s.c1Unsafe || !containsOSCUnsafeByte(title) {
		return title
	}
	if s.fallbackTitle != "" && !containsOSCUnsafeByte(s.fallbackTitle) {
		return s.fallbackTitle
	}
	if stripped := stripOSCUnsafeRunes(title); stripped != "" {
		return stripped
	}
	return "agy"
}

func (s *TabTitleSync) formatted() string {
	title := s.currentTitle
	if title == "" {
		title = s.fallbackTitle
	}
	title = s.oscSafeTitle(title)
	suffix := ""
	if s.contextPct >= tabHighContextMinPct && s.state != TabSwitching {
		suffix = fmt.Sprintf(" [%d%%]", s.contextPct)
		maxTitle := tabTitleMaxCols - len(suffix)
		if maxTitle < 12 {
			maxTitle = 12
		}
		title = ui.Truncate(title, maxTitle)
	}
	idleGlyph := tabIdlePrefix
	if s.c1Unsafe {
		idleGlyph = tabIdlePrefixC1Safe
	}
	var out string
	switch s.state {
	case TabRunning:
		out = tabSpinnerFrames[s.frame%len(tabSpinnerFrames)] + " " + title + suffix
	case TabWaiting:
		out = tabWaitingPrefix + " " + title + suffix
	case TabSwitching:
		out = tabSwitchingPrefix + " " + title
	default:
		out = idleGlyph + " " + title + suffix
	}
	if s.c1Unsafe && containsOSCUnsafeByte(out) {
		out = stripOSCUnsafeRunes(out)
	}
	return out
}

func (s *TabTitleSync) emitIfChanged() {
	if s.writesPaused {
		return
	}
	txt := s.formatted()
	if txt == "" || txt == s.lastEmitted {
		return
	}
	if s.backend != nil {
		s.ensurePushed()
		if s.backend.Set(txt) {
			s.lastEmitted = txt
			return
		}
	}
	// When child `agy` is actively saturating the PTY output buffer (TIOCOUTQ > 0),
	// defer this write cleanly until the next tick after the buffer drains.
	if s.childActive && s.ttyQueuedFn != nil && s.ttyQueuedFn(s.w) > 0 {
		return
	}
	s.ensurePushed()
	s.lastEmitted = txt
	_, _ = s.w.Write([]byte("\x1b]0;" + txt + "\x07"))
}

func (s *TabTitleSync) Restore() {
	if s == nil || !s.enabled || !s.pushed {
		return
	}
	s.childActive = false
	s.writesPaused = false
	s.pushed = false
	s.lastEmitted = ""
	if s.backend != nil && s.backend.Restore() {
		return
	}
	// Clear OSC 0 first as a fallback for terminals without xterm title-stack support
	// (e.g. macOS Terminal.app, tmux), then pop the saved title on terminals that support it.
	_, _ = s.w.Write([]byte("\x1b]0;\x07\x1b[23;0t"))
}
