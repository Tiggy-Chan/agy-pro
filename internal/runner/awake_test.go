package runner

import (
	"runtime"
	"testing"
)

type fakeAwakeBackend struct {
	acquires int
	releases int
}

func (f *fakeAwakeBackend) acquire() error { f.acquires++; return nil }
func (f *fakeAwakeBackend) release()       { f.releases++ }

func TestAwakeGuardStateTransitionsAndEnvDisable(t *testing.T) {
	fb := &fakeAwakeBackend{}
	g := &AwakeGuard{enabled: true, backend: fb}

	// Idempotent activation
	g.SetActive(true)
	g.SetActive(true)
	if !g.IsActive() || fb.acquires != 1 || fb.releases != 0 {
		t.Fatalf("expected 1 acquire, got active=%v acq=%d rel=%d", g.IsActive(), fb.acquires, fb.releases)
	}
	// Release on idle
	g.SetActive(false)
	g.SetActive(false)
	if g.IsActive() || fb.releases != 1 {
		t.Fatalf("expected 1 release, got active=%v rel=%d", g.IsActive(), fb.releases)
	}
	// Re-acquire and verify Close() releases cleanly
	g.SetActive(true)
	g.Close()
	g.Close()
	if g.IsActive() || fb.acquires != 2 || fb.releases != 2 {
		t.Fatalf("expected Close() to release once cleanly, got acq=%d rel=%d", fb.acquires, fb.releases)
	}

	// AGY_PRO_NO_AWAKE=1 disables guard even when enabled=true
	t.Setenv("AGY_PRO_NO_AWAKE", "1")
	disabled := NewAwakeGuard(true)
	disabled.SetActive(true)
	if disabled.IsActive() {
		t.Fatalf("expected AGY_PRO_NO_AWAKE=1 to disable AwakeGuard")
	}
}

func TestPlatformAwakeBackendLiveLifecycle(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("platform live sleep-inhibition check targets macOS/Windows")
	}
	t.Setenv("AGY_PRO_NO_AWAKE", "")
	g := NewAwakeGuard(true)
	g.SetActive(true)
	if !g.IsActive() {
		t.Fatalf("expected live %s AwakeGuard to activate cleanly", runtime.GOOS)
	}
	g.Close()
	if g.IsActive() {
		t.Fatalf("expected live %s AwakeGuard to release cleanly on Close()", runtime.GOOS)
	}
}
