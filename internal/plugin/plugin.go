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
		"plugin.json":                       append(manifestBytes, '\n'),
		"mcp_config.json":                   append(mcpBytes, '\n'),
		"hooks.json":                        hooksBytes,
		"assets/logo.svg":                   logoSVG,
		"README.md":                         []byte(pluginReadmeMD),
		"rules/AGENTS.md":                   []byte(renderPluginRuleMD(webPolicy)),
		"skills/agy-pro-colab/SKILL.md":     []byte(pluginSkillMD),
		"skills/agy-pro-web-agent/SKILL.md": []byte(pluginWebAgentSkillMD),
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
		"skills/agy-pro-web-agent/SKILL.md",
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
		triggerLine = "**Active Web Delegation Policy: `aggressive`** — Maximize Gemini Web Pro/Ultra subscription usage. Route Web-exclusive P0 capabilities (`gemini_web_task`, `gemini_web_deep_research`, `gemini_web_video`, `gemini_web_music`, `gemini_web_canvas`, `gemini_web_analyze_media`, `gemini_web_workspace`) plus P1 cold reviews/2K Imagen (`gemini_web_ask`, `gemini_web_image`) to Gemini Web; use `wait: false` for long Task/Deep Research/Veo runs and `continue_task` for multi-turn follow-ups. Use `web_agent_run` only when multi-step workspace edits are explicitly desired."
	case webagent.PolicyQuotaGuard:
		triggerLine = "**Active Web Delegation Policy: `quota-guard`** — Default to native Antigravity for coding and routine 1K `generate_image`. Use Gemini Web tools (`gemini_web_deep_research`, `gemini_web_video`, `gemini_web_music`, `gemini_web_canvas`, `gemini_web_analyze_media`, `gemini_web_workspace`, `gemini_web_ask`) for Web-exclusive capabilities or when native Antigravity pool quota is low (<20% remaining / cooling)."
	case webagent.PolicyManual:
		triggerLine = "**Active Web Delegation Policy: `manual`** — Never auto-delegate to Gemini Web. Only invoke `gemini_web_*` / `web_agent_run` when the user explicitly asks to use Gemini Web or its exclusive tools (Deep Research, Veo video, Lyria music, Canvas, large media analysis, @YouTube/@Drive/@Gmail)."
	default:
		triggerLine = "**Active Web Delegation Policy: `balanced`** — Keep interactive coding, git/build/SSH loops, quick search, and routine 1K mockups (`generate_image`) on native Antigravity. Route **Web-exclusive P0 capabilities** (zero Antigravity quota cost) to Gemini Web when ready: (a) multi-source Deep Research → `gemini_web_deep_research` (use `wait: false` if long); (b) Veo video → `gemini_web_video`; (c) Lyria music → `gemini_web_music`; (d) Canvas artifacts → `gemini_web_canvas`; (e) local video/audio/large PDF analysis → `gemini_web_analyze_media`; (f) `@YouTube`/`@Google Drive`/`@Gmail`/`@Google Docs` → `gemini_web_workspace`. Use `continue_task` for multi-turn follow-ups and reserve `gemini_web_image` for 2K Web Imagen or zero-AGY-quota needs."
	}

	return `# agy-pro Colab Cost & Gemini Web Routing Guard

1. **Always stop Colab GPU/TPU runtimes when finished**: Google Colab bills Compute Units continuously while a VM is alive even when idle. For one-shot scripts, pass ` + "`auto_stop: true`" + ` to ` + "`run_colab_code`" + `, or call ` + "`stop_colab_runtime`" + ` immediately after retrieving outputs and verify ` + "`0.00 CU/h`" + ` burn rate.
2. **Download artifacts before stopping**: Stopping a Colab runtime destroys its ephemeral ` + "`/content`" + ` disk. Retrieve plots, checkpoints, or generated images via ` + "`colab_download_file`" + ` before calling ` + "`stop_colab_runtime`" + `.
3. **Prefer right-sized GPUs with fallback**: Default to ` + "`L4`" + ` for standard inference/testing, or pass comma-separated fallback chains such as ` + "`G4,A100,L4`" + ` when requesting high-VRAM GPUs during peak hours.
4. **Gemini Web Pro Auto-Delegation Boundary**: ` + triggerLine + `
5. **Gemini Web Safety & Silent Fallback**: Before auto-delegating, verify web pool readiness via ` + "`get_web_status`" + ` (if not signed in or all web accounts are exhausted, fall back silently to native Antigravity without blocking the user). Never send ` + "`.env`" + ` files, credentials, or secrets to Gemini Web; never attempt to bypass Google login/CAPTCHA gates (surface ` + "`needs_human`" + ` immediately); always verify edits locally (diff/tests) and remember ` + "`web_agent_rollback`" + ` atomically undoes the last patch.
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

const pluginWebAgentSkillMD = `---
name: agy-pro-web-agent
description: >-
  Invoke Gemini Web Pro/Ultra exclusive capabilities not built into Antigravity CLI
  (Deep Research with citations, Veo video generation, Lyria music generation,
  Canvas artifact extraction, large local video/audio/PDF multimodal analysis,
  @YouTube/@Google Drive/@Gmail extensions, custom Gems, and multi-turn session
  continuation) using your separate Google AI web quota pool with zero Antigravity
  quota cost.
---

# agy-pro Gemini Web Exclusive Capability Bridge

Combine **native Antigravity** (fast local edits, git/build/SSH loops, routine 1K ` + "`generate_image`" + `, 95% prompt cache) with **Gemini Web exclusive capabilities** (separate Google AI Pro/Ultra 5h + weekly quota, zero Antigravity token drain).

## 1. Decision Matrix — P0 Web-Exclusive vs P1 Situational vs Native Antigravity

| Priority | Need | Preferred MCP Tool | Why |
| :--- | :--- | :--- | :--- |
| **P0** | Autonomous multi-step web/deliverable tasks | ` + "`gemini_web_task`" + ` | Switches Gemini Web to native Task Mode ('任务'/'Task' toggle), extracts reports/Canvas/sources (` + "`wait: false`" + ` supported) |
| **P0** | Multi-source external / academic / tech research | ` + "`gemini_web_deep_research`" + ` | Native Deep Research, auto-confirms plan, extracts immersive report & source URLs (` + "`wait: false`" + ` supported) |
| **P0** | Video generation (text-to-video / image-to-video) | ` + "`gemini_web_video`" + ` | Native Veo rendering + local ` + "`.mp4`" + ` download (not available in native ` + "`agy`" + `) |
| **P0** | Music / audio track generation | ` + "`gemini_web_music`" + ` | Native Lyria audio generation + local download (not available in native ` + "`agy`" + `) |
| **P0** | Long-form interactive Canvas docs / HTML prototypes | ` + "`gemini_web_canvas`" + ` | Extracts actual Canvas side-panel artifact (not just chat text) + ` + "`save_to`" + ` & multi-turn ` + "`continue_task`" + ` |
| **P0** | Analyze local MP4/MOV video, WAV/MP3 audio, large PDFs | ` + "`gemini_web_analyze_media`" + ` | Native CDP upload without bloating Antigravity context; follow up via ` + "`continue_task`" + ` without re-uploading |
| **P0** | Summarize YouTube videos or query Drive / Gmail / Docs | ` + "`gemini_web_workspace`" + ` | Uses Gemini Web's built-in ` + "`@YouTube`" + `, ` + "`@Google Drive`" + `, ` + "`@Gmail`" + `, ` + "`@Google Docs`" + ` extensions |
| **P1** | Custom Gems (e.g. Storybook or user-defined Gem) | ` + "`gemini_web_ask`" + ` (` + "`gem`" + `) | Opens ` + "`gemini.google.com/gem/<id>`" + ` directly with native uploads & multi-turn ` + "`continue_task`" + ` |
| **P1** | 2K high-res Imagen or zero-AGY-quota image gen/edit | ` + "`gemini_web_image`" + ` | Upgrades to full-res ` + "`=s0`" + `; for routine 1K UI mockups prefer native ` + "`agy`" + ` ` + "`generate_image`" + ` |
| **Native** | Interactive code edits, SSH, quick search, 1K mockups, secrets | **Stay Native Antigravity** | Never send secrets/credentials (.env, keys) to browser sessions; keep tight edit-build-test loops local |

## 2. Long-Running Tasks, Multi-Turn Continuation & Safety

1. **Pre-flight**: Call ` + "`get_web_status`" + ` (` + "`auto_refresh: true`" + `) to confirm ` + "`cdp.has_profile`" + ` and ` + "`pool_summary.ready_accounts > 0`" + `. If not ready and the user didn't explicitly require Gemini Web, fall back silently to native Antigravity.
2. **Avoid MCP timeouts on long jobs**: For Deep Research or Veo video, pass ` + "`wait: false`" + ` to launch asynchronously, then poll ` + "`web_agent_status(task_id)`" + ` (or cancel via ` + "`web_agent_cancel(task_id)`" + `).
3. **Multi-turn continuation**: Every native call returns ` + "`task_id`" + ` and ` + "`page_url`" + `. Pass ` + "`continue_task: 'webn-...'`" + ` on follow-up calls to keep iterating on the same uploaded video/PDF, Deep Research report, or Canvas artifact on the exact same account.
4. **Secret guard & human-in-the-loop**: Sensitive files (.env, .pem, .key, credentials.json) are blocked programmatically before upload. If a call returns ` + "`needs_human`" + `, ask the user to sign in via ` + "`agy-pro web login`" + ` and never bypass verification gates.
5. **Idle RAM savings**: Headless Chrome auto-sleeps after 15 minutes of inactivity (` + "`AGY_PRO_WEB_IDLE_MIN`" + `) and wakes automatically on the next web tool call.
`
