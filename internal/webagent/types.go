package webagent

import "time"

const (
	DefaultCDPPort         = 9222
	DefaultGatewayProto    = "2025-06-18"
	DefaultWebStrategy     = "balanced"
	WebStrategyBalanced    = "balanced"
	WebStrategyDrain       = "drain"
	PolicyBalanced         = "balanced"
	PolicyAggressive       = "aggressive"
	PolicyQuotaGuard       = "quota-guard"
	PolicyManual           = "manual"
	DefaultWebPolicy       = PolicyBalanced
	MaxWebAuthUsers        = 8
	WebQuotaAutoStaleSec   = 180.0 // 3 minutes auto-refresh threshold in UI/CLI
	DefaultWebCooldownSec  = 1800.0
	MaxAuditEntries        = 120
	MaxTaskHistory         = 50
	MaxReportBytes         = 4096
	MaxReadTotalBytes      = 256 * 1024
	MaxSearchResultBytes   = 64 * 1024
	MaxExecOutputBytes     = 48 * 1024
	DefaultExecTimeout     = 45 * time.Second
	DefaultDelegateTimeout = 8 * time.Minute
)

// GatewayInfo is persisted to <StateDir>/web-gateway.json (0600) while `agy-pro web serve`
// is running so other CLI invocations, TUI, and Antigravity Desktop MCP tools can inspect
// status, hot-swap workspace root, trigger rollback, or dispatch delegated tasks.
type GatewayInfo struct {
	PID          int     `json:"pid"`
	ListenAddr   string  `json:"listen_addr"`
	LocalMCPURL  string  `json:"local_mcp_url"`
	PublicMCPURL string  `json:"public_mcp_url,omitempty"`
	TunnelKind   string  `json:"tunnel_kind,omitempty"`
	ControlURL   string  `json:"control_url"`
	ControlToken string  `json:"control_token,omitempty"`
	Secret       string  `json:"secret,omitempty"`
	Workspace    string  `json:"workspace"`
	ReadOnly     bool    `json:"read_only"`
	EnableShell  bool    `json:"enable_shell"`
	Daemon       bool    `json:"daemon,omitempty"`
	StartedAt    float64 `json:"started_at"`
	Version      string  `json:"version"`
}

// PublicCopy returns a redacted copy safe for display, JSON output, and MCP responses.
func (g *GatewayInfo) PublicCopy(maskSecret bool) *GatewayInfo {
	if g == nil {
		return nil
	}
	cp := *g
	cp.ControlToken = ""
	if maskSecret {
		cp.Secret = ""
	}
	return &cp
}

// BrowserProcessInfo tracks a Chrome/Chromium process spawned directly by agy-pro
// so we only ever manage/restart PIDs that we own (never touching the user's main browser).
type BrowserProcessInfo struct {
	PID          int     `json:"pid"`
	CDPURL       string  `json:"cdp_url"`
	Headless     bool    `json:"headless"`
	Profile      string  `json:"profile"`
	Binary       string  `json:"binary,omitempty"`
	StartedAt    float64 `json:"started_at"`
	LastActiveAt float64 `json:"last_active_at,omitempty"`
}

// AuditEntry captures one sandboxed tool invocation executed by the Web AI gateway.
type AuditEntry struct {
	At         float64 `json:"at"`
	Tool       string  `json:"tool"`
	Summary    string  `json:"summary"`
	DurationMs int64   `json:"duration_ms"`
	Mutated    bool    `json:"mutated,omitempty"`
	IsError    bool    `json:"is_error,omitempty"`
	Source     string  `json:"source,omitempty"` // "devmode" | "bridge" | "local"
}

// QuotaBucket represents an individual quota meter parsed from gemini.google.com/usage.
type QuotaBucket struct {
	Label      string   `json:"label"`
	Window     string   `json:"window,omitempty"` // "5h" | "weekly" | "daily" | "other"
	RemPct     *float64 `json:"rem_pct,omitempty"`
	UsedPct    *float64 `json:"used_pct,omitempty"`
	ResetText  string   `json:"reset_text,omitempty"`
	ResetAt    float64  `json:"reset_at,omitempty"`
	StatusText string   `json:"status_text,omitempty"`
}

// WebQuota stores the observed quota snapshot for one Gemini Web account slot (/u/<AuthUser>/usage).
type WebQuota struct {
	Account       string        `json:"account,omitempty"`
	AuthUser      int           `json:"auth_user"`
	Plan          string        `json:"plan,omitempty"` // "Google AI Ultra 20x" | "Google AI Ultra 5x" | "Google AI Ultra" | "Google AI Pro" | "Free"
	H5Rem         *float64      `json:"h5_rem,omitempty"`
	H5Used        *float64      `json:"h5_used,omitempty"`
	H5ResetText   string        `json:"h5_reset_text,omitempty"`
	H5ResetAt     float64       `json:"h5_reset_at,omitempty"`
	D7Rem         *float64      `json:"d7_rem,omitempty"`
	D7Used        *float64      `json:"d7_used,omitempty"`
	D7ResetText   string        `json:"d7_reset_text,omitempty"`
	D7ResetAt     float64       `json:"d7_reset_at,omitempty"`
	Buckets       []QuotaBucket `json:"buckets,omitempty"`
	LimitBanner   string        `json:"limit_banner,omitempty"`
	ModelLimited  bool          `json:"model_limited,omitempty"`
	CooldownUntil float64       `json:"cooldown_until,omitempty"`
	Source        string        `json:"source,omitempty"` // "usage_page" | "passive_banner" | "cache"
	PageURL       string        `json:"page_url,omitempty"`
	NeedsHuman    bool          `json:"needs_human,omitempty"`
	RawExcerpt    string        `json:"raw_excerpt,omitempty"`
	At            float64       `json:"at"`
	Error         string        `json:"error,omitempty"`
}

// IsPaidPlan reports whether this web account carries a paid Google AI subscription tier
// (Pro, Ultra, Ultra 5x, or Ultra 20x).
func (q *WebQuota) IsPaidPlan() bool {
	if q == nil {
		return false
	}
	return q.Plan == "Google AI Pro" ||
		q.Plan == "Google AI Ultra" ||
		q.Plan == "Google AI Ultra 5x" ||
		q.Plan == "Google AI Ultra 20x"
}

// Available reports whether this account is ready to serve Gemini Pro web tasks at `now`.
func (q *WebQuota) Available(now float64) (bool, string) {
	if q == nil {
		return false, "unknown"
	}
	if q.NeedsHuman {
		return false, "login"
	}
	if q.CooldownUntil > now {
		return false, "cooling"
	}
	if q.ModelLimited && q.CooldownUntil <= 0 {
		// Passive limit banner with no parsed reset timestamp: treat as limited if recent (<45m).
		if now-q.At < 2700 {
			return false, "limited"
		}
	}
	if q.D7Rem != nil && *q.D7Rem <= 0.5 && (q.D7ResetAt <= 0 || q.D7ResetAt > now) {
		return false, "7d"
	}
	if q.H5Rem != nil && *q.H5Rem <= 0.5 && (q.H5ResetAt <= 0 || q.H5ResetAt > now) {
		return false, "5h"
	}
	return true, "ready"
}

// EffectiveScore ranks accounts for balanced routing (higher = preferred).
func (q *WebQuota) EffectiveScore(now float64) float64 {
	if q == nil {
		return -1
	}
	ok, _ := q.Available(now)
	if !ok {
		return -1
	}
	score := 50.0
	if q.H5Rem != nil {
		score = *q.H5Rem
		if q.D7Rem != nil && *q.D7Rem < score {
			score = *q.D7Rem
		}
	} else if q.D7Rem != nil {
		score = *q.D7Rem
	}
	// Prefer higher-allowance subscription tiers: Ultra 20x > Ultra 5x > Ultra > Pro > Free.
	switch q.Plan {
	case "Google AI Ultra 20x":
		score += 300
	case "Google AI Ultra 5x":
		score += 250
	case "Google AI Ultra":
		score += 200
	case "Google AI Pro":
		score += 100
	}
	return score
}

// PoolSummary aggregates capacity metrics across all discovered Gemini Web accounts.
type PoolSummary struct {
	TotalAccounts int     `json:"total_accounts"`
	PaidAccounts  int     `json:"paid_accounts"`
	ReadyAccounts int     `json:"ready_accounts"`
	CoolingCount  int     `json:"cooling_count"`
	H5Sum         float64 `json:"h5_sum"`
	D7Sum         float64 `json:"d7_sum"`
	KnownCount    int     `json:"known_count"`
	OldestAt      float64 `json:"oldest_at,omitempty"`
}

// TaskStatus describes the lifecycle state of a delegated Gemini Web task.
type TaskStatus string

const (
	TaskQueued     TaskStatus = "queued"
	TaskRunning    TaskStatus = "running"
	TaskCompleted  TaskStatus = "completed"
	TaskNeedsHuman TaskStatus = "needs_human"
	TaskFailed     TaskStatus = "failed"
	TaskCancelled  TaskStatus = "cancelled"
)

// TaskReport is the compact structured summary produced by a delegated Gemini Web run.
type TaskReport struct {
	TaskID       string   `json:"task_id,omitempty"`
	Status       string   `json:"status,omitempty"`
	Summary      string   `json:"summary"`
	FilesChanged []string `json:"files_changed,omitempty"`
	Verification string   `json:"verification,omitempty"`
	NextSteps    string   `json:"next_steps,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

// DelegateTask persists metadata and results for one task delegated to Gemini Web.
type DelegateTask struct {
	ID               string      `json:"id"`
	Account          string      `json:"account,omitempty"`
	AuthUser         int         `json:"auth_user"`
	FailoverFrom     string      `json:"failover_from,omitempty"`
	Mode             string      `json:"mode"`                   // "devmode" | "chat" | "bridge"
	Model            string      `json:"model"`                  // "pro" | "thinking" | "fast" | ""
	ServedModel      string      `json:"served_model,omitempty"` // verified actual model label served (e.g. "4 Neon")
	Prompt           string      `json:"prompt"`
	Workspace        string      `json:"workspace"`
	ReadOnly         bool        `json:"read_only"`
	ToolBridge       bool        `json:"tool_bridge,omitempty"`
	Status           TaskStatus  `json:"status"`
	StartedAt        float64     `json:"started_at"`
	UpdatedAt        float64     `json:"updated_at"`
	FinishedAt       float64     `json:"finished_at,omitempty"`
	ToolCalls        int         `json:"tool_calls"`
	BridgeRounds     int         `json:"bridge_rounds,omitempty"`
	FilesChanged     []string    `json:"files_changed,omitempty"`
	Report           *TaskReport `json:"report,omitempty"`
	ReplyExcerpt     string      `json:"reply_excerpt,omitempty"`
	PageURL          string      `json:"page_url,omitempty"`
	SavedTo          string      `json:"saved_to,omitempty"`
	SavedImages      []string    `json:"saved_images,omitempty"`
	SavedVideos      []string    `json:"saved_videos,omitempty"`
	SavedAudio       []string    `json:"saved_audio,omitempty"`
	CanvasTitle      string      `json:"canvas_title,omitempty"`
	Sources          []string    `json:"sources,omitempty"`
	DirectConvID     string      `json:"direct_conv_id,omitempty"`
	DirectRespID     string      `json:"direct_resp_id,omitempty"`
	DirectChoiceID   string      `json:"direct_choice_id,omitempty"`
	NeedsHumanReason string      `json:"needs_human_reason,omitempty"`
	QuotaNote        string      `json:"quota_note,omitempty"`
	Error            string      `json:"error,omitempty"`
}

// WebState is persisted under <StateDir>/web-state.json (0600).
type WebState struct {
	CDPURL        string          `json:"cdp_url,omitempty"`
	DefaultModel  string          `json:"default_model,omitempty"`
	Strategy      string          `json:"strategy,omitempty"` // "balanced" (default) | "drain"
	Policy        string          `json:"policy,omitempty"`   // "balanced" (default) | "aggressive" | "quota-guard" | "manual"
	ActiveAccount string          `json:"active_account,omitempty"`
	Accounts      []*WebQuota     `json:"accounts,omitempty"`
	LastQuota     *WebQuota       `json:"last_quota,omitempty"`
	Tasks         []*DelegateTask `json:"tasks,omitempty"`
	Audit         []AuditEntry    `json:"audit,omitempty"`
}

// ControlStatusPayload is returned by GET /_control/status on a live gateway.
type ControlStatusPayload struct {
	Gateway      *GatewayInfo `json:"gateway"`
	ToolCount    int          `json:"tool_count"`
	SnapshotCnt  int          `json:"snapshot_count"`
	RecentAudit  []AuditEntry `json:"recent_audit,omitempty"`
	ActiveTaskID string       `json:"active_task_id,omitempty"`
}

func nowUnix() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

func floatPtr(v float64) *float64 {
	return &v
}
