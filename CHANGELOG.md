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

<details>
<summary>🇨🇳 中文更新说明 (Chinese Release Notes)</summary>

### ✨ 新增功能

- **Gemini Web 纯 Go HTTP 直连快车道（`internal/webagent`）**：
  - 通过 CDP `Network.getAllCookies` 从隔离 Chrome Profile 自动抽取并缓存会话 Cookie（`0600` 权限，零手动配置，`internal/webagent/session_cookies.go`）。
  - 结构化用量 RPC 秒级刷新多账号 5h/7d 额度（`source: "direct_rpc"`），异常无感回退 CDP `/usage` 页面抓取（`internal/webagent/rpc_quota.go`）。
  - 常规问答、两步断点文件上传与多轮 `--continue` 直走纯 Go HTTP `StreamGenerate`（零浏览器标签页启动开销），支持 `AGY_PRO_WEB_ENGINE=auto|direct|cdp` 切换（`internal/webagent/direct_client.go`）。
- **旗舰模型硬锁定 + 拥堵防降级守卫**：
  - 从网页端引导页动态解析账号当前解锁的最高智商模型 ID 与低配模型 ID，默认强制锁定最高模型（如 `4 Neon` / `4 Carbon`），彻底避免未指定 Header 时默认落回低配 `4 Hydrogen`。
  - 协议层核验 `inner[39]` / `inner[42]` 实际服务模型，CDP 层核验回复后 DOM 状态与拥堵横幅；一旦检测到拥堵静默降级立即拒收并自动 failover 切换至池内其他健康 Pro/Ultra 账号。
  - 修复 CDP 模型选择器在 Pro 账号上误点 Ultra 升级弹窗的问题，并优先开启高思考等级。
- **显著提升模型主动调用网页端额度的能力（意图型 Skill + PreInvocation 智能路由 + Eager MCP）**：
  - 将原大杂烩 `agy-pro-web-agent` 拆分为 3 个中英双语、强触发词的专职 Skill 并随单二进制打包：`web-research`、`web-offload`、`web-media`（执行 `agy-pro plugin install` 时自动清理旧目录）。
  - 升级 `agy-pro _hook`（`PreInvocation`），新增 `<2ms` 纯本地智能网页路由（`internal/slash/web_router.go`）：命中调研/多模态/冷审/大日志与批量语义分析或本地 AGY 低水位时在当轮注入 1 行轻提示（不破坏历史 KV Cache）。
  - 将 7 个高频网页端 MCP 工具升级为 Eager 加载，并新增 `TestMCPToolSchemasValidForGemini` 全量校验 Schema 合法性。
- **脚本级并发 CLI 与多账号轮询分流**：
  - `agy-pro web ask` 新增 `--raw` / `-q`（纯文本 stdout 零装饰）、`--stdin` / `-`（支持管道拼接上下文）与 `--allow-downgrade`，方便 Python/Shell 脚本多并发压榨网页端 Pro/Ultra 多号池子。
  - 在 `balanced` 策略下新增跨进程轮询调度 `PickAccountForDispatch`，并发请求自动均匀分散到所有就绪 Pro/Ultra 账号，避免单号排队超时。

### 🐛 问题修复

- **Seamless 代理误切号与 401 刷新锁死修复（`internal/seamless`）**：
  - 非推理旁路接口（如 `writeTrajectoryAcls`、`recordTrajectoryAnalytics`、`fetchConfig`）偶发 `429` 直接透传，不再误判健康主号撞墙或写入 30 分钟冷却。
  - OAuth 刷新失败或超时不再写入 15s 成功节流锁，避免紧随其后的 `401` 强制刷新被阻断；切号选号自动跳过过期备号。
- **MCP Eager Schema 400 修复（`internal/mcpserver`）**：
  - 清理 `web_agent_run` 及 `gemini_web_*` 工具定义中的 `""` 空枚举项，解决开启 Eager 加载后触发 Gemini 后端 `400 INVALID_ARGUMENT` 的问题。
- **CDP 浏览器引擎稳定性加固**：
  - 补齐反自动化启动参数、孤儿标签页自动回收、发送后 10s 落地校验与补点重试、Task 模式水合重试以及中英文服务端兜底拒答自动切号。

</details>
