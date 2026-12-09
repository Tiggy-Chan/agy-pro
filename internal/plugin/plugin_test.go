package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginInstallInspectUninstall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agy-pro")
	res, err := Install(InstallOptions{
		Dir:         dir,
		BinaryPath:  "/usr/local/bin/agy-pro",
		WithSidecar: true,
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if res.Dir != dir || !res.HasGuard {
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

	// Verify mcp_config.json points at our Go binary
	mcRaw, err := os.ReadFile(filepath.Join(dir, "mcp_config.json"))
	if err != nil || !strings.Contains(string(mcRaw), "/usr/local/bin/agy-pro") {
		t.Fatalf("unexpected mcp_config.json: %s err=%v", string(mcRaw), err)
	}

	// Verify skill, rule, logo, and sidecar exist
	for _, rel := range []string{
		"assets/logo.svg",
		"rules/AGENTS.md",
		"skills/agy-pro-colab/SKILL.md",
		"skills/agy-pro-web-agent/SKILL.md",
		"sidecars/colab-guard/sidecar.json",
	} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected plugin file %s: %v", rel, err)
		}
	}

	st := InspectStatus(dir)
	if !st.Installed || !st.HasSidecar || st.BinaryPath != "/usr/local/bin/agy-pro" {
		t.Fatalf("unexpected InspectStatus: %+v", st)
	}

	// Re-install with --no-sidecar removes stale sidecar
	if _, err := Install(InstallOptions{Dir: dir, BinaryPath: "/usr/local/bin/agy-pro", WithSidecar: false}); err != nil {
		t.Fatalf("re-install --no-sidecar failed: %v", err)
	}
	if InspectStatus(dir).HasSidecar {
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

	if err := Uninstall(dir); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if InspectStatus(dir).Installed {
		t.Fatalf("expected plugin uninstalled")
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
	skillRaw, err := os.ReadFile(filepath.Join(dir, "skills", "agy-pro-web-agent", "SKILL.md"))
	if err != nil || !strings.Contains(string(skillRaw), "Decision Matrix") || !strings.Contains(string(skillRaw), "Stay Native") {
		t.Fatalf("expected decision matrix in agy-pro-web-agent SKILL.md: err=%v", err)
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
