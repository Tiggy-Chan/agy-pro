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
		triggerLine = "**Active Web Delegation Policy: `aggressive`** — Maximize Gemini Pro web subscription usage. Proactively offload heavy repo reconnaissance, multi-file analysis, unit tests, docs, code reviews, and self-contained feature work via `agy-pro-web-agent` (`web_agent_run`, preferring `wait: false` background tasks for multi-step work). Keep only trivial 1–2 file quick edits, tightly coupled architecture refactors requiring XHigh reasoning, and secret-bearing operations on native Antigravity."
	case webagent.PolicyQuotaGuard:
		triggerLine = "**Active Web Delegation Policy: `quota-guard`** — Default to native Antigravity for normal work. Activate `agy-pro-web-agent` (`web_agent_run`) only when the user explicitly requests Gemini Web OR when native Antigravity pool quota is low (<20% remaining / cooling across accounts)."
	case webagent.PolicyManual:
		triggerLine = "**Active Web Delegation Policy: `manual`** — Never auto-delegate to Gemini Web. Only invoke `web_agent_run` when the user explicitly asks to use Gemini Web / web quota."
	default:
		triggerLine = "**Active Web Delegation Policy: `balanced`** — Proactively offload high-token, well-bounded tasks to Gemini Web Pro via `agy-pro-web-agent` (`web_agent_run`) when the web pool is signed in and ready: (a) broad read-only codebase exploration, log/doc summarization, or code review (`read_only: true`); (b) standalone unit-test or documentation generation; (c) whenever native Antigravity quota is low (<20% remaining or cooling) or the user asks to save Antigravity quota. Keep small 1–2 file edits, quick Q&A, tightly coupled refactors needing XHigh reasoning, and secret-bearing work on native Antigravity."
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
  Route high-token coding, codebase exploration, review, test writing, and
  documentation tasks to Gemini Web Pro (consuming your Google AI Pro web
  subscription pool) and monitor real-time 5h/weekly web quotas via agy-pro MCP
  tools. Use when offloading heavy read-only exploration, standalone tests/docs/reviews,
  when Antigravity native quota is low, or when the user asks to use Gemini Web,
  check web quota, switch delegation policy, or roll back a web-agent patch.
---

# agy-pro Gemini Web Pro Routing & Subagent Playbook

Use this playbook to combine **native Antigravity** (fast parallel tools, XHigh reasoning, tight IDE feedback) with your **Gemini Web Pro multi-account pool** (separate 5h + weekly compute allowance, zero Antigravity token drain).

## 1. Decision Matrix — When to Delegate vs Keep Native

| Task Type | Route To | Recommended Options |
| :--- | :--- | :--- |
| Broad repo reconnaissance, architecture summary, large log/doc reading | **Gemini Web Pro** | ` + "`read_only: true`" + `, ` + "`model: \"pro\"`" + ` |
| Standalone code review, bug/security audit, diff summary | **Gemini Web Pro** | ` + "`read_only: true`" + `, ` + "`model: \"thinking\"`" + ` or ` + "`\"pro\"`" + ` |
| Self-contained unit tests, README/docs, boilerplate or isolated module edits | **Gemini Web Pro** | ` + "`wait: false`" + ` (background) or ` + "`wait: true`" + `, then verify locally |
| Native Antigravity pool low (` + "`<20%`" + ` / cooling) on medium-to-large tasks | **Gemini Web Pro** | ` + "`mode: \"auto\"`" + ` (auto-picks highest-quota web Pro account) |
| Small 1–2 file quick edits, simple Q&A, one-liner commands | **Stay Native** | Native tools finish in <2s; web round-trip adds overhead |
| Tightly coupled multi-module refactors needing XHigh reasoning or Swarm/MCP chaining | **Stay Native** | Native Antigravity preserves full thought signatures & auto-compact |
| Tasks touching ` + "`.env`" + `, credentials, API keys, private keys, or unredacted secrets | **Stay Native** | Never send secrets through browser web sessions |

## 2. Pre-Flight Check & Graceful Fallback

1. Call ` + "`get_web_status`" + ` (with ` + "`auto_refresh: true`" + `) to inspect:
   - ` + "`cdp.has_profile`" + ` / ` + "`cdp.connected`" + ` (after one-time ` + "`agy-pro web login`" + `, headless Chrome runs silently with zero window popup).
   - ` + "`pool_summary.ready_accounts`" + ` and per-account 5h / weekly remaining %.
2. **Silent fallback on auto-delegation**: If the user did *not* explicitly ask for Gemini Web and the web pool is not signed in or has ` + "`ready_accounts == 0`" + `, silently perform the task on native Antigravity instead of blocking or nagging.
3. If the user *explicitly* asked for Gemini Web and is not signed in, call ` + "`web_browser_login`" + ` (or ` + "`add_account: true`" + ` to add extra Gemini Pro accounts).

## 3. Delegation & Verification SOP

1. **Write a crisp, bounded brief** for ` + "`web_agent_run`" + `:
   - Specify exact ` + "`workspace`" + `, scope (target files/dirs), constraints, and required checks.
   - Leave ` + "`account`" + ` empty so ` + "`agy-pro`" + ` automatically selects the best available Pro account and fails over automatically if a web rate-limit banner appears.
   - Use ` + "`mode: \"auto\"`" + ` (zero-dependency Tool-Bridge works immediately on standard ` + "`gemini.google.com/app`" + ` with no ` + "`cloudflared`" + `; upgrades automatically to Streamable HTTP DevMode if ` + "`agy-pro web serve -d`" + ` is running).
   - For heavy tasks where you have other work to do, pass ` + "`wait: false`" + ` and check completion later via ` + "`web_agent_status`" + `.
2. **Always verify writes locally**:
   - After any write task completes, inspect ` + "`git diff`" + ` and run targeted build/tests natively before reporting success.
   - If the web agent produced an undesirable edit, call ` + "`web_agent_rollback`" + ` to atomically revert the last ` + "`safe_patch`" + ` snapshot.
3. **Human-in-the-loop**:
   - If ` + "`status == \"needs_human\"`" + `, inform the user clearly (sign-in/CAPTCHA required in Chrome) and stop—never attempt to bypass authentication or verification gates.
4. **Policy tuning**:
   - Users can adjust automatic delegation aggressiveness anytime via ` + "`web_set_account`" + ` (` + "`policy`" + `: ` + "`balanced`" + ` | ` + "`aggressive`" + ` | ` + "`quota-guard`" + ` | ` + "`manual`" + `) or ` + "`agy-pro web policy <mode>`" + `.
`
