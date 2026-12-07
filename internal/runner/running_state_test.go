package runner

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
)

func TestRunningStateTrackerBridgesClobberedSummaryAndTTFBGap(t *testing.T) {
	tr := NewRunningStateTracker()
	t0 := time.Date(2026, 12, 7, 10, 33, 0, 0, time.UTC)

	// 1. Active tool step running even though summary DB was clobbered to IDLE -> Running=true.
	r := tr.Observe(t0, sessions.LiveMeta{
		Running:        true,
		HasActiveStep:  true,
		LastStepIdx:    57,
		LastStepType:   sessions.StepTypeToolCall,
		LastStepStatus: sessions.StepStatusRunning,
	}, false, false)
	if !r {
		t.Fatalf("expected Running=true during active tool step")
	}

	// 2. Tool step finishes (57, 132, 3), summary DB still clobbered to IDLE, waiting 12s for LLM TTFB -> MUST stay Running=true!
	for sec := 1; sec <= 12; sec++ {
		r = tr.Observe(t0.Add(time.Duration(sec)*time.Second), sessions.LiveMeta{
			Running:        false,
			HasActiveStep:  false,
			LastStepIdx:    57,
			LastStepType:   sessions.StepTypeToolCall,
			LastStepStatus: sessions.StepStatusDone,
		}, false, false)
		if !r {
			t.Fatalf("falsely flipped to IDLE at +%ds while waiting for LLM TTFB after tool completion", sec)
		}
	}

	// 3. LLM starts generating step 58 (15, 8) -> stays Running=true.
	r = tr.Observe(t0.Add(13*time.Second), sessions.LiveMeta{
		Running:        true,
		HasActiveStep:  true,
		LastStepIdx:    58,
		LastStepType:   sessions.StepTypePlanner,
		LastStepStatus: sessions.StepStatusGenerating,
	}, false, false)
	if !r {
		t.Fatalf("expected Running=true during LLM GENERATING step")
	}

	// 4. Planner step finishes (58, 15, 3); brief 1s gap before next tool starts -> bridged by idleDebounce (2s)!
	r = tr.Observe(t0.Add(14*time.Second), sessions.LiveMeta{
		Running:        false,
		HasActiveStep:  false,
		LastStepIdx:    58,
		LastStepType:   sessions.StepTypePlanner,
		LastStepStatus: sessions.StepStatusDone,
	}, false, false)
	if !r {
		t.Fatalf("expected 1s inter-step gap after planner completion to stay Running during debounce")
	}
	r = tr.Observe(t0.Add(15*time.Second), sessions.LiveMeta{
		Running:        false,
		HasActiveStep:  false,
		LastStepIdx:    58,
		LastStepType:   sessions.StepTypePlanner,
		LastStepStatus: sessions.StepStatusDone,
	}, false, false)
	if !r {
		t.Fatalf("expected 1s elapsed since idleSince to still be inside 2s idleDebounce")
	}

	// 5. After idleDebounce (2s since t0+14s -> t0+16s) with no new step or activity -> cleanly settles to IDLE!
	r = tr.Observe(t0.Add(16*time.Second), sessions.LiveMeta{
		Running:        false,
		HasActiveStep:  false,
		LastStepIdx:    58,
		LastStepType:   sessions.StepTypePlanner,
		LastStepStatus: sessions.StepStatusDone,
	}, false, false)
	if r {
		t.Fatalf("expected turn to settle to IDLE after 2s idleDebounce")
	}
}

func TestRunningStateTrackerNoFalsePositiveOnResumedIdleAndPromptCancel(t *testing.T) {
	tr := NewRunningStateTracker()
	t0 := time.Date(2026, 12, 7, 10, 40, 0, 0, time.UTC)

	// Resuming an old IDLE session whose last step happened to be a finished tool step must stay IDLE.
	if tr.Observe(t0, sessions.LiveMeta{
		Running:        false,
		HasActiveStep:  false,
		LastStepIdx:    99,
		LastStepType:   sessions.StepTypeToolCall,
		LastStepStatus: sessions.StepStatusDone,
	}, false, false) {
		t.Fatalf("resumed IDLE session must not false-trigger Running=true")
	}

	// User sends message (logActivity=true) -> immediately Running=true even before summary DB flushes!
	if !tr.Observe(t0.Add(time.Second), sessions.LiveMeta{
		Running:        false,
		HasActiveStep:  false,
		LastStepIdx:    100,
		LastStepType:   sessions.StepTypeUserInput,
		LastStepStatus: sessions.StepStatusDone,
	}, true, false) {
		t.Fatalf("expected logActivity to flip Running=true immediately")
	}

	// User cancels response -> promptly drops back to IDLE without waiting for TTFB grace.
	if tr.Observe(t0.Add(2*time.Second), sessions.LiveMeta{
		Running:        false,
		HasActiveStep:  false,
		LastStepIdx:    101,
		LastStepType:   sessions.StepTypeToolCall,
		LastStepStatus: 6, // cancelled
	}, false, true) {
		t.Fatalf("expected explicit log cancel to settle to IDLE immediately")
	}

	// Regression: cancel line arrives 1 tick BEFORE summary DB flushes from RUNNING -> IDLE
	// while LastStep is USER_INPUT/DONE. Must NOT hold TTFB grace for 45s after DB flushes!
	tr2 := NewRunningStateTracker()
	if !tr2.Observe(t0, sessions.LiveMeta{
		Running:        true,
		HasActiveStep:  false,
		LastStepIdx:    10,
		LastStepType:   sessions.StepTypeUserInput,
		LastStepStatus: sessions.StepStatusDone,
	}, true, false) {
		t.Fatalf("expected initial turn start to be Running")
	}
	// Tick T+1s: cancel logged while summary DB still lags with Running=true.
	_ = tr2.Observe(t0.Add(time.Second), sessions.LiveMeta{
		Running:        true,
		HasActiveStep:  false,
		LastStepIdx:    10,
		LastStepType:   sessions.StepTypeUserInput,
		LastStepStatus: sessions.StepStatusDone,
	}, false, true)
	// Tick T+1.35s & T+3.5s: summary DB flushes to IDLE (logCancelled is now false); must settle
	// within idleDebounce (2s), NOT stay pinned for 45s DefaultTTFBGrace!
	_ = tr2.Observe(t0.Add(1350*time.Millisecond), sessions.LiveMeta{
		Running:        false,
		HasActiveStep:  false,
		LastStepIdx:    10,
		LastStepType:   sessions.StepTypeUserInput,
		LastStepStatus: sessions.StepStatusDone,
	}, false, false)
	if tr2.Observe(t0.Add(3500*time.Millisecond), sessions.LiveMeta{
		Running:        false,
		HasActiveStep:  false,
		LastStepIdx:    10,
		LastStepType:   sessions.StepTypeUserInput,
		LastStepStatus: sessions.StepStatusDone,
	}, false, false) {
		t.Fatalf("lagged cancel must not trigger 45s TTFB grace after summary DB flushes to IDLE")
	}
}

func TestScanLogEventsDetectsTurnActivityAndCancel(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agy.log")
	content := "I1207 10:28:45.524622 9265 conversation_manager.go:1090] Forwarding user message to conversation 1d749edd-7568-4ca1-975d-592fef76bb4e (items=1, media=0)\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write log failed: %v", err)
	}
	ev1 := ScanLogEvents(logPath, 0)
	if !ev1.TurnActivity || ev1.TurnCancelled || ev1.ConvID != "1d749edd-7568-4ca1-975d-592fef76bb4e" {
		t.Fatalf("expected TurnActivity=true, got %+v", ev1)
	}

	f, _ := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString("I1207 10:28:50.879930 9266 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x123\n")
	_ = f.Close()
	ev2 := ScanLogEvents(logPath, ev1.Offset)
	if !ev2.TurnActivity || ev2.TurnCancelled {
		t.Fatalf("expected streamGenerateContent to set TurnActivity=true, got %+v", ev2)
	}

	f, _ = os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString("I1207 10:28:55.100000 9266 conversation_manager.go:1120] Cancelling in-progress response for conversation 1d749edd-7568-4ca1-975d-592fef76bb4e\n")
	_ = f.Close()
	ev3 := ScanLogEvents(logPath, ev2.Offset)
	if !ev3.TurnCancelled || ev3.TurnActivity {
		t.Fatalf("expected Cancelling line to set TurnCancelled=true, got %+v", ev3)
	}
}
