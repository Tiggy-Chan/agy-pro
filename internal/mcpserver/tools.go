package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Tiggy-Chan/agy-pro/internal/colab"
	"github.com/Tiggy-Chan/agy-pro/internal/desktop"
	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/usage"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func toolDefinitions() []map[string]any {
	modelAndApp := map[string]any{"ui": map[string]any{"visibility": []string{"model", "app"}}}
	paneMeta := map[string]any{
		"ui": map[string]any{"resourceUri": AppResourceURI},
		"com.google.antigravity/ui": map[string]any{
			"entrypoints": []map[string]any{
				{"type": "aux_pane", "title": "agy-pro"},
				{"type": "global", "title": "agy-pro"},
			},
		},
	}

	base := []map[string]any{
		{
			"name":        "open_dashboard",
			"title":       "agy-pro Workbench",
			"description": "Open the interactive agy-pro Workbench (dual-pool Gemini & Claude quota status, Desktop 429 hot-swap & routing strategy, cross-surface session search & safe idle handoff, Google Colab GPU monitor & runner, unified Desktop+CLI token usage, and Gemini Web Pro AI bridge & live web quota).",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			"_meta":       paneMeta,
		},
		{
			"name":        "get_pool_status",
			"title":       "Get Account Pool & Desktop Status",
			"description": "Return all vault accounts' independent Gemini 5h/7d and Claude/GPT 5h/7d quotas, per-pool cooldowns, aggregate dual-pool remaining totals, routing strategy (drain/balanced), active account, and live `agy-pro app` Desktop hot-swap status.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"refresh": map[string]any{"type": "boolean", "description": "Probe live quotas across all accounts (default false uses cached snapshots)."},
					"mask":    map[string]any{"type": "boolean", "description": "Mask account emails for privacy."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "set_strategy",
			"title":       "Set Account Routing Strategy",
			"description": "Configure the multi-account routing strategy: 'drain' (deplete current account before advancing) or 'balanced' (prefer the available account with the highest remaining quota).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"strategy": map[string]any{"type": "string", "enum": []string{"drain", "balanced"}, "description": "Routing strategy ('drain' or 'balanced')."},
				},
				"required": []string{"strategy"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "switch_account",
			"title":       "Switch & Lock Active Account",
			"description": "Hot-swap and lock onto a specific vault account (email or unique substring) in-place without restarting, ignoring reserve/balanced bounce-back until unlocked or 429 failover. Pass unpin=true to release the manual lock and resume automatic routing.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account": map[string]any{"type": "string", "description": "Target account email or unique substring (required unless unpin=true)."},
					"unpin":   map[string]any{"type": "boolean", "description": "Set true to unlock a manually pinned account and resume automatic routing."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "search_sessions",
			"title":       "Search Desktop & CLI Sessions",
			"description": "Run instant FTS5 full-text search across Antigravity Desktop and/or CLI conversations (or list recent sessions when query is empty), identifying which surface owns each session's files for safe handoff.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":   map[string]any{"type": "string", "description": "Full-text search query (leave empty to list recent sessions)."},
					"surface": map[string]any{"type": "string", "enum": []string{"all", "desktop", "cli"}, "description": "Which surface(s) to query (default all)."},
					"limit":   map[string]any{"type": "integer", "description": "Maximum results (default 25, max 100)."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "handoff_session",
			"title":       "Safe Offline Session Handoff (CLI <-> Desktop)",
			"description": "Safely clone an idle conversation (.db with verified WAL checkpoint + brain/ + summary row) between Antigravity CLI and Desktop without modifying the source. Refuses if the session is actively locked on either surface.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conv_id": map[string]any{"type": "string", "description": "Full conversation UUID or unambiguous prefix."},
					"to":      map[string]any{"type": "string", "enum": []string{"desktop", "cli"}, "description": "Target surface ('desktop' or 'cli')."},
					"from":    map[string]any{"type": "string", "enum": []string{"desktop", "cli"}, "description": "Optional source surface (defaults to opposite of 'to')."},
					"force":   map[string]any{"type": "boolean", "description": "Overwrite if target surface already contains this session."},
					"dry_run": map[string]any{"type": "boolean", "description": "Preview without writing to disk."},
				},
				"required": []string{"conv_id", "to"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "get_token_usage",
			"title":       "Get Unified Token Usage & Value Estimate",
			"description": "Scan local Antigravity Desktop and/or CLI conversation databases to return total tokens, estimated equivalent API USD value, cache hit savings, daily trend, per-model/project/account breakdowns.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"range":  map[string]any{"type": "string", "enum": []string{"today", "7d", "30d", "month", "all"}, "description": "Time window (default 7d)."},
					"source": map[string]any{"type": "string", "enum": []string{"all", "desktop", "cli"}, "description": "Which surface DBs to scan (default all)."},
					"mask":   map[string]any{"type": "boolean", "description": "Mask account emails in by_account stats."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "get_colab_status",
			"title":       "Get Google Colab GPU Pool Status",
			"description": "Query Google Colab Compute Units balances, hourly burn rates, unlocked GPUs/TPUs, 90-day FIFO expiry, and active VMs across all vault accounts (zero extra login).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"refresh": map[string]any{"type": "boolean", "description": "Fetch live balances from Google Colab (default true)."},
					"mask":    map[string]any{"type": "boolean", "description": "Mask account emails."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "create_colab_runtime",
			"title":       "Create Colab GPU/TPU Runtime",
			"description": "Allocate a Google Colab CPU/GPU/TPU runtime and wait for Jupyter kernel readiness. Supports comma-separated fallback chains like gpu='G4,A100,L4'.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"gpu":      map[string]any{"type": "string", "description": "GPU or fallback chain (e.g. 'L4', 'G4,A100,L4', 'T4')."},
					"tpu":      map[string]any{"type": "string", "description": "TPU or fallback chain (e.g. 'V6E1,V5E1')."},
					"high_mem": map[string]any{"type": "boolean", "description": "Request High-RAM when supported by the accelerator."},
					"account":  map[string]any{"type": "string", "description": "Optional target account email or substring."},
					"session":  map[string]any{"type": "string", "description": "Optional custom session name."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "run_colab_code",
			"title":       "Run Python Code on Colab GPU",
			"description": "Execute Python/IPython code on a live Google Colab runtime over Jupyter WebSocket. Can auto-provision a GPU if none is active and auto-stop when finished to prevent wasted CU.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code":        map[string]any{"type": "string", "description": "Python or IPython code to execute in /content."},
					"session":     map[string]any{"type": "string", "description": "Target session name (optional if one session is active)."},
					"gpu":         map[string]any{"type": "string", "description": "Auto-provision this GPU (or fallback chain like 'G4,A100,L4') if no session exists."},
					"account":     map[string]any{"type": "string", "description": "Optional target account email or substring."},
					"auto_stop":   map[string]any{"type": "boolean", "description": "Stop and release the VM immediately after execution finishes."},
					"timeout_sec": map[string]any{"type": "integer", "description": "Execution timeout in seconds (default 600)."},
				},
				"required": []string{"code"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "stop_colab_runtime",
			"title":       "Stop Colab Runtime(s)",
			"description": "Terminate a specific Colab session or all active VMs across an account / entire pool, then verify 0.00 CU/hr burn rate.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session": map[string]any{"type": "string", "description": "Specific session name or endpoint to stop."},
					"account": map[string]any{"type": "string", "description": "Limit stop to one account."},
					"all":     map[string]any{"type": "boolean", "description": "Stop ALL active VMs across target account(s)."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "colab_list_files",
			"title":       "List Colab Remote Files",
			"description": "List files and directories under /content (or a subpath) on an active Google Colab VM.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string", "description": "Remote directory path (default '/content')."},
					"session": map[string]any{"type": "string", "description": "Target session name."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "colab_upload_file",
			"title":       "Upload File to Colab VM",
			"description": "Upload a local file to /content on an active Google Colab VM.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"local_path":  map[string]any{"type": "string", "description": "Absolute local file path."},
					"remote_path": map[string]any{"type": "string", "description": "Destination remote path (default '/content/<basename>')."},
					"session":     map[string]any{"type": "string", "description": "Target session name."},
				},
				"required": []string{"local_path"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "colab_download_file",
			"title":       "Download File from Colab VM",
			"description": "Download a remote file from /content on an active Google Colab VM to local disk.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"remote_path": map[string]any{"type": "string", "description": "Remote file path on Colab VM (e.g. '/content/out.png')."},
					"local_path":  map[string]any{"type": "string", "description": "Local destination file path."},
					"session":     map[string]any{"type": "string", "description": "Target session name."},
				},
				"required": []string{"remote_path", "local_path"},
			},
			"_meta": modelAndApp,
		},
	}
	return append(base, webToolDefinitions(modelAndApp)...)
}

func toolErr(msg string) callToolResult {
	return callToolResult{
		Content: []textContent{{Type: "text", Text: "Error: " + msg}},
		IsError: true,
	}
}

func toolOK(summary string, structured any) callToolResult {
	return callToolResult{
		Content:           []textContent{{Type: "text", Text: summary}},
		StructuredContent: structured,
	}
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (callToolResult, bool) {
	switch name {
	case "open_dashboard":
		return s.toolOpenDashboard(ctx), false
	case "get_pool_status":
		return s.toolGetPoolStatus(ctx, rawArgs), false
	case "set_strategy":
		return s.toolSetStrategy(rawArgs), false
	case "switch_account":
		return s.toolSwitchAccount(ctx, rawArgs), false
	case "search_sessions":
		return s.toolSearchSessions(rawArgs), false
	case "handoff_session":
		return s.toolHandoffSession(rawArgs), false
	case "get_token_usage":
		return s.toolGetTokenUsage(rawArgs), false
	case "get_colab_status":
		return s.toolGetColabStatus(ctx, rawArgs), false
	case "create_colab_runtime":
		return s.toolCreateColabRuntime(ctx, rawArgs), false
	case "run_colab_code":
		return s.toolRunColabCode(ctx, rawArgs), false
	case "stop_colab_runtime":
		return s.toolStopColabRuntime(ctx, rawArgs), false
	case "colab_list_files":
		return s.toolColabListFiles(ctx, rawArgs), false
	case "colab_upload_file":
		return s.toolColabUploadFile(ctx, rawArgs), false
	case "colab_download_file":
		return s.toolColabDownloadFile(ctx, rawArgs), false
	case "get_web_status":
		return s.toolGetWebStatus(ctx, rawArgs), false
	case "get_web_quota":
		return s.toolGetWebQuota(ctx, rawArgs), false
	case "web_agent_run":
		return s.toolWebAgentRun(ctx, rawArgs), false
	case "web_agent_status":
		return s.toolWebAgentStatus(rawArgs), false
	case "web_agent_cancel":
		return s.toolWebAgentCancel(rawArgs), false
	case "web_browser_login":
		return s.toolWebBrowserLogin(rawArgs), false
	case "web_set_account":
		return s.toolWebSetAccount(rawArgs), false
	case "web_gateway_control":
		return s.toolWebGatewayControl(ctx, rawArgs), false
	case "set_web_workspace":
		return s.toolSetWebWorkspace(ctx, rawArgs), false
	case "web_agent_rollback":
		return s.toolWebAgentRollback(ctx, rawArgs), false
	case "gemini_web_ask":
		return s.toolGeminiWebAsk(ctx, rawArgs), false
	case "gemini_web_deep_research":
		return s.toolGeminiWebDeepResearch(ctx, rawArgs), false
	case "gemini_web_analyze_media":
		return s.toolGeminiWebAnalyzeMedia(ctx, rawArgs), false
	case "gemini_web_image":
		return s.toolGeminiWebImage(ctx, rawArgs), false
	case "gemini_web_video":
		return s.toolGeminiWebVideo(ctx, rawArgs), false
	case "gemini_web_music":
		return s.toolGeminiWebMusic(ctx, rawArgs), false
	case "gemini_web_canvas":
		return s.toolGeminiWebCanvas(ctx, rawArgs), false
	case "gemini_web_workspace":
		return s.toolGeminiWebWorkspace(ctx, rawArgs), false
	case "gemini_web_task":
		return s.toolGeminiWebTask(ctx, rawArgs), false
	default:
		return callToolResult{}, true
	}
}

func (s *Server) collectPoolSnapshot(ctx context.Context, refresh, mask bool) (string, map[string]any) {
	accounts := s.vault.ListAccounts()
	st := s.vault.LoadState()
	order := s.vault.OrderedEmails(accounts, st)
	now := float64(time.Now().UnixNano()) / 1e9

	if refresh && len(order) > 0 {
		targets := make([]*vault.Account, 0, len(order))
		for _, e := range order {
			targets = append(targets, accounts[e])
		}
		fresh := quota.RefreshAll(targets, s.agyBin, quota.DefaultProbeMaxWorkers, 35*time.Second, nil)
		_ = s.vault.UpdateState(func(ws *vault.State) {
			for e, q := range fresh {
				if q != nil {
					ws.Quotas[e] = q
					router.ReconcileCooldownWithQuota(ws, e, q)
				}
			}
		})
		st = s.vault.LoadState()
		now = float64(time.Now().UnixNano()) / 1e9
	}

	router.PruneExpiredCooldowns(st, now)
	quotas := quota.Effective(st, now)
	liveDesktop, _ := desktop.QueryLiveStatus(ctx, s.vault.StateDir)
	liveCLI, _ := queryCLICtrlStatus(ctx)

	type acctRow struct {
		Email            string   `json:"email"`
		Display          string   `json:"display"`
		Active           bool     `json:"active"`
		Locked           bool     `json:"locked,omitempty"`
		LowQuota         bool     `json:"low_quota,omitempty"`
		Available        bool     `json:"available"`
		Status           string   `json:"status"`
		GeminiAvailable  bool     `json:"gemini_available"`
		GeminiStatus     string   `json:"gemini_status"`
		GeminiCoolingSec int      `json:"gemini_cooling_sec,omitempty"`
		ClaudeAvailable  bool     `json:"claude_available"`
		ClaudeStatus     string   `json:"claude_status"`
		ClaudeCoolingSec int      `json:"claude_cooling_sec,omitempty"`
		H5Rem            *float64 `json:"h5_rem,omitempty"`
		D7Rem            *float64 `json:"d7_rem,omitempty"`
		C5Rem            *float64 `json:"c5_rem,omitempty"`
		C7Rem            *float64 `json:"c7_rem,omitempty"`
		H5Reset          float64  `json:"h5_reset,omitempty"`
		D7Reset          float64  `json:"d7_reset,omitempty"`
		C5Reset          float64  `json:"c5_reset,omitempty"`
		C7Reset          float64  `json:"c7_reset,omitempty"`
		Error            string   `json:"error,omitempty"`
	}

	activeEmail := st.Active
	pinnedEmail := ""
	isLocked := false
	if liveDesktop != nil && liveDesktop.ActiveEmail != "" {
		activeEmail = liveDesktop.ActiveEmail
		pinnedEmail = liveDesktop.PinnedEmail
		isLocked = liveDesktop.Locked
	} else if liveCLI != nil && liveCLI.Email != "" {
		activeEmail = liveCLI.Email
		pinnedEmail = liveCLI.PinnedEmail
		isLocked = liveCLI.Locked
	}
	dp := router.SummarizeDualPool(order, st, quotas, now)
	strat := vault.EffectiveStrategy(st)
	rows := make([]acctRow, 0, len(order))
	var lines []string
	for _, e := range order {
		gOK, gWhy := router.AccountAvailabilityForPool(e, router.PoolGemini, st, quotas, now)
		cOK, cWhy := router.AccountAvailabilityForPool(e, router.PoolClaude, st, quotas, now)
		gRemSec, _ := router.PoolCooldownRemaining(e, router.PoolGemini, st, now)
		cRemSec, _ := router.PoolCooldownRemaining(e, router.PoolClaude, st, now)
		q := quotas[e]
		lowQuota := gOK && st.ReservePct > 0 && !router.AboveReserveForPool(q, router.PoolGemini, st.ReservePct)
		disp := ui.DisplayEmail(e, mask)
		row := acctRow{
			Email:            e,
			Display:          disp,
			Active:           e == activeEmail,
			Locked:           isLocked && pinnedEmail == e,
			LowQuota:         lowQuota,
			Available:        gOK,
			Status:           gWhy,
			GeminiAvailable:  gOK,
			GeminiStatus:     gWhy,
			GeminiCoolingSec: int(gRemSec),
			ClaudeAvailable:  cOK,
			ClaudeStatus:     cWhy,
			ClaudeCoolingSec: int(cRemSec),
		}
		if mask {
			row.Email = disp
		}
		if q != nil {
			row.H5Rem, row.D7Rem = q.H5Rem, q.D7Rem
			row.C5Rem, row.C7Rem = q.C5Rem, q.C7Rem
			row.H5Reset, row.D7Reset = q.H5Reset, q.D7Reset
			row.C5Reset, row.C7Reset = q.C5Reset, q.C7Reset
			row.Error = q.Error
		}
		rows = append(rows, row)

		mark := " "
		if e == activeEmail {
			mark = "*"
		}
		g5, g7, c5, c7 := "-", "-", "-", "-"
		if q != nil && q.H5Rem != nil {
			g5 = fmt.Sprintf("%.0f%%", *q.H5Rem)
		}
		if q != nil && q.D7Rem != nil {
			g7 = fmt.Sprintf("%.0f%%", *q.D7Rem)
		}
		if q != nil && q.C5Rem != nil {
			c5 = fmt.Sprintf("%.0f%%", *q.C5Rem)
		}
		if q != nil && q.C7Rem != nil {
			c7 = fmt.Sprintf("%.0f%%", *q.C7Rem)
		}
		lines = append(lines, fmt.Sprintf("%s %s | G:%s/%s (%s) | C:%s/%s (%s)", mark, disp, g5, g7, gWhy, c5, c7, cWhy))
	}

	deskMap := map[string]any{"managed": false}
	deskSummary := "Desktop hot-swap: not managed (launch with `agy-pro app`)"
	if liveDesktop != nil {
		cp := liveDesktop.PublicCopy()
		if mask {
			cp.ActiveEmail = ui.DisplayEmail(cp.ActiveEmail, true)
		}
		deskMap = map[string]any{
			"managed":        true,
			"active_email":   cp.ActiveEmail,
			"pinned_email":   ui.DisplayEmail(cp.PinnedEmail, mask),
			"locked":         cp.Locked,
			"failover_count": cp.FailoverCount,
			"proxy_addr":     cp.ProxyAddr,
			"last_reason":    cp.LastSwitchReason,
		}
		deskSummary = fmt.Sprintf("Desktop hot-swap: ACTIVE (%s, %d failovers)", cp.ActiveEmail, cp.FailoverCount)
		if cp.Locked {
			deskSummary += " [LOCKED]"
		}
	}

	summary := fmt.Sprintf("agy-pro Pool (%s · G %d/%d · C %d/%d ready) | %s\n%s",
		strat, dp.GeminiReady, len(order), dp.ClaudeReady, len(order), deskSummary, strings.Join(lines, "\n"))
	return summary, map[string]any{
		"version":      vault.Version,
		"strategy":     strat,
		"ready_count":  dp.GeminiReady,
		"total_count":  len(order),
		"dual_pool":    dp,
		"active":       ui.DisplayEmail(activeEmail, mask),
		"pinned_email": ui.DisplayEmail(pinnedEmail, mask),
		"locked":       isLocked,
		"reserve_pct":  st.ReservePct,
		"desktop":      deskMap,
		"accounts":     rows,
	}
}

func (s *Server) collectColabSnapshot(ctx context.Context, refresh, mask bool) (string, map[string]any) {
	accounts := s.vault.ListAccounts()
	st := s.vault.LoadState()
	order := s.vault.OrderedEmails(accounts, st)

	var statuses map[string]*colab.AccountStatus
	if refresh && len(order) > 0 {
		pCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		statuses = s.colabClient.ProbeAll(pCtx, order, s.colabTokens.Token, s.colabStore, colab.DefaultProbeMaxWorkers, nil)
		cancel()
	} else {
		statuses = s.colabStore.LoadState().Snapshots
	}

	type colabRow struct {
		Email       string   `json:"email"`
		Display     string   `json:"display"`
		Balance     float64  `json:"balance"`
		BurnHourly  float64  `json:"burn_hourly"`
		ActiveVMs   int      `json:"active_vms"`
		EligibleGPU []string `json:"eligible_gpus,omitempty"`
		ExpiryUnits float64  `json:"expiry_units,omitempty"`
		ExpiryDays  int      `json:"expiry_days,omitempty"`
		Error       string   `json:"error,omitempty"`
	}

	totalCU := 0.0
	totalBurn := 0.0
	totalVMs := 0
	rows := make([]colabRow, 0, len(order))
	var lines []string
	for _, e := range order {
		cs := statuses[e]
		disp := ui.DisplayEmail(e, mask)
		r := colabRow{Email: e, Display: disp}
		if mask {
			r.Email = disp
		}
		if cs != nil {
			r.Error = cs.Error
			if cs.CCU != nil {
				r.Balance = cs.CCU.CurrentBalance
				r.BurnHourly = cs.BurnRate()
				r.ActiveVMs = cs.ActiveCount()
				r.EligibleGPU = cs.CCU.EligibleGPUs
				totalCU += r.Balance
				totalBurn += r.BurnHourly
				totalVMs += r.ActiveVMs
			}
			if cs.Expiry != nil {
				r.ExpiryUnits = cs.Expiry.Units
				r.ExpiryDays = cs.Expiry.DaysUntilExpiry
			}
		}
		rows = append(rows, r)
		lines = append(lines, fmt.Sprintf("- %s: %.2f CU | %.2f CU/h | %d VM | GPUs: %s", disp, r.Balance, r.BurnHourly, r.ActiveVMs, strings.Join(r.EligibleGPU, ",")))
	}

	rawSess := s.colabStore.ListSessionsSorted("")
	type safeSess struct {
		Name        string `json:"name"`
		Email       string `json:"email"`
		Accelerator string `json:"accelerator"`
		Shape       string `json:"shape"`
		Endpoint    string `json:"endpoint"`
		WebURL      string `json:"web_url"`
	}
	sessionsOut := make([]safeSess, 0, len(rawSess))
	for _, rec := range rawSess {
		sessionsOut = append(sessionsOut, safeSess{
			Name:        rec.Name,
			Email:       ui.DisplayEmail(rec.Email, mask),
			Accelerator: rec.Accelerator,
			Shape:       rec.Shape,
			Endpoint:    rec.Endpoint,
			WebURL:      s.colabClient.WebURL(rec.Endpoint),
		})
	}

	summary := fmt.Sprintf("Colab Pool: %.2f CU total | %d active VM(s) | %.2f CU/h burn\n%s", totalCU, totalVMs, totalBurn, strings.Join(lines, "\n"))
	return summary, map[string]any{
		"total_cu":   totalCU,
		"total_burn": totalBurn,
		"active_vms": totalVMs,
		"accounts":   rows,
		"sessions":   sessionsOut,
	}
}

func (s *Server) collectUsageSnapshot(rangeStr, source string, mask bool) (string, map[string]any) {
	rk := usage.Range7Days
	switch strings.ToLower(strings.TrimSpace(rangeStr)) {
	case "today", "1d":
		rk = usage.RangeToday
	case "30d":
		rk = usage.Range30Days
	case "month":
		rk = usage.RangeMonth
	case "all":
		rk = usage.RangeAll
	default:
		rk = usage.Range7Days
	}
	src := strings.ToLower(strings.TrimSpace(source))
	if src == "" {
		src = "all"
	}

	now := time.Now()
	var reports []usage.Report
	if src == "all" || src == "cli" {
		reports = append(reports, usage.NewScanner("", "").Scan(rk, now))
	}
	if src == "all" || src == "desktop" {
		reports = append(reports, usage.NewScanner(usage.DesktopConversationsDir(), usage.DesktopSummaryDBPath()).Scan(rk, now))
	}
	rep := usage.MergeReports(rk, reports...)
	accts := usage.ScanAccountDispatch(s.vault.StateDir, s.vault.LogsDir, usage.Window{Kind: rk}, now)
	acctOut := make([]usage.AccountDispatchRow, 0, len(accts))
	for _, a := range accts {
		cp := a
		cp.Email = ui.DisplayEmail(cp.Email, mask)
		acctOut = append(acctOut, cp)
	}

	type mOut struct {
		Model      string  `json:"model"`
		Calls      int     `json:"calls"`
		Total      int64   `json:"total_tokens"`
		Output     int64   `json:"output_tokens"`
		CacheHit   float64 `json:"cache_hit_pct"`
		EstCostUSD float64 `json:"est_cost_usd"`
	}
	models := make([]mOut, 0, len(rep.ByModel))
	for i, m := range rep.ByModel {
		if i >= 12 {
			break
		}
		models = append(models, mOut{
			Model:      m.Model,
			Calls:      m.Stats.Calls,
			Total:      m.Stats.TotalTokens(),
			Output:     m.Stats.Output,
			CacheHit:   m.Stats.CacheHitPct(),
			EstCostUSD: m.Stats.CostUSD,
		})
	}
	type wOut struct {
		Workspace  string  `json:"workspace"`
		Sessions   int     `json:"sessions"`
		Calls      int     `json:"calls"`
		Total      int64   `json:"total_tokens"`
		EstCostUSD float64 `json:"est_cost_usd"`
	}
	workspaces := make([]wOut, 0, len(rep.ByWorkspace))
	for i, w := range rep.ByWorkspace {
		if i >= 10 {
			break
		}
		workspaces = append(workspaces, wOut{
			Workspace:  w.Workspace,
			Sessions:   w.Sessions,
			Calls:      w.Stats.Calls,
			Total:      w.Stats.TotalTokens(),
			EstCostUSD: w.Stats.CostUSD,
		})
	}

	summary := fmt.Sprintf("Token Usage (%s · %s): %s total · est. %s (cache saved %s, %.1f%% hit, %d calls, %d convs)",
		rk.Code(), src, usage.FmtTokens(rep.Total.TotalTokens()), usage.FmtUSD(rep.Total.CostUSD),
		usage.FmtUSD(rep.Total.CacheSavedUSD), rep.Total.CacheHitPct(), rep.Total.Calls, rep.ActiveConvs)
	return summary, map[string]any{
		"range":           rk.Code(),
		"source":          src,
		"total_tokens":    rep.Total.TotalTokens(),
		"input_tokens":    rep.Total.Input,
		"cache_read":      rep.Total.CacheRead,
		"output_tokens":   rep.Total.Output,
		"thinking":        rep.Total.Thinking,
		"cache_hit_pct":   rep.Total.CacheHitPct(),
		"est_cost_usd":    rep.Total.CostUSD,
		"cache_saved_usd": rep.Total.CacheSavedUSD,
		"calls":           rep.Total.Calls,
		"active_convs":    rep.ActiveConvs,
		"daily":           rep.Daily,
		"by_model":        models,
		"by_workspace":    workspaces,
		"by_account":      acctOut,
	}
}

func (s *Server) collectSessionsSnapshot(query, surface string, limit int) (string, map[string]any) {
	if limit <= 0 {
		limit = 25
	}
	if limit > 100 {
		limit = 100
	}
	surf := strings.ToLower(strings.TrimSpace(surface))
	if surf == "" {
		surf = sessions.SurfaceAll
	}
	home := vault.HomeDir()

	type sessRow struct {
		ID            string `json:"conversation_id"`
		Title         string `json:"title"`
		Surface       string `json:"surface"`
		Workspace     string `json:"workspace"`
		StepCount     int    `json:"step_count"`
		Running       bool   `json:"running"`
		ModifiedAt    string `json:"modified_at,omitempty"`
		Snippet       string `json:"snippet,omitempty"`
		HandoffTarget string `json:"handoff_target"`
		CanHandoff    bool   `json:"can_handoff"`
	}
	toRow := func(sess sessions.Session, snippet string) sessRow {
		target := sessions.SurfaceDesktop
		if sess.Surface == sessions.SurfaceDesktop {
			target = sessions.SurfaceCLI
		}
		mod := ""
		if !sess.ModifiedAt.IsZero() {
			mod = sess.ModifiedAt.Format("2006-01-02 15:04")
		}
		title := strings.TrimSpace(sess.Title)
		if title == "" {
			title = strings.TrimSpace(sess.Preview)
		}
		if title == "" {
			title = sess.ID
		}
		hasDB := false
		if sessions.IsSafeConvID(sess.ID) {
			if info, err := os.Stat(filepath.Join(sessions.SurfaceDirFor(sess.Surface), "conversations", sess.ID+".db")); err == nil && !info.IsDir() {
				hasDB = true
			}
		}
		return sessRow{
			ID:            sess.ID,
			Title:         title,
			Surface:       sess.Surface,
			Workspace:     sess.PrimaryWorkspace(home),
			StepCount:     sess.Steps,
			Running:       sess.Running,
			ModifiedAt:    mod,
			Snippet:       snippet,
			HandoffTarget: target,
			CanHandoff:    hasDB,
		}
	}

	rows := make([]sessRow, 0)
	trimmedQ := strings.TrimSpace(query)
	if trimmedQ != "" {
		hits, _ := sessions.SearchFullTextSurfaces(surf, trimmedQ, limit)
		for _, h := range hits {
			rows = append(rows, toRow(h.Session, h.Snippet))
		}
	} else {
		list, _ := sessions.ListSurfaces(surf, limit)
		for _, sess := range list {
			rows = append(rows, toRow(sess, ""))
		}
	}

	summary := fmt.Sprintf("Sessions (%s · query=%q): %d result(s)", surf, trimmedQ, len(rows))
	return summary, map[string]any{
		"query":    trimmedQ,
		"surface":  surf,
		"count":    len(rows),
		"sessions": rows,
	}
}

func (s *Server) toolOpenDashboard(ctx context.Context) callToolResult {
	poolText, poolData := s.collectPoolSnapshot(ctx, false, false)
	colabText, colabData := s.collectColabSnapshot(ctx, false, false)
	usageText, usageData := s.collectUsageSnapshot("7d", "all", false)
	_, sessData := s.collectSessionsSnapshot("", "all", 20)
	webText, webData := s.collectWebSnapshot(ctx, false, false, false)
	return toolOK(
		poolText+"\n\n"+colabText+"\n\n"+usageText+"\n\n"+webText,
		map[string]any{
			"pool":     poolData,
			"colab":    colabData,
			"usage":    usageData,
			"sessions": sessData,
			"web":      webData,
		},
	)
}

func (s *Server) toolSetStrategy(rawArgs json.RawMessage) callToolResult {
	var args struct {
		Strategy string `json:"strategy"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Strategy) == "" {
		return toolErr("strategy parameter is required ('drain' or 'balanced')")
	}
	norm, ok := vault.NormalizeStrategy(args.Strategy)
	if !ok {
		return toolErr("strategy must be 'drain' or 'balanced'")
	}
	if err := s.vault.UpdateState(func(ws *vault.State) {
		ws.Strategy = norm
	}); err != nil {
		return toolErr(err.Error())
	}
	return toolOK("Routing strategy set to "+norm, map[string]any{"strategy": norm})
}

func (s *Server) toolSearchSessions(rawArgs json.RawMessage) callToolResult {
	var args struct {
		Query   string `json:"query"`
		Surface string `json:"surface"`
		Limit   int    `json:"limit"`
	}
	args.Surface = sessions.SurfaceAll
	args.Limit = 25
	_ = json.Unmarshal(rawArgs, &args)
	txt, data := s.collectSessionsSnapshot(args.Query, args.Surface, args.Limit)
	return toolOK(txt, data)
}

func (s *Server) toolHandoffSession(rawArgs json.RawMessage) callToolResult {
	var args struct {
		ConvID string `json:"conv_id"`
		To     string `json:"to"`
		From   string `json:"from"`
		Force  bool   `json:"force"`
		DryRun bool   `json:"dry_run"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.ConvID) == "" || strings.TrimSpace(args.To) == "" {
		return toolErr("conv_id and to ('desktop' or 'cli') are required")
	}
	res, err := sessions.HandoffSession(sessions.HandoffOptions{
		ConvID:      args.ConvID,
		FromSurface: args.From,
		ToSurface:   args.To,
		Force:       args.Force,
		DryRun:      args.DryRun,
	})
	if err != nil {
		return toolErr(err.Error())
	}
	verb := "Cloned"
	if res.DryRun {
		verb = "Dry-run preview"
	}
	msg := fmt.Sprintf("%s %s (%s -> %s, %s)", verb, res.ConvID, res.FromSurface, res.ToSurface, sessions.FmtBytes(res.CopiedDBBytes))
	if res.SummaryWarning != "" {
		msg += " (summary warning: " + res.SummaryWarning + ")"
	}
	return toolOK(msg, res)
}

func (s *Server) toolGetPoolStatus(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Refresh bool `json:"refresh"`
		Mask    bool `json:"mask"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	txt, data := s.collectPoolSnapshot(ctx, args.Refresh, args.Mask)
	return toolOK(txt, data)
}

func matchVaultAccount(order []string, needle string) (string, error) {
	q := strings.ToLower(strings.TrimSpace(needle))
	for _, e := range order {
		if e == q {
			return e, nil
		}
	}
	var hits []string
	for _, e := range order {
		if strings.Contains(e, q) {
			hits = append(hits, e)
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	if len(hits) > 1 {
		return "", fmt.Errorf("ambiguous account match for %q: %s", needle, strings.Join(hits, ", "))
	}
	return "", fmt.Errorf("no matching account found for %q", needle)
}

type cliCtrlStatus struct {
	Email       string `json:"email"`
	PinnedEmail string `json:"pinned_email"`
	Locked      bool   `json:"locked"`
	Switches    int    `json:"switches"`
}

func loopbackCtrlClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
}

func queryCLICtrlStatus(ctx context.Context) (*cliCtrlStatus, bool) {
	ctrlURL := strings.TrimSpace(os.Getenv(vault.CtrlURLEnvKey))
	ctrlTok := strings.TrimSpace(os.Getenv(vault.CtrlTokenEnvKey))
	if ctrlURL == "" || ctrlTok == "" {
		return nil, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(ctrlURL, "/")+"/_agy_pro/status", nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+ctrlTok)
	resp, err := loopbackCtrlClient(2 * time.Second).Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var out cliCtrlStatus
	if json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&out) != nil || out.Email == "" {
		return nil, false
	}
	return &out, true
}

func requestCLICtrlSwitch(ctx context.Context, target string, unpin bool) (string, bool, bool, error) {
	ctrlURL := strings.TrimSpace(os.Getenv(vault.CtrlURLEnvKey))
	ctrlTok := strings.TrimSpace(os.Getenv(vault.CtrlTokenEnvKey))
	if ctrlURL == "" || ctrlTok == "" {
		return "", false, false, nil
	}
	payload, _ := json.Marshal(map[string]any{
		"target": target,
		"unpin":  unpin,
		"reason": "mcp switch_account",
	})
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(ctrlURL, "/")+"/_agy_pro/switch", bytes.NewReader(payload))
	if err != nil {
		return "", false, true, err
	}
	req.Header.Set("Authorization", "Bearer "+ctrlTok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := loopbackCtrlClient(20 * time.Second).Do(req)
	if err != nil {
		return "", false, true, err
	}
	defer resp.Body.Close()
	var out struct {
		NewEmail string `json:"new_email"`
		Locked   bool   `json:"locked"`
		Error    string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&out)
	if resp.StatusCode != http.StatusOK {
		msg := out.Error
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return "", false, true, errors.New(msg)
	}
	return out.NewEmail, out.Locked, true, nil
}

func (s *Server) toolSwitchAccount(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Account string `json:"account"`
		Unpin   bool   `json:"unpin"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return toolErr("invalid arguments: " + err.Error())
	}

	if args.Unpin {
		active := s.vault.LoadState().Active
		unlockedDesktop := false
		unlockedCLI := false
		if live, err := desktop.RequestLiveUnpin(ctx, s.vault.StateDir); err == nil && live != nil {
			unlockedDesktop = true
			active = live.ActiveEmail
		} else if err != nil && !errors.Is(err, desktop.ErrNoManagedSession) {
			return toolErr("desktop unlock failed: " + err.Error())
		}
		if cur, _, hasCLI, err := requestCLICtrlSwitch(ctx, "", true); hasCLI {
			if err != nil {
				return toolErr("CLI unlock failed: " + err.Error())
			}
			unlockedCLI = true
			if cur != "" {
				active = cur
			}
		}
		msg := "Unlocked manual account lock; automatic routing resumed."
		if !unlockedDesktop && !unlockedCLI {
			msg = "No live locked session active (automatic routing is already in effect)."
		}
		return toolOK(msg, map[string]any{
			"active":           active,
			"locked":           false,
			"pinned_email":     "",
			"desktop_unlocked": unlockedDesktop,
			"cli_unlocked":     unlockedCLI,
		})
	}

	if strings.TrimSpace(args.Account) == "" {
		return toolErr("account parameter is required (or pass unpin=true)")
	}
	accounts := s.vault.ListAccounts()
	st := s.vault.LoadState()
	order := s.vault.OrderedEmails(accounts, st)
	matched, mErr := matchVaultAccount(order, args.Account)
	if mErr != nil {
		return toolErr(mErr.Error())
	}

	desktopSwapped := false
	cliSwapped := false
	locked := false

	live, err := desktop.RequestLiveSwitch(ctx, s.vault.StateDir, matched, "mcp switch_account")
	if err == nil && live != nil {
		desktopSwapped = true
		locked = live.Locked
	} else if err != nil && !errors.Is(err, desktop.ErrNoManagedSession) {
		return toolErr("live Desktop hot-swap failed: " + err.Error())
	}

	if _, cliLocked, hasCLI, cliErr := requestCLICtrlSwitch(ctx, matched, false); hasCLI {
		if cliErr != nil {
			return toolErr("live CLI hot-swap failed: " + cliErr.Error())
		}
		cliSwapped = true
		if cliLocked {
			locked = true
		}
	}

	if !desktopSwapped && !cliSwapped {
		_ = s.vault.UpdateState(func(ws *vault.State) {
			ws.Active = matched
			ws.Order = order
			delete(ws.Cooldowns, matched)
			delete(ws.PoolCooldowns, matched)
		})
		if acct := accounts[matched]; acct != nil {
			_ = s.vault.ActivateToken(acct)
		}
	}

	msg := fmt.Sprintf("Switched active account to %s", matched)
	if desktopSwapped {
		msg += " (live Desktop hot-swap & locked)"
	} else if cliSwapped {
		msg += " (live CLI hot-swap & locked)"
	}
	return toolOK(msg, map[string]any{
		"active":          matched,
		"locked":          locked,
		"desktop_swapped": desktopSwapped,
		"cli_swapped":     cliSwapped,
	})
}

func (s *Server) toolGetTokenUsage(rawArgs json.RawMessage) callToolResult {
	var args struct {
		Range  string `json:"range"`
		Source string `json:"source"`
		Mask   bool   `json:"mask"`
	}
	args.Range = "7d"
	args.Source = "all"
	_ = json.Unmarshal(rawArgs, &args)
	txt, data := s.collectUsageSnapshot(args.Range, args.Source, args.Mask)
	return toolOK(txt, data)
}

func (s *Server) toolGetColabStatus(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	args := struct {
		Refresh *bool `json:"refresh"`
		Mask    bool  `json:"mask"`
	}{}
	_ = json.Unmarshal(rawArgs, &args)
	refresh := true
	if args.Refresh != nil {
		refresh = *args.Refresh
	}
	txt, data := s.collectColabSnapshot(ctx, refresh, args.Mask)
	return toolOK(txt, data)
}

func (s *Server) resolveColabAccount(ctx context.Context, acctNeedle string, cands []colab.HardwareCandidate) (string, []colab.HardwareCandidate, error) {
	accounts := s.vault.ListAccounts()
	st := s.vault.LoadState()
	order := s.vault.OrderedEmails(accounts, st)
	if len(order) == 0 {
		return "", nil, fmt.Errorf("account pool is empty")
	}
	active := st.Active
	if accounts[active] == nil {
		active = order[0]
	}
	if strings.TrimSpace(acctNeedle) != "" {
		matched, mErr := matchVaultAccount(order, acctNeedle)
		if mErr != nil {
			return "", nil, mErr
		}
		return matched, cands, nil
	}
	// Active-account-first: probe only active first to avoid sweeping the entire vault on every launch.
	statuses := map[string]*colab.AccountStatus{}
	if active != "" {
		statuses[active] = s.colabClient.ProbeAccount(ctx, active, s.colabTokens.Token, s.colabStore)
		if chosen, filtered, _ := colab.PickAccountForCandidates([]string{active}, active, statuses, cands); chosen != "" {
			return chosen, filtered, nil
		}
	}
	var others []string
	for _, e := range order {
		if e != active {
			others = append(others, e)
		}
	}
	if len(others) > 0 {
		for k, v := range s.colabClient.ProbeAll(ctx, others, s.colabTokens.Token, s.colabStore, colab.DefaultProbeMaxWorkers, nil) {
			statuses[k] = v
		}
	}
	chosen, filtered, note := colab.PickAccountForCandidates(order, active, statuses, cands)
	if chosen == "" {
		return "", nil, fmt.Errorf("%s", note)
	}
	return chosen, filtered, nil
}

func (s *Server) toolCreateColabRuntime(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		GPU     string `json:"gpu"`
		TPU     string `json:"tpu"`
		HighMem bool   `json:"high_mem"`
		Account string `json:"account"`
		Session string `json:"session"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return toolErr(err.Error())
		}
	}
	cands, err := colab.ResolveHardwareList(args.GPU, args.TPU, args.HighMem)
	if err != nil {
		return toolErr(err.Error())
	}
	email, filtered, err := s.resolveColabAccount(ctx, args.Account, cands)
	if err != nil {
		return toolErr(err.Error())
	}
	assign, chosen, err := s.colabClient.AssignFallbackWithRetry(ctx, email, filtered, s.colabTokens.Token, colab.AssignOptions{})
	if err != nil {
		return toolErr(err.Error())
	}
	name := strings.TrimSpace(args.Session)
	if name == "" {
		name = fmt.Sprintf("%s-%s", strings.ToLower(colab.HardwareLabel(assign.Accelerator)), uuid.New().String()[:6])
	}
	rec := &colab.SessionRecord{
		Name:           name,
		Email:          email,
		Endpoint:       assign.Endpoint,
		URL:            assign.Proxy.URL,
		Token:          assign.Proxy.Token,
		TokenExpiresAt: assign.Proxy.ExpiresAt,
		Variant:        string(chosen.Variant),
		Accelerator:    colab.HardwareLabel(assign.Accelerator),
		Shape:          chosen.Shape.DisplayLabel(),
		CreatedAt:      time.Now().UTC(),
	}
	if err := s.colabStore.PutSession(rec); err != nil {
		return toolErr(err.Error())
	}
	if err := s.colabClient.WaitReady(ctx, rec, 90*time.Second); err != nil {
		return toolErr(err.Error())
	}
	probe, _ := s.colabClient.ProbeHardware(ctx, rec)
	webURL := s.colabClient.WebURL(rec.Endpoint)
	summary := fmt.Sprintf("Colab runtime %s ready (%s · %s · %s)\nWeb: %s", rec.Name, rec.Accelerator, rec.Shape, rec.Email, webURL)
	if probe != nil && probe.GPUName != "" {
		summary += fmt.Sprintf("\nGPU: %s (%.1f GB VRAM) · RAM %.1f GB · Disk %.1f GB free", probe.GPUName, probe.VRAMTotalMB/1024, probe.RAMTotalGB, probe.DiskFreeGB)
	}
	return toolOK(summary, map[string]any{
		"name":        rec.Name,
		"email":       rec.Email,
		"accelerator": rec.Accelerator,
		"shape":       rec.Shape,
		"endpoint":    rec.Endpoint,
		"web_url":     webURL,
		"probe":       probe,
	})
}

func (s *Server) resolveLiveColabSession(ctx context.Context, sessionName string) (*colab.SessionRecord, error) {
	local := s.colabStore.ListSessionsSorted("")
	if len(local) > 0 {
		if rec, err := colab.ResolveSession(local, sessionName); err == nil {
			if fresh, fErr := s.colabClient.EnsureSessionFresh(ctx, rec, s.colabTokens.Token, s.colabStore); fErr == nil {
				return fresh, nil
			}
		}
	}
	accounts := s.vault.ListAccounts()
	st := s.vault.LoadState()
	order := s.vault.OrderedEmails(accounts, st)
	synced, _ := s.colabClient.SyncAllAccounts(ctx, order, s.colabTokens.Token, s.colabStore)
	return colab.ResolveSession(synced, sessionName)
}

func (s *Server) toolRunColabCode(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Code       string `json:"code"`
		Session    string `json:"session"`
		GPU        string `json:"gpu"`
		Account    string `json:"account"`
		AutoStop   bool   `json:"auto_stop"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Code) == "" {
		return toolErr("code parameter is required")
	}
	timeout := 10 * time.Minute
	if args.TimeoutSec > 0 {
		timeout = time.Duration(args.TimeoutSec) * time.Second
	}

	rec, err := s.resolveLiveColabSession(ctx, args.Session)
	if err != nil && (args.GPU != "" || args.Session == "") {
		cands, hErr := colab.ResolveHardwareList(args.GPU, "", false)
		if hErr != nil {
			return toolErr(hErr.Error())
		}
		email, filtered, aErr := s.resolveColabAccount(ctx, args.Account, cands)
		if aErr != nil {
			return toolErr(aErr.Error())
		}
		assign, chosen, asErr := s.colabClient.AssignFallbackWithRetry(ctx, email, filtered, s.colabTokens.Token, colab.AssignOptions{})
		if asErr != nil {
			return toolErr(asErr.Error())
		}
		name := strings.TrimSpace(args.Session)
		if name == "" {
			name = fmt.Sprintf("%s-%s", strings.ToLower(colab.HardwareLabel(assign.Accelerator)), uuid.New().String()[:6])
		}
		rec = &colab.SessionRecord{
			Name:           name,
			Email:          email,
			Endpoint:       assign.Endpoint,
			URL:            assign.Proxy.URL,
			Token:          assign.Proxy.Token,
			TokenExpiresAt: assign.Proxy.ExpiresAt,
			Variant:        string(chosen.Variant),
			Accelerator:    colab.HardwareLabel(assign.Accelerator),
			Shape:          chosen.Shape.DisplayLabel(),
			CreatedAt:      time.Now().UTC(),
		}
		_ = s.colabStore.PutSession(rec)
		if wErr := s.colabClient.WaitReady(ctx, rec, 90*time.Second); wErr != nil {
			if args.AutoStop {
				stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				_, _ = s.colabClient.StopEndpoint(stopCtx, rec.Email, rec.Endpoint, s.colabTokens.Token, s.colabStore)
				cancel()
			}
			return toolErr(wErr.Error())
		}
		err = nil
	}
	if err != nil {
		return toolErr(err.Error())
	}

	var postStopBurn float64
	var stopErr error
	stopped := false
	stopOnce := func() {
		if stopped {
			return
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		after, sErr := s.colabClient.StopEndpoint(stopCtx, rec.Email, rec.Endpoint, s.colabTokens.Token, s.colabStore)
		cancel()
		if sErr != nil {
			stopErr = sErr
			return
		}
		stopped = true
		if after != nil {
			postStopBurn = after.BurnRate()
		}
	}
	if args.AutoStop {
		defer stopOnce()
	}

	res, execErr := s.colabClient.Execute(ctx, rec, args.Code, colab.ExecOptions{
		Timeout: timeout,
		Store:   s.colabStore,
		KeepAlive: func(kaCtx context.Context) {
			if tok, tErr := s.colabTokens.Token(kaCtx, rec.Email, false); tErr == nil {
				_ = s.colabClient.KeepAlive(kaCtx, tok, rec.Endpoint)
			}
		},
	})
	if execErr != nil {
		return toolErr(execErr.Error())
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Session: %s (%s) | Exit: %d | Elapsed: %s\n", rec.Name, rec.Accelerator, res.ExitCode, res.Elapsed.Round(time.Millisecond))
	if res.Stdout != "" {
		b.WriteString("--- stdout ---\n" + res.Stdout)
		if !strings.HasSuffix(res.Stdout, "\n") {
			b.WriteByte('\n')
		}
	}
	if res.Result != "" {
		b.WriteString("--- result ---\n" + res.Result + "\n")
	}
	if res.Stderr != "" {
		b.WriteString("--- stderr ---\n" + res.Stderr)
		if !strings.HasSuffix(res.Stderr, "\n") {
			b.WriteByte('\n')
		}
	}
	if args.AutoStop {
		stopOnce()
		if stopErr != nil {
			fmt.Fprintf(&b, "[WARNING: auto-stop failed for %s: %v — call stop_colab_runtime immediately!]\n", rec.Name, stopErr)
		} else if stopped {
			fmt.Fprintf(&b, "[auto-stopped %s · burn %.2f CU/h]\n", rec.Name, postStopBurn)
		}
	}

	out := toolOK(b.String(), map[string]any{
		"session":      rec.Name,
		"accelerator":  rec.Accelerator,
		"exit_code":    res.ExitCode,
		"elapsed_ms":   res.Elapsed.Milliseconds(),
		"stdout":       res.Stdout,
		"stderr":       res.Stderr,
		"result":       res.Result,
		"auto_stopped": stopped,
		"stop_error":   func() string { if stopErr != nil { return stopErr.Error() }; return "" }(),
		"post_burn_hr": postStopBurn,
	})
	out.IsError = res.ExitCode != 0 || stopErr != nil
	return out
}

func (s *Server) toolStopColabRuntime(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Session string `json:"session"`
		Account string `json:"account"`
		All     bool   `json:"all"`
	}
	_ = json.Unmarshal(rawArgs, &args)

	accounts := s.vault.ListAccounts()
	st := s.vault.LoadState()
	order := s.vault.OrderedEmails(accounts, st)

	if args.All || (args.Session == "" && args.Account != "") {
		targets := order
		if strings.TrimSpace(args.Account) != "" {
			matched, mErr := matchVaultAccount(order, args.Account)
			if mErr != nil {
				return toolErr(mErr.Error())
			}
			targets = []string{matched}
		}
		stoppedTotal := 0
		burnTotal := 0.0
		for _, e := range targets {
			n, after, err := s.colabClient.StopAllForAccount(ctx, e, s.colabTokens.Token, s.colabStore)
			if err != nil {
				return toolErr(fmt.Sprintf("%s: %v", e, err))
			}
			stoppedTotal += n
			if after != nil {
				burnTotal += after.BurnRate()
			}
		}
		return toolOK(
			fmt.Sprintf("Stopped %d Colab VM(s) — verified burn rate %.2f CU/h", stoppedTotal, burnTotal),
			map[string]any{"stopped": stoppedTotal, "burn_hourly": burnTotal},
		)
	}

	rec, err := s.resolveLiveColabSession(ctx, args.Session)
	if err != nil {
		return toolErr(err.Error())
	}
	after, err := s.colabClient.StopEndpoint(ctx, rec.Email, rec.Endpoint, s.colabTokens.Token, s.colabStore)
	if err != nil {
		return toolErr(err.Error())
	}
	burn := 0.0
	if after != nil {
		burn = after.BurnRate()
	}
	return toolOK(
		fmt.Sprintf("Stopped %s (%s) — verified burn rate %.2f CU/h", rec.Name, rec.Accelerator, burn),
		map[string]any{"session": rec.Name, "stopped": 1, "burn_hourly": burn},
	)
}

func (s *Server) toolColabListFiles(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Path    string `json:"path"`
		Session string `json:"session"`
	}
	args.Path = "/content"
	_ = json.Unmarshal(rawArgs, &args)
	rec, err := s.resolveLiveColabSession(ctx, args.Session)
	if err != nil {
		return toolErr(err.Error())
	}
	entries, err := s.colabClient.ListDir(ctx, rec, args.Path)
	if err != nil {
		return toolErr(err.Error())
	}
	var lines []string
	for _, e := range entries {
		lines = append(lines, fmt.Sprintf("- /%s (%s, %d bytes)", e.Path, e.Type, e.Size))
	}
	return toolOK(strings.Join(lines, "\n"), map[string]any{"session": rec.Name, "entries": entries})
}

func (s *Server) toolColabUploadFile(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		LocalPath  string `json:"local_path"`
		RemotePath string `json:"remote_path"`
		Session    string `json:"session"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.LocalPath) == "" {
		return toolErr("local_path is required")
	}
	rem := args.RemotePath
	if strings.TrimSpace(rem) == "" {
		rem = "content/" + filepath.Base(args.LocalPath)
	}
	rec, err := s.resolveLiveColabSession(ctx, args.Session)
	if err != nil {
		return toolErr(err.Error())
	}
	if err := s.colabClient.UploadFile(ctx, rec, args.LocalPath, rem); err != nil {
		return toolErr(err.Error())
	}
	clean := colab.NormalizeRemotePath(rem)
	return toolOK(fmt.Sprintf("Uploaded %s -> /%s", args.LocalPath, clean), map[string]any{"remote_path": "/" + clean})
}

func (s *Server) toolColabDownloadFile(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		RemotePath string `json:"remote_path"`
		LocalPath  string `json:"local_path"`
		Session    string `json:"session"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.RemotePath) == "" {
		return toolErr("remote_path is required")
	}
	loc := strings.TrimSpace(args.LocalPath)
	if loc == "" {
		loc = path.Base(colab.NormalizeRemotePath(args.RemotePath))
	}
	rec, err := s.resolveLiveColabSession(ctx, args.Session)
	if err != nil {
		return toolErr(err.Error())
	}
	n, err := s.colabClient.DownloadFile(ctx, rec, args.RemotePath, loc)
	if err != nil {
		return toolErr(err.Error())
	}
	return toolOK(fmt.Sprintf("Downloaded %s -> %s (%d bytes)", args.RemotePath, loc, n), map[string]any{"local_path": loc, "bytes": n})
}
