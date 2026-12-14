package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tiggy-Chan/agy-pro/internal/desktop"
	"github.com/Tiggy-Chan/agy-pro/internal/seamless"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func TestMCPInitializeResourcesToolsAndSwitch(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("AGY_PRO_CTRL_URL", "")
	t.Setenv("AGY_PRO_SEAMLESS_ACTIVE_PROXY", "")

	v := vault.New(filepath.Join(tmp, "pool"))
	for _, em := range []string{"alice@example.com", "bob@example.com"} {
		tok := filepath.Join(tmp, em+".tok")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token":          map[string]any{"access_token": "a-" + em, "refresh_token": "r-" + em, "expiry": "2030-01-01T00:00:00Z"},
		})
		_ = os.WriteFile(tok, raw, 0o600)
		if _, err := v.ImportTokenFile(tok); err != nil {
			t.Fatalf("import %s: %v", em, err)
		}
	}

	srv := New(v, "/usr/bin/true")
	var reqs []string
	addReq := func(id int, method string, params any) {
		m := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
		if params != nil {
			m["params"] = params
		}
		b, _ := json.Marshal(m)
		reqs = append(reqs, string(b))
	}
	addReq(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	addReq(2, "resources/list", nil)
	addReq(3, "resources/read", map[string]any{"uri": AppResourceURI})
	addReq(4, "tools/list", nil)
	addReq(5, "tools/call", map[string]any{"name": "open_dashboard", "arguments": map[string]any{}})
	addReq(6, "tools/call", map[string]any{"name": "switch_account", "arguments": map[string]any{"account": "bob"}})
	addReq(7, "tools/call", map[string]any{"name": "get_pool_status", "arguments": map[string]any{"mask": true}})
	addReq(8, "tools/call", map[string]any{"name": "get_token_usage", "arguments": map[string]any{"range": "month", "source": "all"}})
	addReq(9, "tools/call", map[string]any{"name": "set_strategy", "arguments": map[string]any{"strategy": "balanced"}})
	addReq(10, "tools/call", map[string]any{"name": "search_sessions", "arguments": map[string]any{"query": "", "surface": "all", "limit": 10}})

	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}

	byID := map[int]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON response %q: %v", line, err)
		}
		id := int(m["id"].(float64))
		byID[id] = m
	}

	// 1. initialize advertises MCP Apps UI extension
	initRaw, _ := json.Marshal(byID[1]["result"])
	if !strings.Contains(string(initRaw), "io.modelcontextprotocol/ui") {
		t.Fatalf("initialize missing MCP Apps extension: %s", string(initRaw))
	}
	// 3. resources/read returns embedded HTML with ui/initialize handshake and Web AI 5th tab
	resRaw, _ := json.Marshal(byID[3]["result"])
	if !strings.Contains(string(resRaw), "text/html;profile=mcp-app") || !strings.Contains(string(resRaw), "ui/initialize") || !strings.Contains(string(resRaw), "tab-web") {
		t.Fatalf("resources/read missing MCP App HTML or Web AI tab: %s", string(resRaw)[:300])
	}
	// 4. tools/list advertises com.google.antigravity/ui entrypoints and Web AI delegation tools
	toolsRaw, _ := json.Marshal(byID[4]["result"])
	if !strings.Contains(string(toolsRaw), "com.google.antigravity/ui") || !strings.Contains(string(toolsRaw), "web_agent_run") || !strings.Contains(string(toolsRaw), "get_web_quota") {
		t.Fatalf("tools/list missing Antigravity UI or Web AI tools: %s", string(toolsRaw))
	}
	for _, wantTool := range []string{"gemini_web_task", "gemini_web_deep_research", "gemini_web_video", "gemini_web_music", "gemini_web_canvas", "gemini_web_workspace", "gemini_web_analyze_media"} {
		if !strings.Contains(string(toolsRaw), wantTool) {
			t.Fatalf("tools/list missing expected Gemini Web tool %q", wantTool)
		}
	}
	// 5. open_dashboard returns pool + colab + usage + web structured content
	dashRaw, _ := json.Marshal(byID[5]["result"])
	if !strings.Contains(string(dashRaw), `"pool"`) || !strings.Contains(string(dashRaw), `"colab"`) || !strings.Contains(string(dashRaw), `"usage"`) || !strings.Contains(string(dashRaw), `"web"`) {
		t.Fatalf("open_dashboard missing structured sections: %s", string(dashRaw))
	}
	// 6. switch_account updates vault active to bob@example.com
	if got := v.LoadState().Active; got != "bob@example.com" {
		t.Fatalf("expected active account bob@example.com after switch_account, got %q", got)
	}
	// 7. get_pool_status with mask=true hides raw email, never leaks tokens, and exposes dual_pool + strategy
	poolRaw, _ := json.Marshal(byID[7]["result"])
	if strings.Contains(string(poolRaw), "bob@example.com") || strings.Contains(string(poolRaw), "a-bob") {
		t.Fatalf("get_pool_status leaked unmasked email or token: %s", string(poolRaw))
	}
	if !strings.Contains(string(poolRaw), `"dual_pool"`) || !strings.Contains(string(poolRaw), `"claude_available"`) {
		t.Fatalf("get_pool_status missing dual_pool breakdown: %s", string(poolRaw))
	}
	// 8. get_token_usage returns est_cost_usd cleanly
	usageRaw, _ := json.Marshal(byID[8]["result"])
	if byID[8]["error"] != nil || !strings.Contains(string(usageRaw), `"est_cost_usd"`) {
		t.Fatalf("get_token_usage missing est_cost_usd or failed: %v %s", byID[8]["error"], string(usageRaw))
	}
	// 9. set_strategy updates vault strategy to balanced
	if byID[9]["error"] != nil || v.LoadState().Strategy != vault.StrategyBalanced {
		t.Fatalf("set_strategy failed: err=%v strategy=%q", byID[9]["error"], v.LoadState().Strategy)
	}
	// 10. search_sessions succeeds cleanly
	if byID[10]["error"] != nil {
		t.Fatalf("search_sessions returned error: %v", byID[10]["error"])
	}

	// 9. Explicit id:null must return JSON-RPC -32600; unknown tool must return -32602
	var errOut bytes.Buffer
	errReqs := `{"jsonrpc":"2.0","id":null,"method":"ping"}` + "\n" +
		`{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"does_not_exist"}}` + "\n"
	if err := srv.ServeStdio(context.Background(), strings.NewReader(errReqs), &errOut); err != nil {
		t.Fatalf("ServeStdio err check: %v", err)
	}
	if !strings.Contains(errOut.String(), "-32600") || !strings.Contains(errOut.String(), "-32602") {
		t.Fatalf("expected -32600 for id:null and -32602 for unknown tool, got: %s", errOut.String())
	}
}

func TestMCPLiveDesktopLockAndUnpin(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("AGY_PRO_CTRL_URL", "")
	t.Setenv("AGY_PRO_SEAMLESS_ACTIVE_PROXY", "")
	t.Setenv(vault.CtrlURLEnvKey, "")
	t.Setenv(vault.CtrlTokenEnvKey, "")

	v := vault.New(filepath.Join(tmp, "pool"))
	for _, em := range []string{"alice@example.com", "bob@example.com"} {
		tok := filepath.Join(tmp, em+".tok")
		raw, _ := json.Marshal(map[string]any{
			"id_token_email": em,
			"token":          map[string]any{"access_token": "a-" + em, "refresh_token": "r-" + em, "expiry": "2030-01-01T00:00:00Z"},
		})
		_ = os.WriteFile(tok, raw, 0o600)
		_, _ = v.ImportTokenFile(tok)
	}

	prov := seamless.NewVaultTokenProvider(v, "/usr/bin/true", "alice@example.com", 2, true, nil)
	cs, err := desktop.StartControlServer(v.StateDir, prov, desktop.LiveState{
		PID:         os.Getpid(),
		ActiveEmail: "alice@example.com",
	})
	if err != nil {
		t.Fatalf("StartControlServer: %v", err)
	}
	defer cs.Close()

	srv := New(v, "/usr/bin/true")
	// 1. Lock & switch to bob via MCP switch_account
	res := srv.toolSwitchAccount(context.Background(), json.RawMessage(`{"account":"bob"}`))
	if res.IsError {
		t.Fatalf("switch_account failed: %+v", res)
	}
	_, snap := srv.collectPoolSnapshot(context.Background(), false, false)
	if snap["locked"] != true || snap["pinned_email"] != "bob@example.com" {
		t.Fatalf("expected locked bob@example.com in pool snapshot, got locked=%v pinned=%v", snap["locked"], snap["pinned_email"])
	}

	// 2. Unlock via MCP switch_account {unpin:true}
	unp := srv.toolSwitchAccount(context.Background(), json.RawMessage(`{"unpin":true}`))
	if unp.IsError {
		t.Fatalf("switch_account unpin failed: %+v", unp)
	}
	_, snap2 := srv.collectPoolSnapshot(context.Background(), false, false)
	if snap2["locked"] != false || snap2["pinned_email"] != "" {
		t.Fatalf("expected unlocked after unpin, got locked=%v pinned=%v", snap2["locked"], snap2["pinned_email"])
	}
}

// TestMCPToolSchemasValidForGemini guards against Gemini FunctionDeclaration 400 INVALID_ARGUMENT
// regressions (such as empty strings inside enum arrays or required fields missing from properties).
func TestMCPToolSchemasValidForGemini(t *testing.T) {
	defs := toolDefinitions()
	if len(defs) == 0 {
		t.Fatal("toolDefinitions returned empty slice")
	}
	var walkSchema func(toolName, path string, node map[string]any)
	walkSchema = func(toolName, path string, node map[string]any) {
		if rawEnum, hasEnum := node["enum"]; hasEnum {
			var items []string
			switch ev := rawEnum.(type) {
			case []string:
				items = ev
			case []any:
				for _, x := range ev {
					s, ok := x.(string)
					if !ok {
						t.Errorf("tool %s (%s): non-string enum entry %T", toolName, path, x)
						continue
					}
					items = append(items, s)
				}
			default:
				t.Errorf("tool %s (%s): unexpected enum type %T", toolName, path, rawEnum)
			}
			if len(items) == 0 {
				t.Errorf("tool %s (%s): enum must not be empty", toolName, path)
			}
			seen := map[string]bool{}
			for i, val := range items {
				if strings.TrimSpace(val) == "" {
					t.Errorf("tool %s (%s): enum[%d] cannot be empty string", toolName, path, i)
				}
				if seen[val] {
					t.Errorf("tool %s (%s): duplicate enum value %q", toolName, path, val)
				}
				seen[val] = true
			}
		}

		props, _ := node["properties"].(map[string]any)
		if rawReq, hasReq := node["required"]; hasReq {
			var reqs []string
			switch rv := rawReq.(type) {
			case []string:
				reqs = rv
			case []any:
				for _, x := range rv {
					if s, ok := x.(string); ok {
						reqs = append(reqs, s)
					}
				}
			}
			for _, field := range reqs {
				if _, ok := props[field]; !ok {
					t.Errorf("tool %s (%s): required field %q missing from properties", toolName, path, field)
				}
			}
		}
		for k, v := range props {
			if child, ok := v.(map[string]any); ok {
				walkSchema(toolName, path+"."+k, child)
			}
		}
		if itemsNode, ok := node["items"].(map[string]any); ok {
			walkSchema(toolName, path+"[]", itemsNode)
		}
	}

	seenTools := map[string]bool{}
	for _, td := range defs {
		name, _ := td["name"].(string)
		if name == "" {
			t.Errorf("tool definition missing name: %+v", td)
			continue
		}
		if seenTools[name] {
			t.Errorf("duplicate tool name %q", name)
		}
		seenTools[name] = true
		schema, ok := td["inputSchema"].(map[string]any)
		if !ok {
			t.Errorf("tool %s missing inputSchema object", name)
			continue
		}
		walkSchema(name, "inputSchema", schema)
	}
}
