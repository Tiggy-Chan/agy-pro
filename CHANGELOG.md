# Changelog

All notable changes to **agy-pro** are documented in this file.
During GitHub Releases, `.github/workflows/release.yml` automatically extracts the matching `## [vX.Y.Z]` section from this file (or falls back to Conventional Commit history if no manual section is written).

## [Unreleased]

## [v0.1.12] - 2026-12-14

### ✨ New Features

- **Pure-Go Direct HTTP Fast Path for Gemini Web (`internal/webagent`)**:
  - Automatically extracts and caches session cookies (`0600`) from the isolated Chrome profile via CDP `Network.getAllCookies` (`internal/webagent/session_cookies.go`).
  - Sub-second structured multi-account quota sweep via direct RPC (`source: "direct_rpc"`) with automatic CDP `/usage` fallback (`internal/webagent/rpc_quota.go`).
  - Fast direct `StreamGenerate` chat, resumable file upload, and multi-turn `--continue` without launching browser tabs, controlled via `AGY_PRO_WEB_ENGINE=auto|direct|cdp` (`internal/webagent/direct_client.go`).
- **Strict Flagship Model Lock & Anti-Downgrade Guard**:
  - Dynamically parses each account's smartest unlocked model ID and low-tier fast model IDs from Gemini Web bootstrap metadata; defaults all requests to the flagship model (e.g. `4 Neon` / `4 Carbon`) instead of letting Google default to `4 Hydrogen`.
  - Verifies protocol-level served model ID/name (`inner[39]` / `inner[42]`) and post-reply CDP DOM state, rejecting silent congestion downgrades and auto-failing over across ready Pro/Ultra accounts.
  - Fixes CDP mode switcher to skip Ultra upsell popups on Pro accounts and prefer High thinking level.
- **Higher Active Web Invocation Rate (Intent Skills + PreInvocation Router + Eager MCP)**:
  - Split the legacy umbrella `agy-pro-web-agent` skill into 3 focused, bilingual intent-driven skills bundled inside the single binary: `web-research`, `web-offload`, and `web-media` (automatically cleaning up the legacy directory on `agy-pro plugin install`).
  - Upgraded `agy-pro _hook` (`PreInvocation`) with a `<2ms` zero-network smart web router (`internal/slash/web_router.go`) that nudges matching P0/P1 prompts and low-quota turns without invalidating historical KV cache.
  - Promoted 7 high-frequency Gemini Web MCP tools to eager loading and added `TestMCPToolSchemasValidForGemini` to prevent empty/duplicate `enum` 400 errors.
- **Script-Friendly Parallel CLI & Multi-Account Spread**:
  - Added `--raw` / `-q`, `--stdin` / `-`, and `--allow-downgrade` flags to `agy-pro web ask` for clean shell/Python pipelines.
  - Added cross-process round-robin dispatch (`PickAccountForDispatch`) under `balanced` strategy so concurrent `agy-pro web ask` jobs spread evenly across all ready Pro/Ultra accounts.

### 🐛 Bug Fixes

- **Seamless Proxy Stability (`internal/seamless`)**:
  - Non-inference metadata/telemetry RPCs (e.g. `writeTrajectoryAcls`, `recordTrajectoryAnalytics`, `fetchConfig`) returning transient HTTP `429` are now passed through cleanly instead of falsely triggering healthy-account failover and 30m cooldowns.
  - Failed or timed-out OAuth refreshes no longer set the 15s success throttle window, preventing cascading `401 UNAUTHENTICATED` errors on immediate retry, and failover skips candidates with expired tokens.
- **MCP Schema 400 Fix (`internal/mcpserver`)**:
  - Removed empty `""` enum values across `web_agent_run` and `gemini_web_*` tool definitions so eager loading passes strict Gemini `FunctionDeclaration` validation.
- **Hardened CDP Engine**:
  - Added anti-automation launch flags, orphan tab cleanup, 10s prompt submission verification with retry, Task Mode hydration retries, and localized server fallback refusal detection with automatic failover.
