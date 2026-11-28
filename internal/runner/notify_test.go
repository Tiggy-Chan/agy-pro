package runner

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
)

func writeTestFile(path, s string) error {
	return os.WriteFile(path, []byte(s), 0o600)
}

func appendTestFile(path, s string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(s)
	return err
}

func TestNotifierThresholdAndFailover(t *testing.T) {
	t.Setenv("AGY_PRO_NO_NOTIFY", "")
	i18n.SetPref("en")
	t.Cleanup(func() { i18n.SetPref("auto") })
	var sent [][2]string
	n := NewNotifier(true, 30*time.Second)
	n.sendFn = func(title, body string) {
		sent = append(sent, [2]string{title, body})
	}

	t0 := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)
	// Short 10s turn must NOT spam desktop notification
	n.Observe("quick q", true, t0)
	n.Observe("quick q", false, t0.Add(10*time.Second))
	if len(sent) != 0 {
		t.Fatalf("expected short turn (<30s) not to notify, got %v", sent)
	}

	// Long 45s turn MUST fire one clean completion notification
	n.Observe("long build", true, t0.Add(20*time.Second))
	n.Observe("long build", true, t0.Add(50*time.Second))
	n.Observe("long build", false, t0.Add(65*time.Second))
	if len(sent) != 1 || !strings.Contains(sent[0][0], "Completed") || !strings.Contains(sent[0][1], "long build") || !strings.Contains(sent[0][1], "45s") {
		t.Fatalf("expected completion notification for 45s turn, got %v", sent)
	}

	// Repeated idle observations must not re-fire
	n.Observe("long build", false, t0.Add(70*time.Second))
	if len(sent) != 1 {
		t.Fatalf("expected no duplicate notification while staying idle, got %v", sent)
	}

	// 429 Failover notification fires cleanly
	n.NotifyFailover("a@example.com", "b@example.com", "refactor")
	if len(sent) != 2 || !strings.Contains(sent[1][0], "Auto-Switched") || !strings.Contains(sent[1][1], "a@example.com → b@example.com") {
		t.Fatalf("unexpected failover notification: %v", sent)
	}

	// Disabled via AGY_PRO_NO_NOTIFY=1 suppresses all notifications
	t.Setenv("AGY_PRO_NO_NOTIFY", "1")
	n2 := NewNotifier(true, 30*time.Second)
	n2.sendFn = func(title, body string) { sent = append(sent, [2]string{title, body}) }
	n2.Observe("x", true, t0)
	n2.Observe("x", false, t0.Add(2*time.Minute))
	n2.NotifyFailover("a", "b", "c")
	if len(sent) != 2 {
		t.Fatalf("expected AGY_PRO_NO_NOTIFY=1 to suppress notifications, got %v", sent)
	}
}

func TestNotifierWaitingApprovalDebounceAndLogEvents(t *testing.T) {
	t.Setenv("AGY_PRO_NO_NOTIFY", "")
	i18n.SetPref("en")
	t.Cleanup(func() { i18n.SetPref("auto") })

	var sent [][2]string
	n := NewNotifier(true, 30*time.Second)
	n.sendFn = func(title, body string) { sent = append(sent, [2]string{title, body}) }

	t0 := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	// Waiting < 12s -> user answered quickly -> no spam notification
	n.ObserveWaiting("deploy check", true, t0)
	n.ObserveWaiting("deploy check", true, t0.Add(8*time.Second))
	n.ObserveWaiting("deploy check", false, t0.Add(9*time.Second))
	if len(sent) != 0 {
		t.Fatalf("expected quick response (<12s) not to fire waiting notification, got %v", sent)
	}

	// Waiting >= 12s -> fires exactly once
	n.ObserveWaiting("deploy check", true, t0.Add(20*time.Second))
	n.ObserveWaiting("deploy check", true, t0.Add(33*time.Second))
	n.ObserveWaiting("deploy check", true, t0.Add(60*time.Second))
	if len(sent) != 1 || !strings.Contains(sent[0][0], "Action Needed") || !strings.Contains(sent[0][1], "deploy check") {
		t.Fatalf("expected 1 waiting notification after 12s, got %v", sent)
	}

	// Verify ScanLogEvents detects real agy Surfacing ask_question & AskQuestion response
	logFile := t.TempDir() + "/agy.log"
	_ = writeTestFile(logFile, "I1128 23:12:44.549367 236 conversation_manager.go:1617] Surfacing ask_question at step 828\n")
	ev1 := ScanLogEvents(logFile, 0)
	if !ev1.WaitingStarted || ev1.WaitingCleared {
		t.Fatalf("expected WaitingStarted=true, got %+v", ev1)
	}
	_ = appendTestFile(logFile, "I1128 23:25:06.425644 9284 server.go:2918] AskQuestion response for conversation 57f6d032 step 828\n")
	ev2 := ScanLogEvents(logFile, ev1.Offset)
	if !ev2.WaitingCleared || ev2.WaitingStarted {
		t.Fatalf("expected WaitingCleared=true, got %+v", ev2)
	}
}
