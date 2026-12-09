package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/plugin"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

func webToolDefinitions(modelAndApp map[string]any) []map[string]any {
	return []map[string]any{
		{
			"name":        "get_web_status",
			"title":       "Get Gemini Web AI Multi-Account Pool & Bridge Status",
			"description": "Return all discovered Gemini Web accounts' 5-hour & weekly quotas, pool summary, routing strategy (balanced/drain), live gateway status, local Chrome CDP/headless readiness, and recent delegated tasks. Auto-refreshes stale (>3m) quotas when auto_refresh is enabled.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"refresh_quota": map[string]any{"type": "boolean", "description": "Force live multi-account quota sweep across /u/0..N now."},
					"auto_refresh":  map[string]any{"type": "boolean", "description": "Silently refresh via background headless Chrome if cached quotas are missing/stale and profile is signed in."},
					"mask":          map[string]any{"type": "boolean", "description": "Mask account emails for privacy."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "get_web_quota",
			"title":       "Get Real-Time Gemini Web Multi-Account Pro Quota",
			"description": "Sweep all signed-in Google accounts (/u/0/usage, /u/1/usage, ...) silently via background headless Chrome (zero window popup after initial sign-in) and return real-time 5-hour rolling window and weekly quota remaining percentages, reset timers, and pool totals.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"refresh": map[string]any{"type": "boolean", "description": "Probe live gemini.google.com/u/N/usage now (default true)."},
					"cdp_url": map[string]any{"type": "string", "description": "Optional loopback Chrome CDP URL (default http://127.0.0.1:9222)."},
					"mask":    map[string]any{"type": "boolean", "description": "Mask account emails for privacy."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "web_agent_run",
			"title":       "Delegate Coding/Research Task to Gemini Web Pro",
			"description": "Use your Gemini Web Pro multi-account pool like a native subagent inside Antigravity Desktop / CLI. Runs silently in background headless Chrome after one-time sign-in, automatically selects the highest-quota Pro account, fails over to the next web account on rate limits, and defaults to zero-dependency Tool-Bridge mode (no cloudflared required; automatically upgrades to DevMode MCP if `agy-pro web serve -d` is running).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":            map[string]any{"type": "string", "description": "Clear task brief for Gemini Web (scope, files/questions, expected verification)."},
					"workspace":         map[string]any{"type": "string", "description": "Target local workspace directory path (defaults to current working directory)."},
					"account":           map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N' slot (default auto-picks best available Pro account)."},
					"mode":              map[string]any{"type": "string", "enum": []string{"auto", "bridge", "devmode", "chat"}, "description": "Execution mode: 'auto' (devmode if live tunnel exists, else zero-dep bridge), 'bridge', 'devmode', or single-turn 'chat'."},
					"model":             map[string]any{"type": "string", "enum": []string{"", "pro", "thinking", "fast"}, "description": "Optional Gemini Web chat mode override (default '' keeps your browser's current model; independent of Pro/Ultra 5x/Ultra 20x subscription tier)."},
					"read_only":         map[string]any{"type": "boolean", "description": "Restrict Gemini Web to read-only inspection (no file writes or exec)."},
					"attach_files":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional workspace-relative files to inline into the initial brief."},
					"wait":              map[string]any{"type": "boolean", "description": "Wait synchronously for completion (default true). Set false for zero-token-wait background execution."},
					"timeout_sec":       map[string]any{"type": "integer", "description": "Timeout in seconds (default 480, max 1800)."},
					"max_bridge_rounds": map[string]any{"type": "integer", "description": "Max local tool-bridge rounds (default 10, max 20)."},
					"cdp_url":           map[string]any{"type": "string", "description": "Optional loopback Chrome CDP URL."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "web_agent_status",
			"title":       "Get Delegated Gemini Web Task Status",
			"description": "Inspect status, account, tool call counts, changed files, and final compact report for one delegated Gemini Web task or list recent tasks.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "string", "description": "Optional task ID or unambiguous prefix. Omit to list recent tasks."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "web_agent_cancel",
			"title":       "Cancel Running Gemini Web Task",
			"description": "Cancel an in-flight background task delegated to Gemini Web.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": map[string]any{"type": "string", "description": "Task ID to cancel."},
				},
				"required": []string{"task_id"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "web_browser_login",
			"title":       "Open Gemini Web Sign-In / Add Account Window",
			"description": "Launch the visible isolated Chrome window to sign into Gemini Web once (or pass add_account=true to add another Google AI Pro account into the multi-account web pool).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"add_account": map[string]any{"type": "boolean", "description": "Open Google AddSession to append an additional Gemini Pro account."},
					"devmode":     map[string]any{"type": "boolean", "description": "Open https://gemini.google.com/devmode directly."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "web_set_account",
			"title":       "Set Preferred Gemini Web Account, Strategy, or Delegation Policy",
			"description": "Select the preferred Gemini Web account (email substring or 'u:N'), toggle account routing strategy ('balanced'/'drain'), and/or change the auto-delegation policy ('balanced'/'aggressive'/'quota-guard'/'manual', syncing Antigravity plugin rules immediately).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account":  map[string]any{"type": "string", "description": "Optional account email substring or 'u:N'."},
					"strategy": map[string]any{"type": "string", "enum": []string{"balanced", "drain"}, "description": "Optional account pool routing strategy."},
					"policy":   map[string]any{"type": "string", "enum": []string{"balanced", "aggressive", "quota-guard", "manual"}, "description": "Optional auto-delegation policy for Antigravity rules."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "web_gateway_control",
			"title":       "Start/Stop Background DevMode MCP Gateway",
			"description": "Start (`agy-pro web serve -d`) or gracefully stop the background Streamable HTTP MCP gateway (optionally auto-installing cloudflared with no Homebrew/Winget needed).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": []string{"start", "stop"}, "description": "Whether to start or stop the background gateway daemon."},
					"workspace":   map[string]any{"type": "string", "description": "Initial workspace root when starting."},
					"auto_tunnel": map[string]any{"type": "boolean", "description": "Auto-download official cloudflared into agy-pro state dir if missing."},
				},
				"required": []string{"action"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "set_web_workspace",
			"title":       "Hot-Swap Web Gateway Workspace",
			"description": "Switch the locked workspace root of a running `agy-pro web serve` gateway without restarting the HTTPS tunnel.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"workspace": map[string]any{"type": "string", "description": "New local project directory path."},
				},
				"required": []string{"workspace"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "web_agent_rollback",
			"title":       "Rollback Last Gemini Web Patch",
			"description": "Atomically roll back the most recent `safe_patch` operation applied by Gemini Web.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"workspace": map[string]any{"type": "string", "description": "Optional workspace path filter."},
				},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_ask",
			"title":       "Ask Gemini Web Native (Single-Shot + Real File Uploads)",
			"description": "Invoke Gemini Web natively (single-shot, zero Tool-Bridge overhead) using your Google AI Pro multi-account web pool. Supports native file uploads (PDF, code, diffs, logs, ZIP, video, audio, images) via CDP, optional native tool selection (deep_research, image, canvas, search), optional model override, and saving the Markdown reply to disk. Consumes zero Antigravity quota.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":      map[string]any{"type": "string", "description": "Prompt for Gemini Web."},
					"files":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional local file paths (PDF, MP4, WAV, PNG/JPG, code, diff, ZIP) to upload natively to Gemini Web."},
					"tool":        map[string]any{"type": "string", "enum": []string{"", "deep_research", "image", "canvas", "search"}, "description": "Optional native Gemini Web tool to activate."},
					"model":       map[string]any{"type": "string", "enum": []string{"", "pro", "thinking", "fast"}, "description": "Optional Gemini Web model override (empty keeps browser default)."},
					"account":     map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N' (default auto-picks highest-quota Pro account)."},
					"save_to":     map[string]any{"type": "string", "description": "Optional local path to save the Markdown text response."},
					"output_path": map[string]any{"type": "string", "description": "Optional local file/dir path to save generated images (when tool='image')."},
					"timeout_sec": map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 300; 720 for deep_research)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_deep_research",
			"title":       "Run Native Gemini Web Deep Research",
			"description": "Launch Gemini Web's native Deep Research tool using your Google AI Pro web pool, automatically confirm the research plan, wait for the multi-source report, and return (and optionally save) the full Markdown report. Zero Antigravity quota cost.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":      map[string]any{"type": "string", "description": "Research topic or detailed research brief."},
					"save_to":     map[string]any{"type": "string", "description": "Optional local path to save the full Deep Research Markdown report."},
					"account":     map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 720, max 1800)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_analyze_media",
			"title":       "Analyze Video/Audio/PDF/Images via Gemini Web Native Upload",
			"description": "Upload local videos (MP4/MOV/WebM), audio (WAV/MP3), PDFs, images, or code archives natively to Gemini Web and return its multimodal analysis without bloating Antigravity context or consuming Antigravity quota.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"files":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Local file paths to upload natively (video, audio, PDF, images, archives)."},
					"prompt":      map[string]any{"type": "string", "description": "Analysis instructions or questions about the uploaded file(s)."},
					"model":       map[string]any{"type": "string", "enum": []string{"", "pro", "thinking", "fast"}, "description": "Optional Gemini Web model override."},
					"account":     map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"save_to":     map[string]any{"type": "string", "description": "Optional local path to save the analysis Markdown."},
					"timeout_sec": map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 360)."},
				},
				"required": []string{"files", "prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_image",
			"title":       "Generate or Edit Image via Gemini Web Native Imagen",
			"description": "Invoke Gemini Web's native image generation ('制作图片' / 'Create image') using your Google AI Pro web pool, optionally with reference image files, and automatically download the generated high-res image(s) to local disk.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":           map[string]any{"type": "string", "description": "Image generation or editing prompt."},
					"output_path":      map[string]any{"type": "string", "description": "Destination local file path or directory for saving the generated image(s)."},
					"reference_images": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional local reference image paths to upload for editing/style guidance."},
					"account":          map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"timeout_sec":      map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 240)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
	}
}

func (s *Server) collectWebSnapshot(ctx context.Context, refreshQuota, autoRefresh, mask bool) (string, map[string]any) {
	st := s.webStore.LoadState()
	now := float64(time.Now().UnixNano()) / 1e9
	hasProfile := s.webStore.HasBrowserProfile()

	if refreshQuota || (autoRefresh && hasProfile && webagent.NeedsAutoRefresh(st, now)) {
		pCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, _ = webagent.ProbeAllWebQuotas(pCtx, webagent.QuotaProbeOptions{
			CDPURL: st.CDPURL,
			Store:  s.webStore,
		})
		cancel()
		st = s.webStore.LoadState()
		now = float64(time.Now().UnixNano()) / 1e9
	}

	live, _ := webagent.QueryLiveGatewayStatus(ctx, s.webStore)
	cdpURL := st.CDPURL
	if cdpURL == "" {
		cdpURL = fmt.Sprintf("http://127.0.0.1:%d", webagent.DefaultCDPPort)
	}
	pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	ver, targets, cdpErr := webagent.DiscoverCDP(pCtx, cdpURL)
	cancel()

	cdpMap := map[string]any{
		"url":         cdpURL,
		"connected":   cdpErr == nil,
		"tabs":        len(targets),
		"has_profile": hasProfile,
	}
	if ver != nil {
		cdpMap["browser"] = ver.Browser
	}

	var gwMap map[string]any
	gwLine := "Gateway: optional (Tool-Bridge ready)"
	if live != nil && live.Gateway != nil {
		gwMap = map[string]any{
			"running":        true,
			"daemon":         live.Gateway.Daemon,
			"workspace":      live.Gateway.Workspace,
			"local_mcp_url":  live.Gateway.LocalMCPURL,
			"public_mcp_url": live.Gateway.PublicMCPURL,
			"tunnel_kind":    live.Gateway.TunnelKind,
			"read_only":      live.Gateway.ReadOnly,
			"enable_shell":   live.Gateway.EnableShell,
			"tool_count":     live.ToolCount,
			"snapshot_count": live.SnapshotCnt,
			"active_task_id": live.ActiveTaskID,
		}
		gwLine = fmt.Sprintf("Gateway: LIVE (%s)", live.Gateway.Workspace)
	} else {
		gwMap = map[string]any{"running": false}
	}

	sum := webagent.SummarizePool(st.Accounts, now)
	type acctRow struct {
		Account      string   `json:"account"`
		Display      string   `json:"display"`
		AuthUser     int      `json:"auth_user"`
		Active       bool     `json:"active"`
		Plan         string   `json:"plan,omitempty"`
		Available    bool     `json:"available"`
		Status       string   `json:"status"`
		CoolingSec   int      `json:"cooling_sec,omitempty"`
		H5Rem        *float64 `json:"h5_rem,omitempty"`
		D7Rem        *float64 `json:"d7_rem,omitempty"`
		H5ResetText  string   `json:"h5_reset_text,omitempty"`
		D7ResetText  string   `json:"d7_reset_text,omitempty"`
		LimitBanner  string   `json:"limit_banner,omitempty"`
		NeedsHuman   bool     `json:"needs_human,omitempty"`
		Error        string   `json:"error,omitempty"`
	}
	acctRows := make([]acctRow, 0, len(st.Accounts))
	for _, a := range st.Accounts {
		if a == nil {
			continue
		}
		ok, why := a.Available(now)
		coolSec := 0
		if a.CooldownUntil > now {
			coolSec = int(a.CooldownUntil - now)
		}
		disp := a.Account
		if disp == "" {
			disp = fmt.Sprintf("u:%d", a.AuthUser)
		} else {
			disp = ui.DisplayEmail(disp, mask)
		}
		emOut := a.Account
		if mask && emOut != "" {
			emOut = disp
		}
		acctRows = append(acctRows, acctRow{
			Account:     emOut,
			Display:     disp,
			AuthUser:    a.AuthUser,
			Active:      st.ActiveAccount != "" && strings.EqualFold(a.Account, st.ActiveAccount),
			Plan:        a.Plan,
			Available:   ok,
			Status:      why,
			CoolingSec:  coolSec,
			H5Rem:       a.H5Rem,
			D7Rem:       a.D7Rem,
			H5ResetText: a.H5ResetText,
			D7ResetText: a.D7ResetText,
			LimitBanner: a.LimitBanner,
			NeedsHuman:  a.NeedsHuman,
			Error:       a.Error,
		})
	}

	var qOut *webagent.WebQuota
	if st.LastQuota != nil {
		cp := *st.LastQuota
		if mask && cp.Account != "" {
			cp.Account = ui.DisplayEmail(cp.Account, true)
		}
		qOut = &cp
	}

	recentTasks := make([]*webagent.DelegateTask, 0, 15)
	for i := len(st.Tasks) - 1; i >= 0 && len(recentTasks) < 15; i-- {
		recentTasks = append(recentTasks, st.Tasks[i])
	}
	recentAudit := st.Audit
	if live != nil && len(live.RecentAudit) > 0 {
		recentAudit = live.RecentAudit
	}
	if len(recentAudit) > 20 {
		recentAudit = recentAudit[len(recentAudit)-20:]
	}

	qLine := "Web Pool: not signed in yet (`agy-pro web login`)"
	if len(st.Accounts) > 0 {
		qLine = fmt.Sprintf("Web Pool (%s · %d/%d ready · %d paid · 5h Σ%.0f%% · 7d Σ%.0f%%)",
			st.Strategy, sum.ReadyAccounts, sum.TotalAccounts, sum.PaidAccounts, sum.H5Sum, sum.D7Sum)
	}
	summary := fmt.Sprintf("Gemini Web AI | %s | %s", qLine, gwLine)
	return summary, map[string]any{
		"strategy":       st.Strategy,
		"policy":         webagent.EffectivePolicy(st),
		"active_account": ui.DisplayEmail(st.ActiveAccount, mask),
		"pool_summary":   sum,
		"accounts":       acctRows,
		"quota":          qOut,
		"gateway":        gwMap,
		"cdp":            cdpMap,
		"tasks":          recentTasks,
		"audit":          recentAudit,
	}
}

func (s *Server) toolGetWebStatus(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		RefreshQuota bool `json:"refresh_quota"`
		AutoRefresh  bool `json:"auto_refresh"`
		Mask         bool `json:"mask"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	txt, data := s.collectWebSnapshot(ctx, args.RefreshQuota, args.AutoRefresh, args.Mask)
	return toolOK(txt, data)
}

func (s *Server) toolGetWebQuota(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	args := struct {
		Refresh *bool  `json:"refresh"`
		CDPURL  string `json:"cdp_url"`
		Mask    bool   `json:"mask"`
	}{}
	_ = json.Unmarshal(rawArgs, &args)
	doRefresh := true
	if args.Refresh != nil {
		doRefresh = *args.Refresh
	}

	if doRefresh {
		pCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		_, err := webagent.ProbeAllWebQuotas(pCtx, webagent.QuotaProbeOptions{
			CDPURL: args.CDPURL,
			Store:  s.webStore,
		})
		cancel()
		if err != nil && len(s.webStore.LoadState().Accounts) == 0 {
			return toolErr(err.Error())
		}
	}
	txt, data := s.collectWebSnapshot(ctx, false, false, args.Mask)
	return toolOK(txt, data)
}

func (s *Server) toolWebAgentRun(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt          string   `json:"prompt"`
		Workspace       string   `json:"workspace"`
		Account         string   `json:"account"`
		Mode            string   `json:"mode"`
		Model           string   `json:"model"`
		ReadOnly        bool     `json:"read_only"`
		AttachFiles     []string `json:"attach_files"`
		Wait            *bool    `json:"wait"`
		TimeoutSec      int      `json:"timeout_sec"`
		MaxBridgeRounds int      `json:"max_bridge_rounds"`
		CDPURL          string   `json:"cdp_url"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	wait := true
	if args.Wait != nil {
		wait = *args.Wait
	}
	model := strings.TrimSpace(args.Model)

	task, err := s.webOrch.Start(ctx, webagent.DelegateRequest{
		Prompt:          args.Prompt,
		Workspace:       args.Workspace,
		Account:         args.Account,
		Mode:            args.Mode,
		Model:           model,
		ReadOnly:        args.ReadOnly,
		AttachFiles:     args.AttachFiles,
		Wait:            wait,
		TimeoutSec:      args.TimeoutSec,
		MaxBridgeRounds: args.MaxBridgeRounds,
		CDPURL:          args.CDPURL,
	})
	if err != nil {
		return toolErr(err.Error())
	}

	switch task.Status {
	case webagent.TaskRunning:
		return toolOK(
			fmt.Sprintf("Started background Gemini Web task %s (account=%s, mode=%s, model=%s). Poll `web_agent_status` with task_id=%q for results.", task.ID, task.Account, task.Mode, task.Model, task.ID),
			task,
		)
	case webagent.TaskNeedsHuman:
		return toolOK(
			fmt.Sprintf("Task %s paused (needs_human): %s", task.ID, task.NeedsHumanReason),
			task,
		)
	case webagent.TaskFailed:
		return toolErr(fmt.Sprintf("Task %s failed: %s", task.ID, task.Error))
	default:
		var sb strings.Builder
		fmt.Fprintf(&sb, "Gemini Web task %s completed (account=%s, mode=%s, model=%s, tools=%d)\n", task.ID, task.Account, task.Mode, task.Model, task.ToolCalls)
		if task.FailoverFrom != "" {
			fmt.Fprintf(&sb, "[Auto-failover] %s -> %s\n", task.FailoverFrom, task.Account)
		}
		if task.Report != nil && task.Report.Summary != "" {
			sb.WriteString("\n" + task.Report.Summary)
			if len(task.FilesChanged) > 0 {
				fmt.Fprintf(&sb, "\n\nFiles changed: %s", strings.Join(task.FilesChanged, ", "))
			}
			if task.Report.Verification != "" {
				fmt.Fprintf(&sb, "\nVerification: %s", task.Report.Verification)
			}
		} else if task.ReplyExcerpt != "" {
			sb.WriteString("\n" + task.ReplyExcerpt)
		}
		if task.QuotaNote != "" {
			fmt.Fprintf(&sb, "\n\n[Web Quota Notice] %s", task.QuotaNote)
		}
		return toolOK(sb.String(), task)
	}
}

func (s *Server) toolWebAgentStatus(rawArgs json.RawMessage) callToolResult {
	var args struct {
		TaskID string `json:"task_id"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	if strings.TrimSpace(args.TaskID) != "" {
		t := s.webStore.FindTask(args.TaskID)
		if t == nil {
			return toolErr("task not found: " + args.TaskID)
		}
		msg := fmt.Sprintf("Task %s: status=%s acct=%s mode=%s model=%s tools=%d", t.ID, t.Status, t.Account, t.Mode, t.Model, t.ToolCalls)
		if t.Report != nil && t.Report.Summary != "" {
			msg += "\n\n" + t.Report.Summary
		} else if t.NeedsHumanReason != "" {
			msg += "\nNeeds human: " + t.NeedsHumanReason
		} else if t.Error != "" {
			msg += "\nError: " + t.Error
		}
		return toolOK(msg, t)
	}

	tasks := s.webStore.LoadState().Tasks
	recent := make([]*webagent.DelegateTask, 0, 15)
	var lines []string
	for i := len(tasks) - 1; i >= 0 && len(recent) < 15; i-- {
		t := tasks[i]
		recent = append(recent, t)
		lines = append(lines, fmt.Sprintf("- %s [%s] %s/%s tools=%d: %s", t.ID, t.Status, t.Mode, t.Model, t.ToolCalls, ui.Truncate(t.Prompt, 60)))
	}
	summary := fmt.Sprintf("Recent Gemini Web tasks (%d):\n%s", len(recent), strings.Join(lines, "\n"))
	if len(recent) == 0 {
		summary = "No Gemini Web delegated tasks recorded yet."
	}
	return toolOK(summary, map[string]any{"count": len(recent), "tasks": recent})
}

func (s *Server) toolWebAgentCancel(rawArgs json.RawMessage) callToolResult {
	var args struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.TaskID) == "" {
		return toolErr("task_id is required")
	}
	if !s.webOrch.Cancel(args.TaskID) {
		return toolErr("task is not currently running in this server process: " + args.TaskID)
	}
	return toolOK("Cancelled Gemini Web task "+args.TaskID, map[string]any{"cancelled": args.TaskID})
}

func (s *Server) toolWebBrowserLogin(rawArgs json.RawMessage) callToolResult {
	var args struct {
		AddAccount bool `json:"add_account"`
		DevMode    bool `json:"devmode"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	startURL := webagent.GeminiAppURL
	if args.AddAccount {
		startURL = webagent.GoogleAddSessionURL
	} else if args.DevMode {
		startURL = webagent.GeminiDevModeURL
	}
	_, pid, cdpURL, err := webagent.LaunchIsolatedBrowser(s.webStore, webagent.DefaultCDPPort, startURL)
	if err != nil {
		return toolErr(err.Error())
	}
	_ = s.webStore.UpdateState(func(st *webagent.WebState) { st.CDPURL = cdpURL })
	msg := "Opened visible Chrome window for Gemini Web sign-in (sign in once; afterwards agy-pro runs silently in background headless mode)."
	if args.AddAccount {
		msg = "Opened Google AddSession in Chrome — sign into your additional Gemini Pro account, then refresh Web AI quotas."
	}
	return toolOK(msg, map[string]any{"cdp_url": cdpURL, "pid": pid, "url": startURL})
}

func (s *Server) toolWebSetAccount(rawArgs json.RawMessage) callToolResult {
	var args struct {
		Account  string `json:"account"`
		Strategy string `json:"strategy"`
		Policy   string `json:"policy"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	var msgs []string
	if strings.TrimSpace(args.Strategy) != "" {
		norm := s.webStore.SetStrategy(args.Strategy)
		msgs = append(msgs, "strategy="+norm)
	}
	if strings.TrimSpace(args.Policy) != "" {
		norm, ok := s.webStore.SetPolicy(args.Policy)
		if !ok {
			return toolErr("policy must be balanced, aggressive, quota-guard, or manual")
		}
		_, _ = plugin.SyncWebPolicyRule("", norm)
		msgs = append(msgs, "policy="+norm)
	}
	if strings.TrimSpace(args.Account) != "" {
		picked, err := s.webStore.SetActiveAccount(args.Account)
		if err != nil {
			return toolErr(err.Error())
		}
		if picked == nil {
			return toolErr("no Gemini Web account matched " + args.Account)
		}
		msgs = append(msgs, "active="+picked.Account)
	}
	if len(msgs) == 0 {
		return toolErr("provide account, strategy, and/or policy")
	}
	st := s.webStore.LoadState()
	return toolOK("Updated Gemini Web pool: "+strings.Join(msgs, ", "), map[string]any{
		"strategy":       st.Strategy,
		"policy":         webagent.EffectivePolicy(st),
		"active_account": st.ActiveAccount,
	})
}

func (s *Server) toolWebGatewayControl(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Action     string `json:"action"`
		Workspace  string `json:"workspace"`
		AutoTunnel bool   `json:"auto_tunnel"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return toolErr("invalid parameters")
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "start":
		tunnelMode := "auto"
		if args.AutoTunnel {
			if _, _, err := webagent.EnsureCloudflared(ctx, s.webStore); err != nil {
				return toolErr(err.Error())
			}
			tunnelMode = "cloudflared"
		}
		info, err := webagent.SpawnGatewayDaemon(s.webStore, webagent.DaemonServeOptions{
			Workspace:  args.Workspace,
			TunnelMode: tunnelMode,
		})
		if err != nil {
			return toolErr(err.Error())
		}
		return toolOK("Started background Web Gateway daemon (PID "+fmt.Sprintf("%d", info.PID)+")", info)
	case "stop":
		if err := webagent.RequestGatewayShutdown(ctx, s.webStore); err != nil {
			return toolErr(err.Error())
		}
		return toolOK("Stopped background Web Gateway daemon", map[string]any{"stopped": true})
	default:
		return toolErr("action must be 'start' or 'stop'")
	}
}

func (s *Server) toolSetWebWorkspace(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Workspace string `json:"workspace"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Workspace) == "" {
		return toolErr("workspace is required")
	}
	updated, err := webagent.RequestWorkspaceSwitch(ctx, s.webStore, args.Workspace)
	if err != nil {
		return toolErr(err.Error())
	}
	return toolOK("Switched Web Gateway workspace to "+updated.Workspace, updated)
}

func (s *Server) toolWebAgentRollback(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Workspace string `json:"workspace"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	res, err := webagent.RequestGatewayRollback(ctx, s.webStore, args.Workspace)
	if err != nil {
		return toolErr(err.Error())
	}
	return toolOK(
		fmt.Sprintf("Rolled back Gemini Web patch snapshot %s (restored=%d, deleted=%d)", res.SnapshotID, len(res.Restored), len(res.Deleted)),
		res,
	)
}

func (s *Server) formatNativeWebResult(res *webagent.NativeResult, err error) callToolResult {
	if err != nil && (res == nil || res.Status != string(webagent.TaskNeedsHuman)) {
		return toolErr(err.Error())
	}
	if res == nil {
		return toolErr("empty Gemini Web response")
	}
	if res.Status == string(webagent.TaskNeedsHuman) {
		return toolOK(fmt.Sprintf("Gemini Web paused (needs_human): %s", res.Error), res)
	}
	var sb strings.Builder
	acct := res.Account
	if acct == "" {
		acct = fmt.Sprintf("u:%d", res.AuthUser)
	}
	toolLbl := res.Tool
	if toolLbl == "" {
		toolLbl = "ask"
	}
	fmt.Fprintf(&sb, "Gemini Web [%s] completed (account=%s, %.1fs)\n", toolLbl, acct, float64(res.DurationMs)/1000.0)
	if res.FailoverFrom != "" {
		fmt.Fprintf(&sb, "[Auto-failover] %s -> %s\n", res.FailoverFrom, acct)
	}
	if len(res.FilesSent) > 0 {
		fmt.Fprintf(&sb, "Uploaded: %d file(s)\n", len(res.FilesSent))
	}
	if len(res.SavedImages) > 0 {
		fmt.Fprintf(&sb, "Saved images:\n- %s\n", strings.Join(res.SavedImages, "\n- "))
	}
	if res.SavedTo != "" {
		fmt.Fprintf(&sb, "Saved report: %s\n", res.SavedTo)
	}
	if res.Reply != "" {
		sb.WriteString("\n" + res.Reply)
	}
	if res.QuotaNote != "" {
		fmt.Fprintf(&sb, "\n\n[Web Note] %s", res.QuotaNote)
	}
	return toolOK(sb.String(), res)
}

func (s *Server) toolGeminiWebAsk(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt     string   `json:"prompt"`
		Files      []string `json:"files"`
		Tool       string   `json:"tool"`
		Model      string   `json:"model"`
		Account    string   `json:"account"`
		SaveTo     string   `json:"save_to"`
		OutputPath string   `json:"output_path"`
		TimeoutSec int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	var timeout time.Duration
	if args.TimeoutSec > 0 {
		if args.TimeoutSec > 1800 {
			args.TimeoutSec = 1800
		}
		timeout = time.Duration(args.TimeoutSec) * time.Second
	}
	res, err := webagent.RunNative(ctx, s.webStore, webagent.NativeRequest{
		Prompt:     args.Prompt,
		Files:      args.Files,
		Tool:       webagent.NormalizeNativeTool(args.Tool),
		Model:      args.Model,
		Account:    args.Account,
		SaveTo:     args.SaveTo,
		OutputPath: args.OutputPath,
		Timeout:    timeout,
	})
	return s.formatNativeWebResult(res, err)
}

func (s *Server) toolGeminiWebDeepResearch(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt     string `json:"prompt"`
		SaveTo     string `json:"save_to"`
		Account    string `json:"account"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	timeout := 12 * time.Minute
	if args.TimeoutSec > 0 {
		if args.TimeoutSec > 1800 {
			args.TimeoutSec = 1800
		}
		timeout = time.Duration(args.TimeoutSec) * time.Second
	}
	res, err := webagent.RunNative(ctx, s.webStore, webagent.NativeRequest{
		Prompt:  args.Prompt,
		Tool:    webagent.NativeToolDeepResearch,
		Account: args.Account,
		SaveTo:  args.SaveTo,
		Timeout: timeout,
	})
	return s.formatNativeWebResult(res, err)
}

func (s *Server) toolGeminiWebAnalyzeMedia(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Files      []string `json:"files"`
		Prompt     string   `json:"prompt"`
		Model      string   `json:"model"`
		Account    string   `json:"account"`
		SaveTo     string   `json:"save_to"`
		TimeoutSec int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" || len(args.Files) == 0 {
		return toolErr("files and prompt are required")
	}
	timeout := 6 * time.Minute
	if args.TimeoutSec > 0 {
		if args.TimeoutSec > 1800 {
			args.TimeoutSec = 1800
		}
		timeout = time.Duration(args.TimeoutSec) * time.Second
	}
	res, err := webagent.RunNative(ctx, s.webStore, webagent.NativeRequest{
		Prompt:  args.Prompt,
		Files:   args.Files,
		Model:   args.Model,
		Account: args.Account,
		SaveTo:  args.SaveTo,
		Timeout: timeout,
	})
	return s.formatNativeWebResult(res, err)
}

func (s *Server) toolGeminiWebImage(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt          string   `json:"prompt"`
		OutputPath      string   `json:"output_path"`
		ReferenceImages []string `json:"reference_images"`
		Account         string   `json:"account"`
		TimeoutSec      int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	timeout := 4 * time.Minute
	if args.TimeoutSec > 0 {
		if args.TimeoutSec > 900 {
			args.TimeoutSec = 900
		}
		timeout = time.Duration(args.TimeoutSec) * time.Second
	}
	res, err := webagent.RunNative(ctx, s.webStore, webagent.NativeRequest{
		Prompt:     args.Prompt,
		Files:      args.ReferenceImages,
		Tool:       webagent.NativeToolImage,
		OutputPath: args.OutputPath,
		Account:    args.Account,
		Timeout:    timeout,
	})
	return s.formatNativeWebResult(res, err)
}
