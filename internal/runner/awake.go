package runner

import (
	"os"
	"strings"
	"sync"
)

// AwakeGuard prevents OS idle sleep ONLY while an interactive agy session is actively RUNNING,
// and releases immediately when the session becomes idle or exits.
// Respects AGY_PRO_NO_AWAKE=1 and config (`agy-pro config awake off`).
type AwakeGuard struct {
	mu      sync.Mutex
	enabled bool
	active  bool
	backend awakeBackend
}

type awakeBackend interface {
	acquire() error
	release()
}

func NewAwakeGuard(enabled bool) *AwakeGuard {
	if raw := strings.TrimSpace(os.Getenv("AGY_PRO_NO_AWAKE")); raw == "1" || strings.EqualFold(raw, "true") {
		enabled = false
	}
	return &AwakeGuard{
		enabled: enabled,
		backend: newPlatformAwakeBackend(),
	}
}

func (g *AwakeGuard) SetActive(running bool) {
	if g == nil || !g.enabled || g.backend == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if running == g.active {
		return
	}
	if running {
		if err := g.backend.acquire(); err == nil {
			g.active = true
		}
		return
	}
	g.backend.release()
	g.active = false
}

func (g *AwakeGuard) IsActive() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

func (g *AwakeGuard) Close() {
	if g == nil || g.backend == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active {
		g.backend.release()
		g.active = false
	}
}
