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
					"model":             map[string]any{"type": "string", "enum": []string{"pro", "thinking", "fast"}, "description": "Optional Gemini Web chat mode override (omit to keep your browser's current model; independent of Pro/Ultra 5x/Ultra 20x subscription tier)."},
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
			"title":       "Ask Gemini Web Fast Direct HTTP (Smartest Model Locked, Zero AGY Quota)",
			"description": "Fast 2-8s pure-Go Direct HTTP call to Gemini Web (zero browser startup overhead, zero Antigravity quota). Always locks onto each account's smartest unlocked model (e.g. 4 Neon / 4 Carbon) with strict anti-downgrade protection and automatic multi-account failover. Ideal for independent cold code/diff reviews, >200-line log & benchmark root-cause analysis, bulk semantic classification, native file uploads (PDF, code, diffs, logs, ZIP, video, audio, images), custom Gems, multi-turn continuation (continue_task), and async parallel offload (wait=false).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":        map[string]any{"type": "string", "description": "Prompt for Gemini Web."},
					"files":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional local file paths (PDF, MP4, WAV, PNG/JPG, code, diff, logs, config, ZIP) to upload natively to Gemini Web."},
					"tool":          map[string]any{"type": "string", "enum": []string{"task", "deep_research", "video", "music", "canvas", "image", "search"}, "description": "Optional native Gemini Web mode/tool to activate ('task' switches to Gemini Web Task mode). Omit for fast Direct HTTP chat/file analysis."},
					"extensions":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional Gemini Web Google extensions to invoke via @-mention (e.g. youtube, drive, gmail, docs, maps, flights)."},
					"gem":           map[string]any{"type": "string", "description": "Optional custom Gem URL (https://gemini.google.com/gem/<id>) or Gem ID."},
					"model":         map[string]any{"type": "string", "enum": []string{"pro", "thinking", "fast"}, "description": "Model tier (omit for smartest unlocked flagship model such as 4 Neon / 4 Carbon with anti-downgrade guard; pass 'fast' only when explicitly wanting low-tier fast output)."},
					"account":       map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N' (default auto-picks highest-quota paid account)."},
					"continue_task": map[string]any{"type": "string", "description": "Optional previous webn-* task ID to continue in the same Gemini Web conversation & account."},
					"chat_url":      map[string]any{"type": "string", "description": "Optional existing https://gemini.google.com/app/<id> URL to continue."},
					"save_to":       map[string]any{"type": "string", "description": "Optional local path to save the Markdown reply or extracted Canvas artifact."},
					"output_path":   map[string]any{"type": "string", "description": "Optional local file/dir path to save generated images, videos, or audio."},
					"wait":          map[string]any{"type": "boolean", "description": "Wait synchronously for completion (default true). Set false for async background execution (poll with web_agent_status)."},
					"timeout_sec":   map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 300; 720 for deep_research; 480 for video)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_task",
			"title":       "Run Autonomous Multi-Step Task via Gemini Web Task Mode",
			"description": "Switch Gemini Web from Chat to native Task Mode ('任务' / 'Task' segmented toggle) to run autonomous multi-step web/research/artifact workflows using your Google AI Pro/Ultra web pool. Supports native file uploads, @-extensions, Canvas/citation extraction, multi-turn continuation (continue_task), and wait=false background execution. Zero Antigravity quota cost.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":        map[string]any{"type": "string", "description": "Task goal, constraints, and expected deliverable for Gemini Web Task Mode."},
					"files":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional local reference files to upload natively."},
					"extensions":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional Gemini Web Google extensions to invoke via @-mention (e.g. youtube, drive, gmail, docs)."},
					"account":       map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"continue_task": map[string]any{"type": "string", "description": "Optional previous webn-* task ID to continue in the same conversation."},
					"chat_url":      map[string]any{"type": "string", "description": "Optional existing conversation URL to continue."},
					"save_to":       map[string]any{"type": "string", "description": "Optional local path to save the final Markdown/Canvas deliverable."},
					"wait":          map[string]any{"type": "boolean", "description": "Wait synchronously (default true). Set false for non-blocking background execution (poll with web_agent_status)."},
					"timeout_sec":   map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 600, max 1800)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_deep_research",
			"title":       "Run Native Gemini Web Deep Research",
			"description": "Launch Gemini Web's native Deep Research tool using your Google AI Pro/Ultra web pool, auto-confirm the research plan, wait for the multi-source report (extracting immersive report text & citation URLs), and optionally save to Markdown. Supports optional local reference files, multi-turn follow-ups, and wait=false background execution to avoid MCP client timeouts. Zero Antigravity quota cost.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":        map[string]any{"type": "string", "description": "Research topic or detailed research brief."},
					"files":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional local PDFs/docs/notes to upload as research context."},
					"save_to":       map[string]any{"type": "string", "description": "Optional local path to save the full Deep Research Markdown report."},
					"account":       map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"continue_task": map[string]any{"type": "string", "description": "Optional previous Deep Research task ID to ask follow-up questions on."},
					"chat_url":      map[string]any{"type": "string", "description": "Optional existing Deep Research conversation URL."},
					"wait":          map[string]any{"type": "boolean", "description": "Wait synchronously (default true). Set false for non-blocking background Deep Research (poll with web_agent_status)."},
					"timeout_sec":   map[string]any{"type": "integer", "description": "Timeout in seconds (default 720, max 1800)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_analyze_media",
			"title":       "Analyze Video/Audio/PDF/Images via Gemini Web Native Upload",
			"description": "Upload local videos (MP4/MOV/WebM), audio (WAV/MP3), large PDFs, images, or code archives natively to Gemini Web and return multimodal analysis without bloating Antigravity context or consuming Antigravity quota. Supports continue_task/chat_url for multi-turn follow-up questions on already-uploaded media without re-uploading.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"files":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Local file paths to upload natively (video, audio, PDF, images, archives). Optional when continuing an existing chat via continue_task/chat_url."},
					"prompt":        map[string]any{"type": "string", "description": "Analysis instructions or questions about the uploaded file(s)."},
					"model":         map[string]any{"type": "string", "enum": []string{"pro", "thinking", "fast"}, "description": "Optional Gemini Web model override."},
					"account":       map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"continue_task": map[string]any{"type": "string", "description": "Optional previous media-analysis task ID to ask follow-ups without re-uploading."},
					"chat_url":      map[string]any{"type": "string", "description": "Optional existing conversation URL."},
					"save_to":       map[string]any{"type": "string", "description": "Optional local path to save the analysis Markdown."},
					"wait":          map[string]any{"type": "boolean", "description": "Wait synchronously (default true). Set false for background execution."},
					"timeout_sec":   map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 360)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_video",
			"title":       "Generate Video via Gemini Web Native Veo",
			"description": "Invoke Gemini Web's native Veo video generation ('制作视频' / 'Create video') using your Google AI Pro/Ultra web pool (text-to-video or image-to-video with optional reference frames), wait for rendering, and automatically download the resulting .mp4/.webm to local disk. Capability not available in native Antigravity CLI.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":           map[string]any{"type": "string", "description": "Video generation prompt (scene, motion, camera, style, audio cues)."},
					"output_path":      map[string]any{"type": "string", "description": "Destination local file path or directory for saving the generated video (.mp4)."},
					"reference_images": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional local reference image(s) for image-to-video generation."},
					"account":          map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"continue_task":    map[string]any{"type": "string", "description": "Optional previous task ID to iterate in the same conversation."},
					"chat_url":         map[string]any{"type": "string", "description": "Optional existing conversation URL."},
					"wait":             map[string]any{"type": "boolean", "description": "Wait synchronously (default true). Set false for background Veo rendering (poll with web_agent_status)."},
					"timeout_sec":      map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 480, max 1200)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_music",
			"title":       "Generate Music/Audio via Gemini Web Native Lyria",
			"description": "Invoke Gemini Web's native Lyria music generation ('制作音乐' / 'Create music') using your Google AI Pro/Ultra web pool and automatically download the generated audio track (.mp3/.wav) to local disk. Capability not available in native Antigravity CLI.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":        map[string]any{"type": "string", "description": "Music/audio prompt (genre, mood, tempo, instruments, lyrics/vocals)."},
					"output_path":   map[string]any{"type": "string", "description": "Destination local file path or directory for saving the generated audio track."},
					"account":       map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"continue_task": map[string]any{"type": "string", "description": "Optional previous task ID to iterate in the same conversation."},
					"chat_url":      map[string]any{"type": "string", "description": "Optional existing conversation URL."},
					"wait":          map[string]any{"type": "boolean", "description": "Wait synchronously (default true). Set false for background execution."},
					"timeout_sec":   map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 300, max 900)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_canvas",
			"title":       "Create & Extract Interactive Artifact via Gemini Web Canvas",
			"description": "Invoke Gemini Web's native Canvas tool to draft long-form documents, interactive HTML/React prototypes, or structured specs, automatically extract the full Canvas side-panel artifact (not just the chat summary), and optionally save it directly to disk. Supports multi-turn refinement via continue_task.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":        map[string]any{"type": "string", "description": "Specification or revision request for the Canvas document/app."},
					"files":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional local reference files to upload."},
					"save_to":       map[string]any{"type": "string", "description": "Optional local file path to write the extracted Canvas artifact content."},
					"model":         map[string]any{"type": "string", "enum": []string{"pro", "thinking", "fast"}, "description": "Optional Gemini Web model override."},
					"account":       map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"continue_task": map[string]any{"type": "string", "description": "Optional previous Canvas task ID to iteratively refine the same artifact."},
					"chat_url":      map[string]any{"type": "string", "description": "Optional existing Canvas conversation URL."},
					"wait":          map[string]any{"type": "boolean", "description": "Wait synchronously (default true). Set false for background execution."},
					"timeout_sec":   map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 300)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_workspace",
			"title":       "Query YouTube, Google Drive, Gmail & Docs via Gemini Web Extensions",
			"description": "Leverage Gemini Web's built-in Google extensions (@YouTube, @Google Drive, @Gmail, @Google Docs, @Google Maps, @Google Flights) using your signed-in web session — e.g. summarize a 2-hour YouTube video URL, search your Google Drive design docs, or look up specs in Gmail without separate OAuth setup. Capability not available in native Antigravity CLI.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":        map[string]any{"type": "string", "description": "Question or instruction (include YouTube URL, doc title, or email keywords)."},
					"extensions":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Google extensions to activate via @-mention (e.g. ['youtube'], ['drive', 'docs'], ['gmail'], ['maps'])."},
					"account":       map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N' (pick the Google account that owns the target Drive/Gmail data)."},
					"continue_task": map[string]any{"type": "string", "description": "Optional previous task ID for multi-turn follow-up."},
					"chat_url":      map[string]any{"type": "string", "description": "Optional existing conversation URL."},
					"save_to":       map[string]any{"type": "string", "description": "Optional local path to save the Markdown summary."},
					"wait":          map[string]any{"type": "boolean", "description": "Wait synchronously (default true). Set false for background execution."},
					"timeout_sec":   map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 300)."},
				},
				"required": []string{"prompt"},
			},
			"_meta": modelAndApp,
		},
		{
			"name":        "gemini_web_image",
			"title":       "Generate or Edit High-Res Image via Gemini Web Native Imagen (Optional)",
			"description": "Invoke Gemini Web's native Imagen ('制作图片' / 'Create image') and download full-resolution images (=s0) locally. Note: Antigravity CLI already has built-in generate_image for routine 1K mockups; prefer gemini_web_image only when you specifically want native 2K Web Imagen, Web reference-image editing, or zero Antigravity quota consumption.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"prompt":           map[string]any{"type": "string", "description": "Image generation or editing prompt."},
					"output_path":      map[string]any{"type": "string", "description": "Destination local file path or directory for saving the generated image(s)."},
					"reference_images": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional local reference image paths to upload for editing/style guidance."},
					"account":          map[string]any{"type": "string", "description": "Optional web account email substring or 'u:N'."},
					"continue_task":    map[string]any{"type": "string", "description": "Optional previous image task ID for multi-turn image iteration."},
					"chat_url":         map[string]any{"type": "string", "description": "Optional existing conversation URL."},
					"wait":             map[string]any{"type": "boolean", "description": "Wait synchronously (default true). Set false for background execution."},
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
	policy := webagent.EffectivePolicy(st)
	var sb strings.Builder
	fmt.Fprintf(&sb, "Gemini Web AI | %s | policy=%s | %s", qLine, policy, gwLine)
	cdpState := "standby"
	if cdpErr == nil {
		cdpState = fmt.Sprintf("connected (%d tabs)", len(targets))
	} else if !hasProfile {
		cdpState = "not signed in"
	}
	fmt.Fprintf(&sb, "\nCDP: %s (has_profile=%v)", cdpState, hasProfile)
	for _, r := range acctRows {
		mark := " "
		if r.Active {
			mark = "*"
		}
		h5 := "-"
		if r.H5Rem != nil {
			h5 = fmt.Sprintf("%.0f%%", *r.H5Rem)
			if r.H5ResetText != "" {
				h5 += " (" + r.H5ResetText + ")"
			}
		}
		d7 := "-"
		if r.D7Rem != nil {
			d7 = fmt.Sprintf("%.0f%%", *r.D7Rem)
			if r.D7ResetText != "" {
				d7 += " (" + r.D7ResetText + ")"
			}
		}
		plan := r.Plan
		if plan == "" {
			plan = "Free"
		}
		line := fmt.Sprintf("\n%s u:%d %s [%s] 5h=%s 7d=%s status=%s", mark, r.AuthUser, r.Display, plan, h5, d7, r.Status)
		if r.Error != "" {
			line += " err=" + r.Error
		}
		sb.WriteString(line)
	}
	summary := sb.String()
	return summary, map[string]any{
		"strategy":       st.Strategy,
		"policy":         policy,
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
		var sb strings.Builder
		fmt.Fprintf(&sb, "Task %s: status=%s acct=%s mode=%s model=%s tools=%d", t.ID, t.Status, t.Account, t.Mode, t.Model, t.ToolCalls)
		if t.PageURL != "" {
			fmt.Fprintf(&sb, "\nChat URL: %s", t.PageURL)
		}
		if t.CanvasTitle != "" {
			fmt.Fprintf(&sb, "\nCanvas: %s", t.CanvasTitle)
		}
		if len(t.SavedVideos) > 0 {
			fmt.Fprintf(&sb, "\nSaved videos: %s", strings.Join(t.SavedVideos, ", "))
		}
		if len(t.SavedAudio) > 0 {
			fmt.Fprintf(&sb, "\nSaved audio: %s", strings.Join(t.SavedAudio, ", "))
		}
		if len(t.SavedImages) > 0 {
			fmt.Fprintf(&sb, "\nSaved images: %s", strings.Join(t.SavedImages, ", "))
		}
		if t.SavedTo != "" {
			fmt.Fprintf(&sb, "\nSaved file: %s", t.SavedTo)
		}
		if len(t.Sources) > 0 {
			fmt.Fprintf(&sb, "\nSources (%d): %s", len(t.Sources), strings.Join(t.Sources, ", "))
		}
		if t.Report != nil && t.Report.Summary != "" {
			sb.WriteString("\n\n" + t.Report.Summary)
		} else if t.ReplyExcerpt != "" {
			sb.WriteString("\n\n" + t.ReplyExcerpt)
		} else if t.NeedsHumanReason != "" {
			sb.WriteString("\nNeeds human: " + t.NeedsHumanReason)
		} else if t.Error != "" {
			sb.WriteString("\nError: " + t.Error)
		}
		return toolOK(sb.String(), t)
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

func (s *Server) formatNativeWebResult(res *webagent.NativeResult, task *webagent.DelegateTask, err error) callToolResult {
	if err != nil && (res == nil || res.Status != string(webagent.TaskNeedsHuman)) {
		return toolErr(err.Error())
	}
	// Async background launch path (wait=false)
	if res == nil && task != nil && task.Status == webagent.TaskRunning {
		acct := task.Account
		if acct == "" {
			acct = fmt.Sprintf("u:%d", task.AuthUser)
		}
		return toolOK(
			fmt.Sprintf("Started background Gemini Web [%s] task %s (account=%s). Poll `web_agent_status` with task_id=%q (or cancel with `web_agent_cancel`).", task.Mode, task.ID, acct, task.ID),
			task,
		)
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
	modelTag := ""
	if res.ServedModel != "" {
		modelTag = ", model=" + res.ServedModel
	} else if res.Model != "" {
		modelTag = ", model=" + res.Model
	}
	fmt.Fprintf(&sb, "Gemini Web [%s] completed (task_id=%s, account=%s%s, %.1fs)\n", toolLbl, res.TaskID, acct, modelTag, float64(res.DurationMs)/1000.0)
	if res.FailoverFrom != "" {
		fmt.Fprintf(&sb, "[Auto-failover] %s -> %s\n", res.FailoverFrom, acct)
	}
	if res.PageURL != "" {
		fmt.Fprintf(&sb, "Chat URL: %s\n", res.PageURL)
	}
	if len(res.FilesSent) > 0 {
		fmt.Fprintf(&sb, "Uploaded: %d file(s)\n", len(res.FilesSent))
	}
	if res.CanvasTitle != "" {
		fmt.Fprintf(&sb, "Canvas: %s\n", res.CanvasTitle)
	}
	if len(res.SavedVideos) > 0 {
		fmt.Fprintf(&sb, "Saved videos:\n- %s\n", strings.Join(res.SavedVideos, "\n- "))
	}
	if len(res.SavedAudio) > 0 {
		fmt.Fprintf(&sb, "Saved audio:\n- %s\n", strings.Join(res.SavedAudio, "\n- "))
	}
	if len(res.SavedImages) > 0 {
		fmt.Fprintf(&sb, "Saved images:\n- %s\n", strings.Join(res.SavedImages, "\n- "))
	}
	if res.SavedTo != "" {
		fmt.Fprintf(&sb, "Saved file: %s\n", res.SavedTo)
	}
	if len(res.Sources) > 0 {
		fmt.Fprintf(&sb, "Sources (%d):\n- %s\n", len(res.Sources), strings.Join(res.Sources, "\n- "))
	}
	if res.CanvasContent != "" {
		sb.WriteString("\n--- Canvas Artifact ---\n" + res.CanvasContent + "\n")
		if res.Reply != "" && res.Reply != res.CanvasContent {
			sb.WriteString("\n--- Chat Summary ---\n" + res.Reply)
		}
	} else if res.Reply != "" {
		sb.WriteString("\n" + res.Reply)
	}
	if res.QuotaNote != "" {
		fmt.Fprintf(&sb, "\n\n[Web Note] %s", res.QuotaNote)
	}
	return toolOK(sb.String(), res)
}

func clampTimeoutSec(sec, defaultSec, maxSec int) time.Duration {
	if sec <= 0 {
		if defaultSec <= 0 {
			return 0
		}
		return time.Duration(defaultSec) * time.Second
	}
	if sec > maxSec {
		sec = maxSec
	}
	return time.Duration(sec) * time.Second
}

func (s *Server) toolGeminiWebAsk(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt       string   `json:"prompt"`
		Files        []string `json:"files"`
		Tool         string   `json:"tool"`
		Extensions   []string `json:"extensions"`
		Gem          string   `json:"gem"`
		Model        string   `json:"model"`
		Account      string   `json:"account"`
		ContinueTask string   `json:"continue_task"`
		ChatURL      string   `json:"chat_url"`
		SaveTo       string   `json:"save_to"`
		OutputPath   string   `json:"output_path"`
		Wait         *bool    `json:"wait"`
		TimeoutSec   int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Files:        args.Files,
		Tool:         webagent.NormalizeNativeTool(args.Tool),
		Extensions:   args.Extensions,
		Gem:          args.Gem,
		Model:        args.Model,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		SaveTo:       args.SaveTo,
		OutputPath:   args.OutputPath,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 0, 1800),
	})
	return s.formatNativeWebResult(res, task, err)
}

func (s *Server) toolGeminiWebTask(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt       string   `json:"prompt"`
		Files        []string `json:"files"`
		Extensions   []string `json:"extensions"`
		Account      string   `json:"account"`
		ContinueTask string   `json:"continue_task"`
		ChatURL      string   `json:"chat_url"`
		SaveTo       string   `json:"save_to"`
		Wait         *bool    `json:"wait"`
		TimeoutSec   int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Files:        args.Files,
		Tool:         webagent.NativeToolTask,
		Extensions:   args.Extensions,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		SaveTo:       args.SaveTo,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 600, 1800),
	})
	return s.formatNativeWebResult(res, task, err)
}

func (s *Server) toolGeminiWebDeepResearch(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt       string   `json:"prompt"`
		Files        []string `json:"files"`
		SaveTo       string   `json:"save_to"`
		Account      string   `json:"account"`
		ContinueTask string   `json:"continue_task"`
		ChatURL      string   `json:"chat_url"`
		Wait         *bool    `json:"wait"`
		TimeoutSec   int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Files:        args.Files,
		Tool:         webagent.NativeToolDeepResearch,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		SaveTo:       args.SaveTo,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 720, 1800),
	})
	return s.formatNativeWebResult(res, task, err)
}

func (s *Server) toolGeminiWebAnalyzeMedia(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Files        []string `json:"files"`
		Prompt       string   `json:"prompt"`
		Model        string   `json:"model"`
		Account      string   `json:"account"`
		ContinueTask string   `json:"continue_task"`
		ChatURL      string   `json:"chat_url"`
		SaveTo       string   `json:"save_to"`
		Wait         *bool    `json:"wait"`
		TimeoutSec   int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	if len(args.Files) == 0 && strings.TrimSpace(args.ContinueTask) == "" && strings.TrimSpace(args.ChatURL) == "" {
		return toolErr("files is required (or pass continue_task / chat_url to follow up on previously uploaded media)")
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Files:        args.Files,
		Model:        args.Model,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		SaveTo:       args.SaveTo,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 360, 1800),
	})
	return s.formatNativeWebResult(res, task, err)
}

func (s *Server) toolGeminiWebVideo(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt          string   `json:"prompt"`
		OutputPath      string   `json:"output_path"`
		ReferenceImages []string `json:"reference_images"`
		Account         string   `json:"account"`
		ContinueTask    string   `json:"continue_task"`
		ChatURL         string   `json:"chat_url"`
		Wait            *bool    `json:"wait"`
		TimeoutSec      int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Files:        args.ReferenceImages,
		Tool:         webagent.NativeToolVideo,
		OutputPath:   args.OutputPath,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 480, 1200),
	})
	return s.formatNativeWebResult(res, task, err)
}

func (s *Server) toolGeminiWebMusic(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt       string `json:"prompt"`
		OutputPath   string `json:"output_path"`
		Account      string `json:"account"`
		ContinueTask string `json:"continue_task"`
		ChatURL      string `json:"chat_url"`
		Wait         *bool  `json:"wait"`
		TimeoutSec   int    `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Tool:         webagent.NativeToolMusic,
		OutputPath:   args.OutputPath,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 300, 900),
	})
	return s.formatNativeWebResult(res, task, err)
}

func (s *Server) toolGeminiWebCanvas(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt       string   `json:"prompt"`
		Files        []string `json:"files"`
		SaveTo       string   `json:"save_to"`
		Model        string   `json:"model"`
		Account      string   `json:"account"`
		ContinueTask string   `json:"continue_task"`
		ChatURL      string   `json:"chat_url"`
		Wait         *bool    `json:"wait"`
		TimeoutSec   int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Files:        args.Files,
		Tool:         webagent.NativeToolCanvas,
		Model:        args.Model,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		SaveTo:       args.SaveTo,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 300, 1200),
	})
	return s.formatNativeWebResult(res, task, err)
}

func (s *Server) toolGeminiWebWorkspace(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt       string   `json:"prompt"`
		Extensions   []string `json:"extensions"`
		Account      string   `json:"account"`
		ContinueTask string   `json:"continue_task"`
		ChatURL      string   `json:"chat_url"`
		SaveTo       string   `json:"save_to"`
		Wait         *bool    `json:"wait"`
		TimeoutSec   int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	exts := args.Extensions
	if len(exts) == 0 && !strings.Contains(args.Prompt, "@") {
		exts = []string{"workspace"}
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Extensions:   exts,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		SaveTo:       args.SaveTo,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 300, 900),
	})
	return s.formatNativeWebResult(res, task, err)
}

func (s *Server) toolGeminiWebImage(ctx context.Context, rawArgs json.RawMessage) callToolResult {
	var args struct {
		Prompt          string   `json:"prompt"`
		OutputPath      string   `json:"output_path"`
		ReferenceImages []string `json:"reference_images"`
		Account         string   `json:"account"`
		ContinueTask    string   `json:"continue_task"`
		ChatURL         string   `json:"chat_url"`
		Wait            *bool    `json:"wait"`
		TimeoutSec      int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Prompt) == "" {
		return toolErr("prompt is required")
	}
	res, task, err := s.webOrch.StartNative(ctx, webagent.NativeRequest{
		Prompt:       args.Prompt,
		Files:        args.ReferenceImages,
		Tool:         webagent.NativeToolImage,
		OutputPath:   args.OutputPath,
		Account:      args.Account,
		ContinueTask: args.ContinueTask,
		ChatURL:      args.ChatURL,
		Wait:         args.Wait,
		Timeout:      clampTimeoutSec(args.TimeoutSec, 240, 900),
	})
	return s.formatNativeWebResult(res, task, err)
}
