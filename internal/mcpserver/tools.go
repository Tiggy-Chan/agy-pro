package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Tiggy-Chan/agy-pro/internal/colab"
	"github.com/Tiggy-Chan/agy-pro/internal/desktop"
	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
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

	return []map[string]any{
		{
			"name":        "open_dashboard",
			"title":       "agy-pro Workbench",
			"description": "Open the interactive agy-pro Workbench (multi-account quota pool, Desktop 429 hot-swap status/switch, Google Colab GPU monitor & runner, and unified Desktop+CLI token usage).",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			"_meta":       paneMeta,
		},
		{
			"name":        "get_pool_status",
			"title":       "Get Account Pool & Desktop Status",
			"description": "Return all vault accounts' Gemini 5h/7d and Claude/GPT 5h/7d quotas, cooldowns, active account, and live `agy-pro app` Desktop hot-swap status.",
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
			"name":        "switch_account",
			"title":       "Switch Active Account",
			"description": "Switch the active vault account (substring or full email). When Antigravity Desktop is running under `agy-pro app`, also hot-swaps the live Desktop session in-place without restarting.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account": map[string]any{"type": "string", "description": "Target account email or unique substring."},
				},
				"required": []string{"account"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "get_token_usage",
			"title":       "Get Unified Token Usage",
			"description": "Scan local Antigravity Desktop and/or CLI conversation databases to return total tokens, cache hit ratio, daily trend, per-model breakdown, and top workspaces.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"range":  map[string]any{"type": "string", "enum": []string{"today", "7d", "all"}, "description": "Time window (default 7d)."},
					"source": map[string]any{"type": "string", "enum": []string{"all", "desktop", "cli"}, "description": "Which surface DBs to scan (default all)."},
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
	case "switch_account":
		return s.toolSwitchAccount(ctx, rawArgs), false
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

	type acctRow struct {
		Email     string   `json:"email"`
		Display   string   `json:"display"`
		Active    bool     `json:"active"`
		Available bool     `json:"available"`
		Status    string   `json:"status"`
		H5Rem     *float64 `json:"h5_rem,omitempty"`
		D7Rem     *float64 `json:"d7_rem,omitempty"`
		C5Rem     *float64 `json:"c5_rem,omitempty"`
		C7Rem     *float64 `json:"c7_rem,omitempty"`
		H5Reset   float64  `json:"h5_reset,omitempty"`
		D7Reset   float64  `json:"d7_reset,omitempty"`
		Error     string   `json:"error,omitempty"`
	}

	activeEmail := st.Active
	if liveDesktop != nil && liveDesktop.ActiveEmail != "" {
		activeEmail = liveDesktop.ActiveEmail
	}
	rows := make([]acctRow, 0, len(order))
	ready := 0
	var lines []string
	for _, e := range order {
		ok, why := router.AccountAvailability(e, st, quotas, now)
		if ok {
			ready++
		}
		q := quotas[e]
		disp := ui.DisplayEmail(e, mask)
		row := acctRow{
			Email:     e,
			Display:   disp,
			Active:    e == activeEmail,
			Available: ok,
			Status:    why,
		}
		if mask {
			row.Email = disp
		}
		if q != nil {
			row.H5Rem, row.D7Rem = q.H5Rem, q.D7Rem
			row.C5Rem, row.C7Rem = q.C5Rem, q.C7Rem
			row.H5Reset, row.D7Reset = q.H5Reset, q.D7Reset
			row.Error = q.Error
		}
		rows = append(rows, row)

		mark := " "
		if e == activeEmail {
			mark = "*"
		}
		g5, g7 := "-", "-"
		if q != nil && q.H5Rem != nil {
			g5 = fmt.Sprintf("%.0f%%", *q.H5Rem)
		}
		if q != nil && q.D7Rem != nil {
			g7 = fmt.Sprintf("%.0f%%", *q.D7Rem)
		}
		lines = append(lines, fmt.Sprintf("%s %s | G5h:%s G7d:%s | %s", mark, disp, g5, g7, why))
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
			"failover_count": cp.FailoverCount,
			"proxy_addr":     cp.ProxyAddr,
			"last_reason":    cp.LastSwitchReason,
		}
		deskSummary = fmt.Sprintf("Desktop hot-swap: ACTIVE (%s, %d failovers)", cp.ActiveEmail, cp.FailoverCount)
	}

	summary := fmt.Sprintf("agy-pro Pool (%d/%d ready) | %s\n%s", ready, len(order), deskSummary, strings.Join(lines, "\n"))
	return summary, map[string]any{
		"version":     vault.Version,
		"ready_count": ready,
		"total_count": len(order),
		"active":      ui.DisplayEmail(activeEmail, mask),
		"reserve_pct": st.ReservePct,
		"desktop":     deskMap,
		"accounts":    rows,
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

func (s *Server) collectUsageSnapshot(rangeStr, source string) (string, map[string]any) {
	rk := usage.Range7Days
	switch strings.ToLower(strings.TrimSpace(rangeStr)) {
	case "today", "1d":
		rk = usage.RangeToday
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

	type mOut struct {
		Model     string  `json:"model"`
		Calls     int     `json:"calls"`
		Total     int64   `json:"total_tokens"`
		Output    int64   `json:"output_tokens"`
		CacheHit  float64 `json:"cache_hit_pct"`
	}
	models := make([]mOut, 0, len(rep.ByModel))
	for i, m := range rep.ByModel {
		if i >= 10 {
			break
		}
		models = append(models, mOut{
			Model:    m.Model,
			Calls:    m.Stats.Calls,
			Total:    m.Stats.TotalTokens(),
			Output:   m.Stats.Output,
			CacheHit: m.Stats.CacheHitPct(),
		})
	}
	type wOut struct {
		Workspace string `json:"workspace"`
		Sessions  int    `json:"sessions"`
		Total     int64  `json:"total_tokens"`
	}
	workspaces := make([]wOut, 0, len(rep.ByWorkspace))
	for i, w := range rep.ByWorkspace {
		if i >= 8 {
			break
		}
		workspaces = append(workspaces, wOut{
			Workspace: w.Workspace,
			Sessions:  w.Sessions,
			Total:     w.Stats.TotalTokens(),
		})
	}

	summary := fmt.Sprintf("Token Usage (%s · %s): %s total (%d calls, %d convs, %.1f%% cache hit, %s output)",
		rangeStr, src, usage.FmtTokens(rep.Total.TotalTokens()), rep.Total.Calls, rep.ActiveConvs, rep.Total.CacheHitPct(), usage.FmtTokens(rep.Total.Output))
	return summary, map[string]any{
		"range":         rangeStr,
		"source":        src,
		"total_tokens":  rep.Total.TotalTokens(),
		"input_tokens":  rep.Total.Input,
		"cache_read":    rep.Total.CacheRead,
		"output_tokens": rep.Total.Output,
		"thinking":      rep.Total.Thinking,
		"cache_hit_pct": rep.Total.CacheHitPct(),
		"calls":         rep.Total.Calls,
		"active_convs":  rep.ActiveConvs,
		"daily":         rep.Daily,
		"by_model":      models,
		"by_workspace":  workspaces,
	}
}

func (s *Server) toolOpenDashboard(ctx context.Context) callToolResult {
	poolText, poolData := s.collectPoolSnapshot(ctx, false, false)
	colabText, colabData := s.collectColabSnapshot(ctx, false, false)
	usageText, usageData := s.collectUsageSnapshot("7d", "all")
	return toolOK(
		poolText+"\n\n"+colabText+"\n\n"+usageText,
		map[string]any{
			"pool":  poolData,
			"colab": colabData,
			"usage": usageData,
		},
	)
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

func (s *Server) toolSwitchAccount(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Account string `json:"account"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Account) == "" {
		return toolErr("account parameter is required")
	}
	accounts := s.vault.ListAccounts()
	st := s.vault.LoadState()
	order := s.vault.OrderedEmails(accounts, st)
	matched, mErr := matchVaultAccount(order, args.Account)
	if mErr != nil {
		return toolErr(mErr.Error())
	}

	desktopSwapped := false
	live, err := desktop.RequestLiveSwitch(ctx, s.vault.StateDir, matched, "mcp switch_account")
	if err == nil && live != nil {
		desktopSwapped = true
	} else if err != nil && !errors.Is(err, desktop.ErrNoManagedSession) {
		return toolErr("live Desktop hot-swap failed: " + err.Error())
	} else {
		_ = s.vault.UpdateState(func(ws *vault.State) {
			ws.Active = matched
			ws.Order = order
			delete(ws.Cooldowns, matched)
		})
		if acct := accounts[matched]; acct != nil {
			_ = s.vault.ActivateToken(acct)
		}
	}

	msg := fmt.Sprintf("Switched active account to %s", matched)
	if desktopSwapped {
		msg += " (live Desktop hot-swap applied)"
	}
	return toolOK(msg, map[string]any{
		"active":          matched,
		"desktop_swapped": desktopSwapped,
	})
}

func (s *Server) toolGetTokenUsage(rawArgs json.RawMessage) callToolResult {
	var args struct {
		Range  string `json:"range"`
		Source string `json:"source"`
	}
	args.Range = "7d"
	args.Source = "all"
	_ = json.Unmarshal(rawArgs, &args)
	txt, data := s.collectUsageSnapshot(args.Range, args.Source)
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
