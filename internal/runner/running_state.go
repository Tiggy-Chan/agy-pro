package runner

import (
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
)

const (
	// DefaultIdleDebounce absorbs brief inter-step transitions (e.g. planner step finishing
	// right before a tool step is inserted) without flickering RUNNING -> IDLE.
	DefaultIdleDebounce = 2 * time.Second
	// DefaultTTFBGrace bridges the network TTFB window after a tool step or user input finishes
	// while agy is waiting for Google's first SSE chunk (before the next GENERATING step is written),
	// even if another agy terminal clobbered conversation_summaries.db back to IDLE.
	DefaultTTFBGrace = 45 * time.Second
)

// RunningStateTracker fuses multi-source signals (summary DB, private conversation step DB,
// active child subagents, and private --log-file activity) with hysteresis so a running
// session never falsely reverts to IDLE mid-turn.
type RunningStateTracker struct {
	idleDebounce       time.Duration
	ttfbGrace          time.Duration
	running            bool
	hasStepBaseline    bool
	lastStepIdx        int
	lastStrongActiveAt time.Time
	idleSince          time.Time
	suppressTTFB       bool
}

func NewRunningStateTracker() *RunningStateTracker {
	return &RunningStateTracker{
		idleDebounce: DefaultIdleDebounce,
		ttfbGrace:    DefaultTTFBGrace,
		lastStepIdx:  -1,
	}
}

func (t *RunningStateTracker) Reset() {
	if t == nil {
		return
	}
	t.running = false
	t.hasStepBaseline = false
	t.lastStepIdx = -1
	t.lastStrongActiveAt = time.Time{}
	t.idleSince = time.Time{}
	t.suppressTTFB = false
}

func (t *RunningStateTracker) Running() bool {
	if t == nil {
		return false
	}
	return t.running
}

func (t *RunningStateTracker) Observe(now time.Time, meta sessions.LiveMeta, logActivity, logCancelled bool) bool {
	if t == nil {
		return meta.Running
	}
	stepAdvanced := false
	if meta.LastStepIdx >= 0 {
		if !t.hasStepBaseline {
			t.hasStepBaseline = true
			t.lastStepIdx = meta.LastStepIdx
		} else if meta.LastStepIdx > t.lastStepIdx {
			stepAdvanced = true
			t.lastStepIdx = meta.LastStepIdx
		}
	}

	if logCancelled {
		// Explicit cancellation/abort suppresses TTFB bridging across subsequent ticks
		// even if conversation_summaries.db lags behind by one poll cycle.
		t.suppressTTFB = true
		t.lastStrongActiveAt = time.Time{}
		stepAdvanced = false
		logActivity = false
	} else if stepAdvanced || logActivity {
		// Genuinely new turn activity clears prior cancel suppression.
		t.suppressTTFB = false
	}

	strongActive := meta.Running || meta.HasActiveStep || meta.ActiveChild || stepAdvanced || logActivity

	awaitingModel := false
	if t.running && !logCancelled && !t.suppressTTFB &&
		meta.LastStepStatus == sessions.StepStatusDone &&
		(meta.LastStepType == sessions.StepTypeToolCall || meta.LastStepType == sessions.StepTypeUserInput) &&
		!t.lastStrongActiveAt.IsZero() && now.Sub(t.lastStrongActiveAt) < t.ttfbGrace {
		awaitingModel = true
	}

	if strongActive || awaitingModel {
		t.running = true
		t.idleSince = time.Time{}
		if strongActive && !logCancelled && !t.suppressTTFB {
			t.lastStrongActiveAt = now
		}
		return true
	}

	if !t.running {
		return false
	}
	if logCancelled {
		t.running = false
		t.idleSince = time.Time{}
		return false
	}
	if t.idleSince.IsZero() {
		t.idleSince = now
		return true
	}
	if now.Sub(t.idleSince) >= t.idleDebounce {
		t.running = false
		t.idleSince = time.Time{}
		return false
	}
	return true
}
