package plugin

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

//go:embed assets/logo.svg
var logoSVG []byte

const PluginName = "agy-pro"

// DefaultPluginDir returns Antigravity's global plugin discovery path (~/.gemini/config/plugins/agy-pro).
func DefaultPluginDir() string {
	return filepath.Join(vault.HomeDir(), ".gemini", "config", "plugins", PluginName)
}

// InstallOptions controls plugin installation into Antigravity Desktop App & CLI.
type InstallOptions struct {
	Dir         string
	BinaryPath  string
	WithSidecar bool
}

// InstallResult summarizes written plugin files.
type InstallResult struct {
	Dir       string
	Version   string
	Binary    string
	Files     []string
	HasGuard  bool
}

// Status reports the installed plugin state on this machine.
type Status struct {
	Installed   bool   `json:"installed"`
	Dir         string `json:"dir"`
	Version     string `json:"version,omitempty"`
	BinaryPath  string `json:"binary_path,omitempty"`
	HasSidecar  bool   `json:"has_sidecar"`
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
		"description": "Pure-Go multi-account pool, Desktop hot-swap control, Google Colab GPU workbench & unified Desktop/CLI token usage analytics.",
		"logo":        "assets/logo.svg",
		"suggestedPrompts": []string{
			"Open the agy-pro dashboard to inspect my account pool, Colab GPUs, and token usage",
			"Run my Python script on a Colab GPU (G4,A100,L4 fallback) and auto-stop when finished",
			"Check if any Google Colab VM is still burning compute units and stop it",
		},
		"author": map[string]string{
			"name": vault.Author,
			"url":  vault.RepoURL,
		},
		"homepage":   vault.RepoURL,
		"repository": vault.RepoURL,
		"keywords":   []string{"colab", "gpu", "quota", "usage", "multi-account"},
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

	files := map[string][]byte{
		"plugin.json":                      append(manifestBytes, '\n'),
		"mcp_config.json":                  append(mcpBytes, '\n'),
		"assets/logo.svg":                  logoSVG,
		"README.md":                        []byte(pluginReadmeMD),
		"rules/AGENTS.md":                  []byte(pluginRuleMD),
		"skills/agy-pro-colab/SKILL.md":    []byte(pluginSkillMD),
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
		"assets/logo.svg",
		"README.md",
		"rules/AGENTS.md",
		"skills/agy-pro-colab/SKILL.md",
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
	return &InstallResult{
		Dir:      dir,
		Version:  vault.Version,
		Binary:   binPath,
		Files:    written,
		HasGuard: opts.WithSidecar,
	}, nil
}

// Uninstall removes an installed agy-pro plugin directory after verifying plugin.json ownership.
func Uninstall(dir string) error {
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
	return os.RemoveAll(cleanDir)
}

// InspectStatus reads metadata from an installed agy-pro plugin directory.
func InspectStatus(dir string) Status {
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
	return st
}

const pluginReadmeMD = `# agy-pro Workbench for Antigravity

Pure-Go, zero-Python Antigravity Plugin + MCP App powered by your local ` + "`agy-pro`" + ` binary:

- **Account Pool & Desktop Hot-Swap**: Monitor Gemini + Claude/GPT 5h/7d quotas across all vault accounts and live hot-swap accounts when Antigravity Desktop is launched via ` + "`agy-pro app`" + `.
- **Google Colab GPU Workbench**: Zero-relogin multi-account CU balances, 90-day FIFO expiry, multi-GPU auto-fallback (` + "`G4,A100,L4`" + `), Jupyter WebSocket code execution, file sync, and one-click stop guard.
- **Unified Token Usage**: Aggregates both Antigravity Desktop (` + "`~/.gemini/antigravity`" + `) and Antigravity CLI (` + "`~/.gemini/antigravity-cli`" + `) token bills across Today / 7d / All.
`

const pluginRuleMD = `# agy-pro Colab Cost Guard

1. **Always stop Colab GPU/TPU runtimes when finished**: Google Colab bills Compute Units continuously while a VM is alive even when idle. For one-shot scripts, pass ` + "`auto_stop: true`" + ` to ` + "`run_colab_code`" + `, or call ` + "`stop_colab_runtime`" + ` immediately after retrieving outputs and verify ` + "`0.00 CU/h`" + ` burn rate.
2. **Download artifacts before stopping**: Stopping a Colab runtime destroys its ephemeral ` + "`/content`" + ` disk. Retrieve plots, checkpoints, or generated images via ` + "`colab_download_file`" + ` before calling ` + "`stop_colab_runtime`" + `.
3. **Prefer right-sized GPUs with fallback**: Default to ` + "`L4`" + ` for standard inference/testing, or pass comma-separated fallback chains such as ` + "`G4,A100,L4`" + ` when requesting high-VRAM GPUs during peak hours.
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
