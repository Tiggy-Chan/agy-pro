package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginInstallInspectUninstall(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "agy-pro")
	skillsDir := filepath.Join(base, "skills")
	res, err := Install(InstallOptions{
		Dir:         dir,
		SkillsDir:   skillsDir,
		BinaryPath:  "/usr/local/bin/agy-pro",
		WithSidecar: true,
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if res.Dir != dir || !res.HasGuard || !res.HasHook || !res.HasNextSkill {
		t.Fatalf("unexpected InstallResult: %+v", res)
	}

	// Verify plugin.json schema fields
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		t.Fatalf("read plugin.json: %v", err)
	}
	var mf map[string]any
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal plugin.json: %v", err)
	}
	if mf["name"] != "agy-pro" || mf["logo"] != "assets/logo.svg" {
		t.Fatalf("unexpected plugin.json: %+v", mf)
	}

	// Verify mcp_config.json and hooks.json point at our Go binary and expose eager high-frequency web tools.
	mcRaw, err := os.ReadFile(filepath.Join(dir, "mcp_config.json"))
	if err != nil || !strings.Contains(string(mcRaw), "/usr/local/bin/agy-pro") {
		t.Fatalf("unexpected mcp_config.json: %s err=%v", string(mcRaw), err)
	}
	for _, eagerTool := range []string{"gemini_web_ask", "gemini_web_analyze_media", "gemini_web_deep_research", "gemini_web_task", "gemini_web_canvas", "gemini_web_workspace", "gemini_web_video"} {
		if !strings.Contains(string(mcRaw), eagerTool) {
			t.Fatalf("expected eager tool %q in mcp_config.json: %s", eagerTool, string(mcRaw))
		}
	}
	hkRaw, err := os.ReadFile(filepath.Join(dir, "hooks.json"))
	if err != nil || !strings.Contains(string(hkRaw), "PreInvocation") || !strings.Contains(string(hkRaw), "_hook") {
		t.Fatalf("unexpected hooks.json: %s err=%v", string(hkRaw), err)
	}
	nextRaw, err := os.ReadFile(filepath.Join(skillsDir, "next", "SKILL.md"))
	if err != nil || !strings.Contains(string(nextRaw), ManagedSkillMarker) || !strings.Contains(string(nextRaw), "disable-model-invocation: true") {
		t.Fatalf("unexpected managed next SKILL.md: %s err=%v", string(nextRaw), err)
	}

	// Verify skill, rule, logo, hook, and sidecar exist
	for _, rel := range []string{
		"assets/logo.svg",
		"hooks.json",
		"rules/AGENTS.md",
		"skills/agy-pro-colab/SKILL.md",
		"skills/web-research/SKILL.md",
		"skills/web-offload/SKILL.md",
		"skills/web-media/SKILL.md",
		"sidecars/colab-guard/sidecar.json",
	} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected plugin file %s: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "agy-pro-web-agent")); !os.IsNotExist(err) {
		t.Fatalf("expected legacy agy-pro-web-agent skill dir cleaned up on install")
	}

	st := InspectStatusInDirs(dir, skillsDir)
	if !st.Installed || !st.HasSidecar || !st.HasHook || !st.HasNextSkill || st.BinaryPath != "/usr/local/bin/agy-pro" {
		t.Fatalf("unexpected InspectStatus: %+v", st)
	}

	// EnsureSlashHookInDirs must NOT clobber existing plugin.json, mcp_config.json, or bundled skills
	if err := EnsureSlashHookInDirs(dir, skillsDir, "/opt/bin/agy-pro"); err != nil {
		t.Fatalf("EnsureSlashHookInDirs failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "agy-pro-colab", "SKILL.md")); err != nil {
		t.Fatalf("EnsureSlashHookInDirs clobbered existing plugin skill: %v", err)
	}
	if hk2, err := os.ReadFile(filepath.Join(dir, "hooks.json")); err != nil || !strings.Contains(string(hk2), "/opt/bin/agy-pro") {
		t.Fatalf("EnsureSlashHookInDirs did not refresh hooks.json binary path: %s err=%v", string(hk2), err)
	}

	// User-authored next skill without ManagedSkillMarker must NEVER be overwritten or deleted
	customSkills := filepath.Join(base, "custom-skills")
	customNext := filepath.Join(customSkills, "next", "SKILL.md")
	_ = os.MkdirAll(filepath.Dir(customNext), 0o755)
	_ = os.WriteFile(customNext, []byte("---\nname: next\ndescription: user custom\n---\ncustom body\n"), 0o644)
	if err := EnsureSlashHookInDirs(dir, customSkills, "/opt/bin/agy-pro"); err != nil {
		t.Fatalf("EnsureSlashHookInDirs custom skills failed: %v", err)
	}
	if gotCustom, _ := os.ReadFile(customNext); !strings.Contains(string(gotCustom), "custom body") {
		t.Fatalf("user-authored next skill was overwritten: %s", string(gotCustom))
	}

	// Re-install with --no-sidecar removes stale sidecar
	if _, err := Install(InstallOptions{Dir: dir, SkillsDir: skillsDir, BinaryPath: "/usr/local/bin/agy-pro", WithSidecar: false}); err != nil {
		t.Fatalf("re-install --no-sidecar failed: %v", err)
	}
	if InspectStatusInDirs(dir, skillsDir).HasSidecar {
		t.Fatalf("expected --no-sidecar to remove stale sidecar")
	}

	// Uninstall must refuse to delete a directory whose plugin.json belongs to another plugin
	otherDir := filepath.Join(t.TempDir(), "other-plugin")
	_ = os.MkdirAll(otherDir, 0o755)
	_ = os.WriteFile(filepath.Join(otherDir, "plugin.json"), []byte(`{"name":"other-plugin"}`), 0o644)
	if err := Uninstall(otherDir); err == nil {
		t.Fatalf("expected Uninstall to refuse foreign plugin.json")
	}
	if _, err := os.Stat(filepath.Join(otherDir, "plugin.json")); err != nil {
		t.Fatalf("foreign plugin.json was deleted!")
	}

	if err := UninstallInDirs(dir, skillsDir); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if InspectStatusInDirs(dir, skillsDir).Installed {
		t.Fatalf("expected plugin uninstalled")
	}
	if _, err := os.Stat(filepath.Join(skillsDir, "next", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("expected managed next skill removed on uninstall")
	}
}

func TestPluginWebDelegationPolicyRulesAndSync(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agy-pro")
	res, err := Install(InstallOptions{
		Dir:        dir,
		BinaryPath: "/usr/local/bin/agy-pro",
		WebPolicy:  "balanced",
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if res.WebPolicy != "balanced" || InspectStatus(dir).WebPolicy != "balanced" {
		t.Fatalf("expected balanced web policy, got res=%q st=%q", res.WebPolicy, InspectStatus(dir).WebPolicy)
	}
	for _, tc := range []struct {
		rel string
		kws []string
	}{
		{"skills/web-research/SKILL.md", []string{"gemini_web_deep_research", "gemini_web_task", "continue_task"}},
		{"skills/web-offload/SKILL.md", []string{"gemini_web_ask", "gemini_web_canvas", "agy-pro web ask --raw"}},
		{"skills/web-media/SKILL.md", []string{"gemini_web_analyze_media", "gemini_web_video", "gemini_web_music", "gemini_web_workspace"}},
	} {
		skillRaw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(tc.rel)))
		if err != nil {
			t.Fatalf("read %s: %v", tc.rel, err)
		}
		for _, kw := range tc.kws {
			if !strings.Contains(string(skillRaw), kw) {
				t.Fatalf("expected %q in %s", kw, tc.rel)
			}
		}
	}

	for _, pol := range []string{"aggressive", "quota-guard", "manual", "balanced"} {
		synced, err := SyncWebPolicyRule(dir, pol)
		if err != nil || !synced {
			t.Fatalf("SyncWebPolicyRule(%s): synced=%v err=%v", pol, synced, err)
		}
		if got := InspectStatus(dir).WebPolicy; got != pol {
			t.Fatalf("expected InspectStatus WebPolicy=%q, got %q", pol, got)
		}
	}
}
