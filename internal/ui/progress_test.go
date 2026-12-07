package ui

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func TestStderrSpinnerAnimatesFramesAndClearsWithoutRace(t *testing.T) {
	var out syncBuffer
	sp := &stderrSpinner{
		w:        &out,
		isTTY:    func() bool { return true },
		cols:     func() int { return 80 },
		interval: 12 * time.Millisecond,
	}

	sp.update("正在下载 v0.1.1 ...")
	time.Sleep(80 * time.Millisecond)
	sp.update("正在下载 v0.1.1 · 4.2 / 12.7 MB (33%, 186 KB/s)")
	time.Sleep(45 * time.Millisecond)
	sp.clear()

	lenAfterClear := out.Len()
	time.Sleep(45 * time.Millisecond)
	if out.Len() != lenAfterClear {
		t.Fatalf("spinner emitted %d stray bytes after clear()", out.Len()-lenAfterClear)
	}

	rendered := out.String()
	distinctFrames := 0
	for _, f := range progressSpinnerFrames {
		if strings.Contains(rendered, f) {
			distinctFrames++
		}
	}
	if distinctFrames < 3 {
		t.Fatalf("expected spinner to advance across >=3 braille frames, got %d in %q", distinctFrames, rendered)
	}
	if !strings.Contains(rendered, "4.2 / 12.7 MB") {
		t.Fatalf("expected updated message in spinner output, got %q", rendered)
	}
	if !strings.HasSuffix(rendered, "\r\x1b[2K") {
		t.Fatalf("expected clear() to end with line-erase sequence, got suffix %q", rendered[max(0, len(rendered)-16):])
	}
}

func TestStderrSpinnerNonTTYPrintsUniqueLines(t *testing.T) {
	var out syncBuffer
	sp := &stderrSpinner{
		w:     &out,
		isTTY: func() bool { return false },
	}
	sp.update("step 1")
	sp.update("step 1")
	sp.update("step 2")
	sp.clear()
	sp.update("step 2")

	got := out.String()
	want := "step 1\nstep 2\nstep 2\n"
	if got != want {
		t.Fatalf("non-TTY output mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestStderrSpinnerSanitizesNewlinesAndNarrowCols(t *testing.T) {
	var out syncBuffer
	sp := &stderrSpinner{
		w:        &out,
		isTTY:    func() bool { return true },
		cols:     func() int { return 40 },
		interval: 20 * time.Millisecond,
	}
	sp.update("line1\nline2\r\x1b[31minjected")
	sp.clear()
	rendered := out.String()
	if strings.Contains(rendered, "\n") {
		t.Fatalf("spinner must strip newlines from dynamic messages, got %q", rendered)
	}

	// Ultra-narrow terminal (< 4 cols) must render glyph without panicking or overflowing.
	var narrow syncBuffer
	spNarrow := &stderrSpinner{
		w:        &narrow,
		isTTY:    func() bool { return true },
		cols:     func() int { return 3 },
		interval: 20 * time.Millisecond,
	}
	spNarrow.update("very long message")
	spNarrow.clear()
	if !strings.Contains(narrow.String(), "⠋") {
		t.Fatalf("expected glyph-only render on ultra-narrow terminal, got %q", narrow.String())
	}
}
