package runner

import (
	"bytes"
	"strings"
	"testing"
)

func TestTabTitleSyncLifecycleSpinnerAndRename(t *testing.T) {
	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("AGY_PRO_LIVE_TITLE", "")
	t.Setenv("TERM", "xterm-256color")

	var buf bytes.Buffer
	s := NewTabTitleSync(&buf, true, "", "my-project")
	s.Start()

	got := buf.String()
	if !strings.Contains(got, "\x1b[22;0t") || !strings.Contains(got, "\x1b]0;· my-project\x07") {
		t.Fatalf("expected title push + idle fallback title, got %q", got)
	}

	// Repeated idle update with same title must emit ZERO extra bytes
	buf.Reset()
	s.Update("", "", false)
	if buf.Len() != 0 {
		t.Fatalf("expected zero redundant writes when unchanged, got %q", buf.String())
	}

	// Running state animates braille spinner frames when writes are unpaused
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

	// Completing turn settles back to C1-safe idle prefix and TickSpinner becomes a no-op
	buf.Reset()
	s.Update("测试会话", "", false)
	if buf.String() != "\x1b]0;· 测试会话\x07" {
		t.Fatalf("expected idle C1-safe dot prefix on completion, got %q", buf.String())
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
	t.Setenv("TERM", "xterm-256color")

	var buf bytes.Buffer
	// Control chars (ESC/BEL/newline/C1 0x8d) must be stripped
	s := NewTabTitleSync(&buf, true, "测试\x1b]0;evil\x07\x8d\n标题", "fallback")
	s.Start()
	if !strings.Contains(buf.String(), "\x1b]0;· 测试]0;evil 标题\x07") {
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
	if buf.String() != "\x1b]0;· 新名字\x07" {
		t.Fatalf("expected /rename DB change to override launch --title, got %q", buf.String())
	}
}

func TestTabTitlePausesWritesWhileChildActiveUnlessOptedIn(t *testing.T) {
	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("AGY_PRO_LIVE_TITLE", "")
	t.Setenv("TERM", "xterm-256color")

	var buf bytes.Buffer
	s := NewTabTitleSync(&buf, true, "", "agy-pro")
	s.Start()
	if s.LiveWritesEnabled() {
		t.Fatalf("expected LiveWritesEnabled=false by default")
	}
	s.SetChildActive(true)
	buf.Reset()

	// All live updates during child execution must emit ZERO bytes to the shared TTY
	// while still tracking CurrentTitle() accurately for desktop notifications.
	s.Update("排查重复显示", "", true)
	s.TickSpinner()
	s.SetWaiting(true)
	s.SetWaiting(false)
	s.SetContext(820_000, "gemini-4-neon-xhigh")
	s.Update("排查重复显示", "", false)
	if buf.Len() != 0 {
		t.Fatalf("expected ZERO bytes written to TTY while child is active, got %q", buf.String())
	}
	if s.CurrentTitle() != "排查重复显示" {
		t.Fatalf("expected CurrentTitle() tracked in memory while paused, got %q", s.CurrentTitle())
	}

	// Once child exits, SetSwitching and Restore emit cleanly again.
	s.SetChildActive(false)
	s.SetSwitching()
	if buf.String() != "\x1b]0;↻ 排查重复显示\x07" {
		t.Fatalf("expected switching title after child exit, got %q", buf.String())
	}
	buf.Reset()
	s.Restore()
	if buf.String() != "\x1b]0;\x07\x1b[23;0t" {
		t.Fatalf("expected Restore sequence after child exit, got %q", buf.String())
	}

	// Explicit AGY_PRO_LIVE_TITLE=1 keeps live writes enabled.
	t.Setenv("AGY_PRO_LIVE_TITLE", "1")
	buf.Reset()
	sLive := NewTabTitleSync(&buf, true, "", "agy-pro")
	if !sLive.LiveWritesEnabled() {
		t.Fatalf("expected LiveWritesEnabled=true when AGY_PRO_LIVE_TITLE=1")
	}
	sLive.Start()
	sLive.SetChildActive(true)
	buf.Reset()
	sLive.Update("Live Session", "", true)
	sLive.TickSpinner()
	if !strings.Contains(buf.String(), "\x1b]0;⠙ Live Session\x07") {
		t.Fatalf("expected live spinner write when AGY_PRO_LIVE_TITLE=1, got %q", buf.String())
	}
}

func TestTabTitleNeverEmitsRaw0x9CByteInOSC0(t *testing.T) {
	t.Setenv("AGY_PRO_NO_TITLE", "")
	t.Setenv("AGY_PRO_LIVE_TITLE", "1")
	t.Setenv("TERM", "xterm-256color")

	var buf bytes.Buffer
	s := NewTabTitleSync(&buf, true, "", "agy-pro")
	s.Start()

	// '服' = E6 9C 8D (contains 0x9C ST + 0x8D RI), '有' = E6 9C 89, '在' = E5 9C A8
	s.Update("服务器在本地有重影", "", false)
	if s.CurrentTitle() != "服务器在本地有重影" {
		t.Fatalf("expected full UTF-8 title preserved for notifications, got %q", s.CurrentTitle())
	}
	if bytes.IndexByte(buf.Bytes(), 0x9c) >= 0 {
		t.Fatalf("OSC 0 output must NEVER contain raw byte 0x9C (8-bit ST), got % x", buf.Bytes())
	}
	if !strings.Contains(buf.String(), "\x1b]0;· agy-pro\x07") {
		t.Fatalf("expected safe fallback title in OSC 0 when title has 0x9C byte, got %q", buf.String())
	}

	// Even when fallback itself contains 0x9C, raw 0x9C must never leak into OSC 0.
	buf.Reset()
	s2 := NewTabTitleSync(&buf, true, "", "本地服务")
	s2.Start()
	if bytes.IndexByte(buf.Bytes(), 0x9c) >= 0 {
		t.Fatalf("OSC 0 output leaked raw 0x9C from fallback title: % x", buf.Bytes())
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
	if buf.String() != "\x1b]0;· Long Refactor [82%]\x07" {
		t.Fatalf("expected [82%%] badge, got %q", buf.String())
	}

	// Claude 200K window: 160K = 80% -> shows [80%]
	buf.Reset()
	s.SetContext(160_000, "claude-opus-4-6")
	if buf.String() != "\x1b]0;· Long Refactor [80%]\x07" {
		t.Fatalf("expected [80%%] badge for Claude 200K window, got %q", buf.String())
	}

	// Post-compaction drop back to 20K clears badge cleanly
	buf.Reset()
	s.SetContext(20_000, "gemini-4-neon-xhigh")
	if buf.String() != "\x1b]0;· Long Refactor\x07" {
		t.Fatalf("expected badge cleared after compaction, got %q", buf.String())
	}
}
