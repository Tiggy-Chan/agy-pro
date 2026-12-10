package runner

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestTabTitleSyncLifecycleSpinnerAndRename(t *testing.T) {
	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("AGY_PRO_LIVE_TITLE", "")
	t.Setenv("TERM_PROGRAM", "iTerm.app")
	t.Setenv("TERM", "xterm-256color")

	var buf bytes.Buffer
	s := NewTabTitleSync(&buf, true, "", "my-project")
	s.Start()

	got := buf.String()
	if !strings.Contains(got, "\x1b[22;0t") || !strings.Contains(got, "\x1b]0;✦ my-project\x07") {
		t.Fatalf("expected title push + idle four-point star fallback title, got %q", got)
	}

	// Repeated idle update with same title must emit ZERO extra bytes
	buf.Reset()
	s.Update("", "", false)
	if buf.Len() != 0 {
		t.Fatalf("expected zero redundant writes when unchanged, got %q", buf.String())
	}

	// Running state animates braille spinner frames by default even while child is active
	s.SetChildActive(true)
	buf.Reset()
	s.Update("测试会话", "", true)
	if buf.String() != "\x1b]0;⠋ 测试会话\x07" {
		t.Fatalf("expected first spinner frame, got %q", buf.String())
	}
	buf.Reset()
	s.TickSpinner()
	if buf.String() != "\x1b]0;⠙ 测试会话\x07" {
		t.Fatalf("expected second spinner frame, got %q", buf.String())
	}

	// Completing turn settles back to four-point star and TickSpinner becomes a no-op
	buf.Reset()
	s.Update("测试会话", "", false)
	if buf.String() != "\x1b]0;✦ 测试会话\x07" {
		t.Fatalf("expected idle four-point star prefix on completion, got %q", buf.String())
	}
	// SetRunning toggles running/idle without overwriting the existing title
	buf.Reset()
	s.SetRunning(true)
	if buf.String() != "\x1b]0;⠋ 测试会话\x07" {
		t.Fatalf("expected SetRunning(true) to preserve existing title, got %q", buf.String())
	}
	buf.Reset()
	s.SetRunning(false)
	if buf.String() != "\x1b]0;✦ 测试会话\x07" {
		t.Fatalf("expected SetRunning(false) to preserve existing title, got %q", buf.String())
	}
	buf.Reset()
	s.TickSpinner()
	if buf.Len() != 0 {
		t.Fatalf("expected TickSpinner no-op when idle, got %q", buf.String())
	}

	// Failover displays ↻ indicator
	buf.Reset()
	s.SetSwitching()
	if buf.String() != "\x1b]0;↻ 测试会话\x07" {
		t.Fatalf("expected switching prefix, got %q", buf.String())
	}

	// Restore clears OSC 0 fallback and pops title stack cleanly in one atomic write
	buf.Reset()
	s.Update("测试会话", "", true)
	buf.Reset()
	s.SetWaiting(true)
	if buf.String() != "\x1b]0;⏸ 测试会话\x07" {
		t.Fatalf("expected waiting prefix ⏸, got %q", buf.String())
	}
	buf.Reset()
	s.SetWaiting(false)
	if !strings.HasPrefix(buf.String(), "\x1b]0;⠋ 测试会话\x07") {
		t.Fatalf("expected resume to running spinner after SetWaiting(false), got %q", buf.String())
	}

	buf.Reset()
	s.Restore()
	if buf.String() != "\x1b]0;\x07\x1b[23;0t" {
		t.Fatalf("expected OSC 0 clear + title stack pop on Restore, got %q", buf.String())
	}
}

func TestTabTitleCustomOverrideYieldsOnRenameAndSanitizes(t *testing.T) {
	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("AGY_PRO_LIVE_TITLE", "")
	t.Setenv("TERM_PROGRAM", "iTerm.app")
	t.Setenv("TERM", "xterm-256color")

	var buf bytes.Buffer
	// Control chars (ESC/BEL/newline/C1 0x8d) must be stripped
	s := NewTabTitleSync(&buf, true, "测试\x1b]0;evil\x07\x8d\n标题", "fallback")
	s.Start()
	if !strings.Contains(buf.String(), "\x1b]0;✦ 测试]0;evil 标题\x07") {
		t.Fatalf("expected sanitized custom title, got %q", buf.String())
	}

	// First DB title is captured as baseline; custom --title remains pinned
	buf.Reset()
	s.Update("Old Auto Title", "", false)
	if buf.Len() != 0 {
		t.Fatalf("expected custom title to stay pinned on initial DB title, got %q", buf.String())
	}

	// When user runs `/rename 新名字` inside agy, DB title changes -> live title takes over!
	buf.Reset()
	s.Update("新名字", "", false)
	if buf.String() != "\x1b]0;✦ 新名字\x07" {
		t.Fatalf("expected /rename DB change to override launch --title, got %q", buf.String())
	}
}

func TestTabTitleLiveByDefaultWithOptOutAndTIOCOUTQBackpressureGuard(t *testing.T) {
	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("AGY_PRO_LIVE_TITLE", "")
	t.Setenv("TERM_PROGRAM", "iTerm.app")
	t.Setenv("TERM", "xterm-256color")

	// 1. Default: live writes are ON, and TIOCOUTQ > 0 defers writes until buffer drains.
	var buf bytes.Buffer
	queued := 4096
	sLive := NewTabTitleSync(&buf, true, "", "agy-pro")
	sLive.ttyQueuedFn = func(io.Writer) int { return queued }
	if !sLive.LiveWritesEnabled() {
		t.Fatalf("expected LiveWritesEnabled=true by default")
	}
	sLive.Start()
	sLive.SetChildActive(true)
	buf.Reset()

	// While child saturates PTY output queue, live updates defer with ZERO bytes written.
	sLive.Update("Live Session", "", true)
	sLive.TickSpinner()
	if buf.Len() != 0 {
		t.Fatalf("expected ZERO bytes written while TIOCOUTQ > 0, got %q", buf.String())
	}
	// Once PTY drains (TIOCOUTQ == 0), pending title/spinner immediately emits cleanly!
	queued = 0
	sLive.TickSpinner()
	if !strings.Contains(buf.String(), "\x1b]0;⠹ Live Session\x07") {
		t.Fatalf("expected spinner to resume once TIOCOUTQ drains to 0, got %q", buf.String())
	}

	// 2. Explicit AGY_PRO_LIVE_TITLE=0 pauses all mid-session writes while child is active.
	t.Setenv("AGY_PRO_LIVE_TITLE", "0")
	buf.Reset()
	sPaused := NewTabTitleSync(&buf, true, "", "agy-pro")
	if sPaused.LiveWritesEnabled() {
		t.Fatalf("expected LiveWritesEnabled=false when AGY_PRO_LIVE_TITLE=0")
	}
	sPaused.Start()
	sPaused.SetChildActive(true)
	buf.Reset()

	sPaused.Update("排查重复显示", "", true)
	sPaused.TickSpinner()
	sPaused.SetWaiting(true)
	sPaused.SetWaiting(false)
	sPaused.SetContext(820_000, "gemini-4-neon-xhigh")
	sPaused.Update("排查重复显示", "", false)
	if buf.Len() != 0 {
		t.Fatalf("expected ZERO bytes written to TTY when AGY_PRO_LIVE_TITLE=0, got %q", buf.String())
	}
	if sPaused.CurrentTitle() != "排查重复显示" {
		t.Fatalf("expected CurrentTitle() tracked in memory while paused, got %q", sPaused.CurrentTitle())
	}

	// Once child exits, SetSwitching and Restore emit cleanly again.
	sPaused.SetChildActive(false)
	sPaused.SetSwitching()
	if buf.String() != "\x1b]0;↻ 排查重复显示\x07" {
		t.Fatalf("expected switching title after child exit, got %q", buf.String())
	}
	buf.Reset()
	sPaused.Restore()
	if buf.String() != "\x1b]0;\x07\x1b[23;0t" {
		t.Fatalf("expected Restore sequence after child exit, got %q", buf.String())
	}
}

func TestTabTitleProtectsAppleTerminalFrom0x9CWhilePreservingUTF8Terminals(t *testing.T) {
	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("AGY_PRO_LIVE_TITLE", "")
	t.Setenv("TERM", "xterm-256color")

	// 1. macOS Apple_Terminal: must degrade idle icon to C1-safe '⬥' and NEVER emit raw 0x9C.
	t.Setenv("TERM_PROGRAM", "Apple_Terminal")
	var buf bytes.Buffer
	s := NewTabTitleSync(&buf, true, "", "agy-pro")
	s.Start()

	// '服' = E6 9C 8D (contains 0x9C ST + 0x8D RI), '有' = E6 9C 89, '在' = E5 9C A8
	s.Update("服务器在本地有重影", "", false)
	if s.CurrentTitle() != "服务器在本地有重影" {
		t.Fatalf("expected full UTF-8 title preserved for notifications, got %q", s.CurrentTitle())
	}
	if bytes.IndexByte(buf.Bytes(), 0x9c) >= 0 {
		t.Fatalf("Apple_Terminal OSC 0 output must NEVER contain raw byte 0x9C, got % x", buf.Bytes())
	}
	if !strings.Contains(buf.String(), "\x1b]0;⬥ agy-pro\x07") {
		t.Fatalf("expected C1-safe diamond fallback in Apple_Terminal, got %q", buf.String())
	}

	// Even when fallback itself contains 0x9C, raw 0x9C must never leak into Apple_Terminal OSC 0.
	buf.Reset()
	s2 := NewTabTitleSync(&buf, true, "", "本地服务")
	s2.Start()
	if bytes.IndexByte(buf.Bytes(), 0x9c) >= 0 {
		t.Fatalf("Apple_Terminal OSC 0 output leaked raw 0x9C from fallback title: % x", buf.Bytes())
	}

	// 2. Modern UTF-8 terminal (e.g. GNOME Terminal / iTerm2): preserves '✦' and full CJK title!
	t.Setenv("TERM_PROGRAM", "iTerm.app")
	buf.Reset()
	sModern := NewTabTitleSync(&buf, true, "", "agy-pro")
	sModern.Start()
	buf.Reset()
	sModern.Update("服务器在本地有重影", "", false)
	if buf.String() != "\x1b]0;✦ 服务器在本地有重影\x07" {
		t.Fatalf("expected modern UTF-8 terminal to preserve '✦' and CJK title, got %q", buf.String())
	}
}

func TestTabTitleRespectsNoTitleAndDumbTerm(t *testing.T) {
	var buf bytes.Buffer
	t.Setenv("AGY_PRO_NO_TITLE", "1")
	s := NewTabTitleSync(&buf, true, "test", "dir")
	s.Start()
	s.Update("title", "", true)
	s.Restore()
	if buf.Len() != 0 {
		t.Fatalf("expected zero output when AGY_PRO_NO_TITLE=1, got %q", buf.String())
	}

	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("TERM", "dumb")
	s2 := NewTabTitleSync(&buf, true, "test", "dir")
	s2.Start()
	if buf.Len() != 0 {
		t.Fatalf("expected zero output for TERM=dumb, got %q", buf.String())
	}
}

func TestTabTitleHighContextWatermarkBadge(t *testing.T) {
	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("AGY_PRO_LIVE_TITLE", "")
	t.Setenv("TERM_PROGRAM", "iTerm.app")
	t.Setenv("TERM", "xterm-256color")

	var buf bytes.Buffer
	s := NewTabTitleSync(&buf, true, "", "agy-pro")
	s.Start()
	s.Update("Long Refactor", "", false)

	// Below 75% -> stays clean with zero suffix
	buf.Reset()
	s.SetContext(420_000, "gemini-4-neon-xhigh")
	if buf.Len() != 0 {
		t.Fatalf("expected no badge below 75%%, got %q", buf.String())
	}

	// >= 75% on 1M Gemini window -> shows [82%]
	buf.Reset()
	s.SetContext(820_000, "gemini-4-neon-xhigh")
	if buf.String() != "\x1b]0;✦ Long Refactor [82%]\x07" {
		t.Fatalf("expected [82%%] badge, got %q", buf.String())
	}

	// Legacy Claude <=4 200K window: 160K = 80% -> shows [80%]
	buf.Reset()
	s.SetContext(160_000, "claude-opus-4-6")
	if buf.String() != "\x1b]0;✦ Long Refactor [80%]\x07" {
		t.Fatalf("expected [80%%] badge for Claude 200K window, got %q", buf.String())
	}

	// Claude 5.5 1M window (regression: 192K on claude-opus-5-5-high is 19%, MUST NOT show [96%])
	buf.Reset()
	s.SetContext(192_358, "claude-opus-5-5-high")
	if buf.String() != "\x1b]0;✦ Long Refactor\x07" {
		t.Fatalf("expected badge cleared for 192K on Claude 5.5 1M window, got %q", buf.String())
	}

	buf.Reset()
	s.SetContext(820_000, "claude-sonnet-5-5-high")
	if buf.String() != "\x1b]0;✦ Long Refactor [82%]\x07" {
		t.Fatalf("expected [82%%] badge for Claude 5.5 1M window, got %q", buf.String())
	}

	// Post-compaction drop back to 20K clears badge cleanly
	buf.Reset()
	s.SetContext(20_000, "gemini-4-neon-xhigh")
	if buf.String() != "\x1b]0;✦ Long Refactor\x07" {
		t.Fatalf("expected badge cleared after compaction, got %q", buf.String())
	}
}

func TestContextWindowForModel(t *testing.T) {
	cases := []struct {
		model string
		want  int64
	}{
		{"gemini-4-neon-xhigh", 1_000_000},
		{"claude-opus-5-5-high", 1_000_000},
		{"claude-sonnet-5-5-high", 1_000_000},
		{"agy-cli/claude-opus-5-5-max", 1_000_000},
		{"claude-opus-4-6-1m", 1_000_000},
		{"claude-opus-4-6", 200_000},
		{"claude-sonnet-4-5@20250929", 200_000},
		{"claude-3-5-sonnet-20241022", 200_000},
		{"claude", 200_000},
	}
	for _, tc := range cases {
		if got := ContextWindowForModel(tc.model); got != tc.want {
			t.Fatalf("ContextWindowForModel(%q) = %d, want %d", tc.model, got, tc.want)
		}
	}
}
