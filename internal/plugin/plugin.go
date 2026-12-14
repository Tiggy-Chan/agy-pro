package plugin

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

//go:embed assets/logo.svg
var logoSVG []byte

const (
	PluginName         = "agy-pro"
	ManagedSkillMarker = "<!-- managed-by: agy-pro -->"
)

// DefaultPluginDir returns Antigravity's global plugin discovery path (~/.gemini/config/plugins/agy-pro).
func DefaultPluginDir() string {
	return filepath.Join(vault.HomeDir(), ".gemini", "config", "plugins", PluginName)
}

// DefaultSkillsDir returns Antigravity's global bare skill directory (~/.gemini/config/skills)
// used to register un-namespaced `/next` slash command autocomplete across CLI and Desktop.
func DefaultSkillsDir() string {
	return filepath.Join(vault.HomeDir(), ".gemini", "config", "skills")
}

func quoteHookCommand(binPath string) string {
	if runtime.GOOS == "windows" {
		return `"` + binPath + `" _hook`
	}
	return "'" + strings.ReplaceAll(binPath, "'", `'\''`) + "' _hook"
}

func buildHooksJSON(binPath string) ([]byte, error) {
	hooksConfig := map[string]any{
		"agy-pro-slash": map[string]any{
			"PreInvocation": []map[string]any{
				{
					"type":    "command",
					"command": quoteHookCommand(binPath),
					"timeout": 35,
				},
			},
		},
	}
	b, err := json.MarshalIndent(hooksConfig, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// InstallOptions controls plugin installation into Antigravity Desktop App & CLI.
type InstallOptions struct {
	Dir         string
	SkillsDir   string
	BinaryPath  string
	WithSidecar bool
	WebPolicy   string // balanced (default) | aggressive | quota-guard | manual
}

// InstallResult summarizes written plugin files.
type InstallResult struct {
	Dir          string
	Version      string
	Binary       string
	Files        []string
	HasGuard     bool
	HasHook      bool
	HasNextSkill bool
	WebPolicy    string
}

// Status reports the installed plugin state on this machine.
type Status struct {
	Installed    bool   `json:"installed"`
	Dir          string `json:"dir"`
	Version      string `json:"version,omitempty"`
	BinaryPath   string `json:"binary_path,omitempty"`
	HasSidecar   bool   `json:"has_sidecar"`
	HasHook      bool   `json:"has_hook"`
	HasNextSkill bool   `json:"has_next_skill"`
	WebPolicy    string `json:"web_policy,omitempty"`
}

// Install writes a schema-compliant Antigravity Plugin + MCP App + Rules + Skill (+ optional Sidecar)
// into opts.Dir (default ~/.gemini/config/plugins/agy-pro).
func Install(opts InstallOptions) (*InstallResult, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = DefaultPluginDir()
	}
	binPath := strings.TrimSpace(opts.BinaryPath)
	if binPath == "" {
		exe, err := os.Executable()
		if err != nil || exe == "" {
			return nil, fmt.Errorf("locate agy-pro executable: %w", err)
		}
		if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil {
			exe = resolved
		}
		binPath = exe
	}

	manifest := map[string]any{
		"$schema":     "https://antigravity.google/schemas/v1/plugin.json",
		"name":        PluginName,
		"displayName": "agy-pro",
		"version":     vault.Version,
		"description": "Pure-Go multi-account pool, Desktop hot-swap control, Google Colab GPU workbench, unified Desktop/CLI token usage analytics, and Gemini Web Pro AI delegation & live web quota monitor.",
		"logo":        "assets/logo.svg",
		"suggestedPrompts": []string{
			"Open the agy-pro dashboard to inspect my account pool, Colab GPUs, token usage, and Gemini Web Pro quota",
			"Delegate a codebase reconnaissance or edit task to Gemini Web Pro so it runs on my web subscription quota",
			"Run my Python script on a Colab GPU (G4,A100,L4 fallback) and auto-stop when finished",
		},
		"author": map[string]string{
			"name": vault.Author,
			"url":  vault.RepoURL,
		},
		"homepage":   vault.RepoURL,
		"repository": vault.RepoURL,
		"keywords":   []string{"colab", "gpu", "quota", "usage", "multi-account", "gemini-web", "subagent"},
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}

	mcpConfig := map[string]any{
		"mcpServers": map[string]any{
			"core": map[string]any{
				"command": binPath,
				"args":    []string{"mcp"},
				"tools": map[string]any{
					"gemini_web_ask":           map[string]any{"eager": true},
					"gemini_web_analyze_media": map[string]any{"eager": true},
					"gemini_web_deep_research": map[string]any{"eager": true},
					"gemini_web_task":          map[string]any{"eager": true},
					"gemini_web_canvas":        map[string]any{"eager": true},
					"gemini_web_workspace":     map[string]any{"eager": true},
					"gemini_web_video":         map[string]any{"eager": true},
				},
			},
		},
	}
	mcpBytes, err := json.MarshalIndent(mcpConfig, "", "  ")
	if err != nil {
		return nil, err
	}

	webPolicy := strings.TrimSpace(opts.WebPolicy)
	if webPolicy == "" {
		webPolicy = webagent.EffectivePolicy(webagent.NewStore("").LoadState())
	} else if norm, ok := webagent.NormalizePolicy(webPolicy); ok {
		webPolicy = norm
	} else {
		webPolicy = webagent.DefaultWebPolicy
	}

	hooksBytes, err := buildHooksJSON(binPath)
	if err != nil {
		return nil, err
	}

	files := map[string][]byte{
		"plugin.json":                   append(manifestBytes, '\n'),
		"mcp_config.json":               append(mcpBytes, '\n'),
		"hooks.json":                    hooksBytes,
		"assets/logo.svg":               logoSVG,
		"README.md":                     []byte(pluginReadmeMD),
		"rules/AGENTS.md":               []byte(renderPluginRuleMD(webPolicy)),
		"skills/agy-pro-colab/SKILL.md": []byte(pluginSkillMD),
		"skills/web-research/SKILL.md":  []byte(pluginWebResearchSkillMD),
		"skills/web-offload/SKILL.md":   []byte(pluginWebOffloadSkillMD),
		"skills/web-media/SKILL.md":     []byte(pluginWebMediaSkillMD),
	}

	if opts.WithSidecar {
		sidecar := map[string]any{
			"display_name":   "Colab Burn-Rate Guard",
			"description":    "Periodically checks locally tracked active Google Colab VMs for compute unit burn and dispatches desktop alerts (makes zero network requests when no VM is active).",
			"command":        binPath,
			"args":           []string{"colab", "watch", "--interval", "5m"},
			"restart_policy": "on-failure",
		}
		sb, sErr := json.MarshalIndent(sidecar, "", "  ")
		if sErr != nil {
			return nil, sErr
		}
		files["sidecars/colab-guard/sidecar.json"] = append(sb, '\n')
	}

	// Write auxiliary files first in deterministic order and write plugin.json LAST
	// so an interrupted install never advertises a half-written new version.
	orderedPaths := []string{
		"mcp_config.json",
		"hooks.json",
		"assets/logo.svg",
		"README.md",
		"rules/AGENTS.md",
		"skills/agy-pro-colab/SKILL.md",
		"skills/web-research/SKILL.md",
		"skills/web-offload/SKILL.md",
		"skills/web-media/SKILL.md",
	}
	if opts.WithSidecar {
		orderedPaths = append(orderedPaths, "sidecars/colab-guard/sidecar.json")
	}
	orderedPaths = append(orderedPaths, "plugin.json")

	written := make([]string, 0, len(orderedPaths))
	for _, rel := range orderedPaths {
		content := files[rel]
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := vault.AtomicWriteFile(full, content, 0o644); err != nil {
			return nil, err
		}
		written = append(written, rel)
	}
	if !opts.WithSidecar {
		_ = os.RemoveAll(filepath.Join(dir, "sidecars", "colab-guard"))
	}
	// Remove superseded umbrella skill directory so the 3 focused intent skills trigger cleanly.
	_ = os.RemoveAll(filepath.Join(dir, "skills", "agy-pro-web-agent"))

	skillsDir := strings.TrimSpace(opts.SkillsDir)
	if skillsDir == "" && filepath.Clean(dir) == filepath.Clean(DefaultPluginDir()) {
		skillsDir = DefaultSkillsDir()
	}
	hasNextSkill := false
	if skillsDir != "" {
		if installed, sErr := installManagedNextSkill(skillsDir); sErr == nil && installed {
			hasNextSkill = true
		}
	}

	return &InstallResult{
		Dir:          dir,
		Version:      vault.Version,
		Binary:       binPath,
		Files:        written,
		HasGuard:     opts.WithSidecar,
		HasHook:      true,
		HasNextSkill: hasNextSkill,
		WebPolicy:    webPolicy,
	}, nil
}

// SyncWebPolicyRule updates rules/AGENTS.md in an already-installed agy-pro plugin directory
// so changing `agy-pro web policy` takes effect immediately without reinstalling everything.
func SyncWebPolicyRule(dir, webPolicy string) (bool, error) {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultPluginDir()
	}
	if _, err := os.Stat(filepath.Join(dir, "plugin.json")); err != nil {
		return false, nil
	}
	norm, ok := webagent.NormalizePolicy(webPolicy)
	if !ok {
		return false, fmt.Errorf("invalid web policy %q", webPolicy)
	}
	rulePath := filepath.Join(dir, "rules", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(rulePath), 0o755); err != nil {
		return false, err
	}
	if err := vault.AtomicWriteFile(rulePath, []byte(renderPluginRuleMD(norm)), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// EnsureSlashHook idempotently ensures `hooks.json` inside ~/.gemini/config/plugins/agy-pro
// and the bare `/next` skill in ~/.gemini/config/skills/next/SKILL.md without ever clobbering
// an existing plugin manifest, MCP config, bundled skills, or user-authored `next` skill.
func EnsureSlashHook(binPath string) error {
	return EnsureSlashHookInDirs(DefaultPluginDir(), DefaultSkillsDir(), binPath)
}

func EnsureSlashHookInDirs(pluginDir, skillsDir, binPath string) error {
	bin := strings.TrimSpace(binPath)
	if bin == "" {
		exe, err := os.Executable()
		if err == nil && exe != "" {
			if resolved, rErr := filepath.EvalSymlinks(exe); rErr == nil {
				exe = resolved
			}
			bin = exe
		}
	}
	if bin == "" {
		bin = "agy-pro"
	}

	// Only write a minimal plugin.json when the full plugin is not yet installed.
	mfPath := filepath.Join(pluginDir, "plugin.json")
	if _, err := os.Stat(mfPath); os.IsNotExist(err) {
		minimal := map[string]any{
			"$schema":     "https://antigravity.google/schemas/v1/plugin.json",
			"name":        PluginName,
			"displayName": "agy-pro",
			"version":     vault.Version,
			"description": "Zero-token in-session /next account hot-swap for agy-pro.",
			"repository":  vault.RepoURL,
		}
		if mb, mErr := json.MarshalIndent(minimal, "", "  "); mErr == nil {
			if err := writeIfChanged(mfPath, append(mb, '\n')); err != nil {
				return err
			}
		}
	}

	hooksBytes, err := buildHooksJSON(bin)
	if err != nil {
		return err
	}
	if err := writeIfChanged(filepath.Join(pluginDir, "hooks.json"), hooksBytes); err != nil {
		return err
	}
	if strings.TrimSpace(skillsDir) != "" {
		if _, err := installManagedNextSkill(skillsDir); err != nil {
			return err
		}
	}
	return nil
}

func installManagedNextSkill(skillsDir string) (bool, error) {
	dst := filepath.Join(skillsDir, "next", "SKILL.md")
	content := []byte(nextSkillMD)
	if existing, err := os.ReadFile(dst); err == nil {
		// Never overwrite a user-authored custom `/next` skill that lacks our managed marker.
		if !bytes.Contains(existing, []byte(ManagedSkillMarker)) {
			return false, nil
		}
		if bytes.Equal(existing, content) {
			return true, nil
		}
	}
	if err := writeIfChanged(dst, content); err != nil {
		return false, err
	}
	return true, nil
}

func writeIfChanged(path string, content []byte) error {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, content) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return vault.AtomicWriteFile(path, content, 0o644)
}

// Uninstall removes an installed agy-pro plugin directory after verifying plugin.json ownership,
// and cleans up the managed global `/next` skill if present.
func Uninstall(dir string) error {
	skillsDir := ""
	if strings.TrimSpace(dir) == "" || filepath.Clean(dir) == filepath.Clean(DefaultPluginDir()) {
		skillsDir = DefaultSkillsDir()
	}
	return UninstallInDirs(dir, skillsDir)
}

func UninstallInDirs(dir, skillsDir string) error {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultPluginDir()
	}
	cleanDir := filepath.Clean(dir)
	home := filepath.Clean(vault.HomeDir())
	if cleanDir == "/" || cleanDir == "." || cleanDir == home || cleanDir == filepath.VolumeName(cleanDir)+string(os.PathSeparator) {
		return fmt.Errorf("refusing to remove unsafe directory %q", dir)
	}
	mfPath := filepath.Join(cleanDir, "plugin.json")
	raw, err := os.ReadFile(mfPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var mf struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil || mf.Name != PluginName {
		return fmt.Errorf("refusing to remove %q: plugin.json does not belong to %q (found %q)", cleanDir, PluginName, mf.Name)
	}
	if err := os.RemoveAll(cleanDir); err != nil {
		return err
	}
	if strings.TrimSpace(skillsDir) != "" {
		nextFile := filepath.Join(skillsDir, "next", "SKILL.md")
		if existing, rErr := os.ReadFile(nextFile); rErr == nil && bytes.Contains(existing, []byte(ManagedSkillMarker)) {
			_ = os.RemoveAll(filepath.Join(skillsDir, "next"))
		}
	}
	return nil
}

// InspectStatus reads metadata from an installed agy-pro plugin directory.
func InspectStatus(dir string) Status {
	skillsDir := ""
	if strings.TrimSpace(dir) == "" || filepath.Clean(dir) == filepath.Clean(DefaultPluginDir()) {
		skillsDir = DefaultSkillsDir()
	}
	return InspectStatusInDirs(dir, skillsDir)
}

func InspectStatusInDirs(dir, skillsDir string) Status {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultPluginDir()
	}
	st := Status{Dir: dir}
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return st
	}
	st.Installed = true
	var mf struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &mf) == nil {
		st.Version = mf.Version
	}
	if mcRaw, err := os.ReadFile(filepath.Join(dir, "mcp_config.json")); err == nil {
		var mc struct {
			MCPServers map[string]struct {
				Command string `json:"command"`
			} `json:"mcpServers"`
		}
		if json.Unmarshal(mcRaw, &mc) == nil {
			if srv, ok := mc.MCPServers["core"]; ok {
				st.BinaryPath = srv.Command
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sidecars", "colab-guard", "sidecar.json")); err == nil {
		st.HasSidecar = true
	}
	if ruleRaw, err := os.ReadFile(filepath.Join(dir, "rules", "AGENTS.md")); err == nil {
		st.WebPolicy = detectPolicyFromRule(string(ruleRaw))
	}
	if _, err := os.Stat(filepath.Join(dir, "hooks.json")); err == nil {
		st.HasHook = true
	}
	if skillsDir != "" {
		if _, err := os.Stat(filepath.Join(skillsDir, "next", "SKILL.md")); err == nil {
			st.HasNextSkill = true
		}
	}
	return st
}

func detectPolicyFromRule(md string) string {
	for _, p := range []string{webagent.PolicyAggressive, webagent.PolicyQuotaGuard, webagent.PolicyManual, webagent.PolicyBalanced} {
		if strings.Contains(md, "Web Delegation Policy: `"+p+"`") {
			return p
		}
	}
	return webagent.DefaultWebPolicy
}

func renderPluginRuleMD(policy string) string {
	norm, ok := webagent.NormalizePolicy(policy)
	if !ok {
		norm = webagent.DefaultWebPolicy
	}
	var triggerLine string
	switch norm {
	case webagent.PolicyAggressive:
		triggerLine = "**Active Web Delegation Policy: `aggressive`** — Actively maximize Gemini Web Pro/Ultra usage (0 Antigravity quota, smartest unlocked model locked with strict anti-downgrade protection, 2–8s pure-Go Direct HTTP fast path). Proactively use the bundled `web-research`, `web-offload`, and `web-media` skills: route Deep Research / Task Mode (`gemini_web_deep_research`, `gemini_web_task`), cold code/diff reviews & large log/bulk semantic analysis (`gemini_web_ask` or parallel `agy-pro web ask --raw --stdin`), Canvas prototypes (`gemini_web_canvas`), media/PDF/multi-screenshot QA (`gemini_web_analyze_media`), Veo/Lyria (`gemini_web_video`, `gemini_web_music`), and `@YouTube`/`@Drive`/`@Gmail` (`gemini_web_workspace`) to Gemini Web. Use `wait: false` for long runs and `continue_task` for multi-turn iteration."
	case webagent.PolicyQuotaGuard:
		triggerLine = "**Active Web Delegation Policy: `quota-guard`** — Default to native Antigravity for routine local coding. Route Web-exclusive P0 capabilities (`web-research`, `web-media`) to Gemini Web, and offload heavy analysis/reviews (`web-offload` → `gemini_web_ask`) whenever local Antigravity pool quota is low (<20% remaining / cooling)."
	case webagent.PolicyManual:
		triggerLine = "**Active Web Delegation Policy: `manual`** — Never auto-delegate to Gemini Web. Only invoke `gemini_web_*` / `web_agent_run` when the user explicitly asks to use Gemini Web or its exclusive tools (Deep Research, Veo video, Lyria music, Canvas, large media analysis, @YouTube/@Drive/@Gmail)."
	default:
		triggerLine = "**Active Web Delegation Policy: `balanced`** — Keep interactive coding, git/build/SSH loops, quick search, and routine 1K mockups on native Antigravity. Route **Web-exclusive P0 capabilities** (0 Antigravity quota, smartest model locked) via `web-research` and `web-media`: (a) multi-source Deep Research → `gemini_web_deep_research`; (b) Task Mode → `gemini_web_task`; (c) Veo video → `gemini_web_video`; (d) Lyria music → `gemini_web_music`; (e) Canvas artifacts → `gemini_web_canvas`; (f) local video/audio/large PDF/multi-screenshot analysis → `gemini_web_analyze_media`; (g) `@YouTube`/`@Google Drive`/`@Gmail`/`@Google Docs` → `gemini_web_workspace`. Use `continue_task` for multi-turn follow-ups."
	}

	return `# agy-pro Colab Cost & Gemini Web Routing Guard

1. **Always stop Colab GPU/TPU runtimes when finished**: Google Colab bills Compute Units continuously while a VM is alive even when idle. For one-shot scripts, pass ` + "`auto_stop: true`" + ` to ` + "`run_colab_code`" + `, or call ` + "`stop_colab_runtime`" + ` immediately after retrieving outputs and verify ` + "`0.00 CU/h`" + ` burn rate.
2. **Download artifacts before stopping**: Stopping a Colab runtime destroys its ephemeral ` + "`/content`" + ` disk. Retrieve plots, checkpoints, or generated images via ` + "`colab_download_file`" + ` before calling ` + "`stop_colab_runtime`" + `.
3. **Prefer right-sized GPUs with fallback**: Default to ` + "`L4`" + ` for standard inference/testing, or pass comma-separated fallback chains such as ` + "`G4,A100,L4`" + ` when requesting high-VRAM GPUs during peak hours.
4. **Gemini Web Pro Auto-Delegation Boundary**: ` + triggerLine + `
5. **Direct Invocation, Strict Flagship Quality & Silent Fallback**: Call ` + "`gemini_web_*`" + ` tools directly without extra pre-flight ` + "`get_web_status`" + ` round-trips. By default ` + "`agy-pro`" + ` locks onto each account's smartest unlocked model (e.g. ` + "`4 Neon`" + ` / ` + "`4 Carbon`" + `) and refuses silent congestion downgrades to low-tier models. If a web tool returns an error or ` + "`needs_human`" + `, fall back silently to native Antigravity (or surface ` + "`agy-pro web login`" + ` only when the user explicitly requested Gemini Web). Always verify workspace edits locally (diff/tests); ` + "`web_agent_rollback`" + ` atomically undoes the last patch.
`
}

const pluginReadmeMD = `# agy-pro Workbench for Antigravity

Pure-Go, zero-Python Antigravity Plugin + MCP App powered by your local ` + "`agy-pro`" + ` binary:

- **Account Pool & Desktop Hot-Swap**: Monitor Gemini + Claude/GPT 5h/7d quotas across all vault accounts and live hot-swap accounts when Antigravity Desktop is launched via ` + "`agy-pro app`" + `.
- **Google Colab GPU Workbench**: Zero-relogin multi-account CU balances, 90-day FIFO expiry, multi-GPU auto-fallback (` + "`G4,A100,L4`" + `), Jupyter WebSocket code execution, file sync, and one-click stop guard.
- **Unified Token Usage**: Aggregates both Antigravity Desktop (` + "`~/.gemini/antigravity`" + `) and Antigravity CLI (` + "`~/.gemini/antigravity-cli`" + `) token bills across Today / 7d / All.
- **Gemini Web Pro Subagent & Live Web Quota**: Delegates local workspace reconnaissance or edits to your Gemini Web Pro subscription via Streamable HTTP MCP (Developer Mode) or Local Tool-Bridge (` + "`gemini.google.com/app`" + `), with real-time 5h/Weekly web quota monitoring and one-click atomic rollback.
`

const nextSkillMD = `---
name: next
description: >-
  Hot-swap to the next eligible Google account (respecting reserve threshold) or
  /next <keyword> live inside the current session with zero tokens.
disable-model-invocation: true
---
` + ManagedSkillMarker + `

# /next

Switches the active Google account live inside the current Antigravity session with zero token consumption via agy-pro's PreInvocation hook.

- ` + "`/next`" + `: hot-swap to the next available account respecting the active routing strategy and reserve threshold (default 2%).
- ` + "`/next <keyword>`" + `: hot-swap and lock onto a specific matching account.
- If hooks are disabled in your environment, call the ` + "`switch_account`" + ` MCP tool or run ` + "`agy-pro next`" + ` in your terminal.
`

const pluginSkillMD = `---
name: agy-pro-colab
description: >-
  Manage multi-account quotas, Desktop App hot-swap, unified token usage, and
  Google Colab GPU runtimes via agy-pro MCP tools. Use when the user asks to
  open the agy-pro workbench, run Python/ML/image workloads on Colab GPUs, check
  CU balances or forget-to-stop VMs, or inspect combined Desktop + CLI usage.
---

# agy-pro Workbench & Colab GPU Operator

Use the bundled ` + "`agy-pro`" + ` MCP tools directly — no Python or separate Colab login required:

- **Open interactive UI**: call ` + "`open_dashboard`" + ` to mount the agy-pro Workbench in the side panel or full-page view.
- **Check accounts & Desktop hot-swap**: call ` + "`get_pool_status`" + ` or ` + "`switch_account`" + `.
- **Inspect combined Desktop + CLI token usage**: call ` + "`get_token_usage`" + ` (` + "`range`" + `: ` + "`today`" + ` | ` + "`7d`" + ` | ` + "`all`" + `, ` + "`source`" + `: ` + "`all`" + ` | ` + "`desktop`" + ` | ` + "`cli`" + `).
- **Run GPU workloads safely**:
  1. Check balances & active VMs with ` + "`get_colab_status`" + `.
  2. Use ` + "`run_colab_code`" + ` with ` + "`gpu: \"G4,A100,L4\"`" + ` (or ` + "`\"L4\"`" + `) and ` + "`auto_stop: true`" + ` for one-shot jobs.
  3. For multi-step workflows, call ` + "`create_colab_runtime`" + `, upload/run/download via ` + "`colab_upload_file`" + ` / ` + "`run_colab_code`" + ` / ` + "`colab_download_file`" + `, then always finish with ` + "`stop_colab_runtime`" + ` and confirm ` + "`0.00 CU/h`" + `.
`

const pluginWebResearchSkillMD = `---
name: web-research
description: >-
  优先使用 Gemini Web Pro/Ultra 独立网页额度（0 Antigravity 额度、锁定最高智商旗舰模型绝不降级）完成深度调研、多源事实核查、技术选型、竞品对比、学术文献综述与跨网站多步研究任务。触发词：「深度调研」「调研一下」「技术选型」「竞品对比」「方案对比」「调研报告」「查最新资料」「文献综述」「deep research」「compare options」「architecture comparison」「market research」；凡需多源综合调研而非单次查词时，必须优先使用本 skill。
---

# Web Deep Research & Autonomous Web Tasks (Zero AGY Quota)

Use Gemini Web's separate Pro/Ultra quota pool for multi-source external research instead of burning Antigravity tokens on dozens of shallow web searches.

## 1. Tool Selection

| Need | MCP Tool | Key Flags |
| :--- | :--- | :--- |
| Multi-source tech/academic/competitor research report with citations | ` + "`gemini_web_deep_research`" + ` | ` + "`wait: false`" + ` (non-blocking), ` + "`save_to`" + `, ` + "`files`" + ` |
| Autonomous multi-step web lookup & deliverable synthesis (Task Mode) | ` + "`gemini_web_task`" + ` | ` + "`wait: false`" + `, ` + "`save_to`" + `, ` + "`extensions`" + ` |
| Fast web-grounded technical Q&A or doc comparison (2–8s Direct HTTP) | ` + "`gemini_web_ask`" + ` | ` + "`files`" + `, ` + "`continue_task`" + ` |

## 2. Execution Playbook

1. **Invoke directly (no pre-flight status check)**: Call ` + "`gemini_web_deep_research`" + ` or ` + "`gemini_web_task`" + ` immediately. For jobs expected to take >60s, pass ` + "`wait: false`" + ` so you can continue local work in parallel, then fetch results via ` + "`web_agent_status(task_id)`" + `.
2. **Multi-turn refinement**: Reuse the returned ` + "`task_id`" + ` via ` + "`continue_task: 'webn-...'`" + ` to ask follow-up questions on the exact same report and account.
3. **Flagship quality guaranteed**: ` + "`agy-pro`" + ` enforces each account's smartest unlocked model (e.g. ` + "`4 Neon`" + ` / ` + "`4 Carbon`" + `) and automatically fails over or returns an error rather than accepting a downgraded fast model.
4. **Silent fallback**: If the web tool fails (e.g. not signed in or all accounts congested), fall back seamlessly to native ` + "`search_web`" + ` without blocking the user.
`

const pluginWebOffloadSkillMD = `---
name: web-offload
description: >-
  优先使用 Gemini Web 2~8s 纯 Go HTTP 直连快车道（0 Antigravity 额度、锁定最高智商模型不降级）卸载高频重分析与长文草稿任务：独立第二视角冷 Code Review / Diff 审计 / 架构二审、>200 行大日志与崩溃堆栈/压测报告根因分析、大批量文本/聊天记录/工单的脚本级并发语义分类与归因，以及长文方案与交互式 HTML Canvas 原型草稿。触发词：「冷审」「二审」「换个视角」「独立 review」「审一下 diff」「大日志」「压测分析」「批量分析」「全量统计」「语义分类」「交互式 HTML 原型」「second opinion」「cold review」「canvas prototype」。
---

# Web Fast-Path Offload & Parallel Second Brain (Zero AGY Quota)

` + "`agy-pro`" + ` routes standard prompts and file uploads over a **2–8s pure-Go Direct HTTP engine** (zero browser popup, smartest Pro/Ultra model locked, zero Antigravity token drain). Use it as a fast parallel second brain instead of burning Antigravity quota on subagents or writing crude keyword regexes.

## 1. High-Leverage Offload Patterns

| Task | Preferred Invocation | Why |
| :--- | :--- | :--- |
| Cold Code Review / MR diff second-opinion / pre-refactor audit | ` + "`gemini_web_ask(files=[...], prompt=...)`" + ` | Independent flagship-model perspective; upload diff or source files directly with 0 AGY token cost |
| Large logs, stack traces, benchmark/stress dumps (>200 lines) | ` + "`gemini_web_ask(files=[...], prompt=...)`" + ` | Keep raw noisy logs out of main Antigravity context; return concise root causes only |
| Bulk semantic classification / attribution over hundreds or thousands of chats/logs/tickets in scripts | Parallel CLI: ` + "`agy-pro web ask --raw --stdin \"<prompt>\"`" + ` (or ` + "`-f <chunk>`" + `) | Drains multi-account Pro/Ultra web pool concurrently from Python/Shell scripts instead of crude regexes or burning AGY tokens |
| Long-form design docs, specs, interactive HTML/React prototypes | ` + "`gemini_web_canvas(prompt=..., save_to=...)`" + ` | Extracts the full Canvas side-panel artifact straight to local disk; refine with ` + "`continue_task`" + ` |
| Tight interactive edit-build-test loops, git/SSH/device commands | **Stay Native Antigravity** | Lowest latency for local commands and incremental patches |

## 2. Operating Rules

1. **Call directly & keep iterating**: No pre-flight ` + "`get_web_status`" + ` needed. Use ` + "`continue_task: 'webn-...'`" + ` for follow-ups on the same uploaded files or Canvas artifact.
2. **No silent downgrade**: Omit ` + "`model`" + ` (or use ` + "`pro`" + `/` + "`thinking`" + `) — ` + "`agy-pro`" + ` enforces the smartest unlocked model and fails over across accounts if congested. Only pass ` + "`model: \"fast\"`" + ` if the user explicitly asks for fast/low-tier output.
3. **Silent fallback**: On any web error, fall back cleanly to native Antigravity without interrupting the user.
`

const pluginWebMediaSkillMD = `---
name: web-media
description: >-
  强制优先使用 Gemini Web 原生多模态与 Google 生态能力（0 Antigravity 额度、规避原生多图缓存断崖、锁定旗舰模型）：本地视频/音频/大 PDF/≥3 张截图与模拟器 UI 质检分析、Veo 视频生成、Lyria 音乐配乐生成、2K 高清 Imagen 生图/改图，以及 @YouTube 视频总结、@Google Drive / @Gmail / @Google Docs 检索。触发词：「分析视频」「分析音频」「看这个 PDF」「多张截图」「UI 质检」「模拟器截图」「生成视频」「Veo」「生成音乐」「配乐」「Lyria」「2K 生图」「YouTube 视频」「总结视频」「查 Google Drive」「查 Gmail」「analyze video」「analyze audio」「youtube summary」。
---

# Web Multimodal Studio & Google Workspace Extensions (Zero AGY Quota)

Use Gemini Web's native multimodal upload, media generators, and signed-in Google extensions directly from Antigravity.

## 1. Tool Matrix

| Need | MCP Tool | Notes |
| :--- | :--- | :--- |
| Local video (MP4/MOV/WebM), audio (WAV/MP3), large PDFs, or ≥3 screenshots / UI QA | ` + "`gemini_web_analyze_media`" + ` | Avoids Antigravity's multimodal KV-cache cliff; follow up with ` + "`continue_task`" + ` without re-uploading |
| Video generation (text-to-video or image-to-video via Veo) | ` + "`gemini_web_video`" + ` | Pass ` + "`output_path`" + ` + ` + "`wait: false`" + ` for non-blocking render; auto-downloads MP4 |
| Music / BGM / audio generation (Lyria) | ` + "`gemini_web_music`" + ` | Pass ` + "`output_path`" + `; auto-downloads MP3/WAV |
| @YouTube video summaries, @Google Drive, @Gmail, @Google Docs, @Google Maps | ` + "`gemini_web_workspace`" + ` | Pass ` + "`extensions: ['youtube']`" + ` / ` + "`['drive','docs']`" + ` / ` + "`['gmail']`" + ` |
| 2K Web Imagen generation or reference-image editing | ` + "`gemini_web_image`" + ` | Downloads full-res ` + "`=s0`" + ` output; reserve native ` + "`generate_image`" + ` for quick 1K mockups |

## 2. Operating Rules

1. **Direct invocation**: Call the matching ` + "`gemini_web_*`" + ` tool directly without pre-flight status checks.
2. **Async long renders**: For Veo video or Lyria music, prefer ` + "`wait: false`" + ` and check ` + "`web_agent_status(task_id)`" + ` so local work continues unblocked.
3. **Silent fallback**: If Gemini Web returns an error or ` + "`needs_human`" + `, fall back silently to native tools (or ` + "`research`" + ` ` + "`flash`" + ` subagent for bulk images) unless the user explicitly requested a Web-exclusive generator like Veo/Lyria.
`
