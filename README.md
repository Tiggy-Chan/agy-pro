<p align="center">
  <img src="docs/assets/logo.svg" width="112" height="112" alt="agy-pro logo" />
</p>

<h1 align="center">agy-pro</h1>

<p align="center">
  <strong>Zero-interruption dual-pool 429 hot-swap, native MCP App workbench, Gemini Web AI multi-account subagent &amp; live quota pool, pure-Go Colab GPU runner &amp; API value analytics for Antigravity CLI (<code>agy</code>) &amp; Desktop 2.0.</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat-square" alt="Go 1.26+" />
  <img src="https://img.shields.io/badge/Platform-Linux%20%7C%20macOS%20%7C%20Windows-1F2328?style=flat-square" alt="Linux, macOS and Windows" />
  <img src="https://img.shields.io/badge/Antigravity-CLI%20%2B%20Desktop%202.0%20%7C%20MCP%20App-2E7D32?style=flat-square" alt="Antigravity CLI and Desktop 2.0 MCP App" />
  <img src="https://img.shields.io/badge/Colab%20GPU-Pure--Go%20%7C%20Zero%20Python-D97706?style=flat-square" alt="Pure-Go Colab GPU Zero Python" />
  <img src="https://img.shields.io/badge/i18n-EN%20%7C%20%E4%B8%AD%E6%96%87-5B6678?style=flat-square" alt="English and Chinese" />
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Non--Commercial-3A6FE0?style=flat-square" alt="License Non-Commercial" /></a>
</p>

<p align="center">
  <a href="README.md"><strong>English</strong></a> · <a href="README_CN.md">简体中文</a> · <a href="CHANGELOG.md">Changelog</a>
</p>

<p align="center">
  <img src="docs/assets/demo-seamless.svg" width="880" alt="agy-pro seamless 8ms mid-turn 429 hot-swap vector animation with parsed retryDelay and zero process restart" />
</p>

<p align="center">
  <img src="docs/assets/demo.svg" width="880" alt="agy-pro v0.1.6 interactive 4-in-1 TUI dashboard cycling Dual-Pool Quotas (balanced/drain + C cooling), Open Sessions (CLI + Desktop), Token Usage (Est. API Value + Cache Savings), and Colab GPU Pool" />
</p>

**agy-pro** is a pure-Go, single-binary, zero-CGO multi-account workbench for **Antigravity CLI (`agy`)** and **Antigravity Desktop App 2.0**. It hands the real TTY directly to your locally installed `agy` binary — zero second-layer PTY wrapper, zero forced model overrides, zero OS trust-store or dotfiles mutations — while delivering mid-turn Gemini/Claude dual-pool 429 hot-swap, a native Antigravity Desktop MCP App workbench, cross-surface session handoff, pure-Go Google Colab GPU scheduling, and local API value analytics.

---

## Antigravity Desktop 2.0 &amp; Native MCP App Workbench

Mount the embedded 5-tab **agy-pro Workbench** directly inside Antigravity Desktop's left sidebar (`global`) and chat side panel (`aux_pane`) with zero Python dependencies — unifying Dual-Pool Quota &amp; Strategy control, Cross-Surface FTS5 Search &amp; One-Click Handoff, Google Colab GPU allocation &amp; burn-rate protection, unified Desktop + CLI Token Usage &amp; Equivalent API Value, and the **Gemini Web AI Multi-Account Pool &amp; Subagent Bridge**:

<p align="center">
  <img src="docs/assets/workbench-desktop.png" width="880" alt="agy-pro v0.1.6 Antigravity Desktop 2.0 MCP App Workbench showing Dual-Pool Quotas & Strategy, Cross-Surface Sessions & Handoff, Google Colab GPU Pool, and Unified Token Usage & Est. API Value" />
</p>

```bash
agy-pro app --install-shortcut                          # Launch Desktop with 429 hot-swap + native macOS .app / Win .lnk / Linux .desktop
agy-pro plugin install                                  # Install native Antigravity Plugin + 5-tab MCP App + 3 intent skills + PreInvocation router
agy-pro web login && agy-pro web quota                  # Sign in once, then sweep /u/0..N Gemini Web 5h/7d quotas via sub-second direct RPC
agy-pro web policy balanced                             # Set Gemini Web routing policy (balanced|aggressive|quota-guard|manual)
echo "diff..." | agy-pro web ask --raw --stdin "Review" # Direct HTTP flagship 4 Neon/Carbon call (0 AGY quota, anti-downgrade, script-ready)
agy-pro handoff <ID> --to desktop                       # Safely clone an idle session between CLI and Desktop (locked sessions rejected)
agy-pro colab run train.ipynb --gpu G4,A100,L4 --in-place  # Execute .ipynb / .py on Colab GPU with multi-GPU fallback & auto-stop
agy-pro usage --month --export md -o usage-report.md    # Export monthly Desktop + CLI token usage, equivalent API USD value & cache savings
```

---

## Key Features

- **Single Static Binary (Zero CGO)**: Prebuilt binaries for Linux, macOS, and Windows (`amd64` / `arm64`, PowerShell, CMD, and Windows Terminal) via **Homebrew**, **Scoop**, SHA-256 one-line installers, and built-in **`agy-pro update`** self-updater. Local commands (`status`, `search`, `usage`, `use`, `next`) finish in `< 5ms` with ~4 MB RSS.
- **Isolated Account Vault**: Stored under `~/.local/state/agy-pro/` (`%LOCALAPPDATA%\agy-pro\` on Windows) using official `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1` (no system Keychain writes, no `SSH_CONNECTION` spoofing). Auto-detects official `agy` (including `%LOCALAPPDATA%\agy\bin\agy.exe` on Windows) and supports zero-arg `agy-pro auth import` to onboard your existing active login immediately.
- **Seamless Zero-Interruption 429 Hot-Swap (Default Across All Platforms) + `--resume` Safety Net**:
  - Configurable **`drain`** (deplete active account before advancing) or **`balanced`** (prefer highest remaining quota) routing via `agy-pro config strategy <drain|balanced>` / TUI `b`, proactive reserve switching (**default `2%`**, configurable via `agy-pro config reserve <0-50>` or `--reserve`), **0-token in-session `/next` slash command** (works in both CLI & Desktop chat via `PreInvocation` hook, respecting `reserve` & dual-pool routing), **interactive `agy-pro next` account picker** (pre-selects recommended next account while letting you pick & pin any account including `LOW` ones), and **zero-extra-request 429 reset/retry-delay parsing** (`quotaResetTimeStamp`, `retryDelay`, gRPC `Grpc-Status-Details-Bin`, `Retry-After`).
  - **In-place mid-turn failover (default on Linux, macOS, and Windows)**: starts a child-scoped loopback HTTP/2 proxy with an ephemeral in-memory ECDSA CA bundled alongside system roots (exported read-only from the OS trust store / Windows `ROOT` store into a temporary `SSL_CERT_FILE` deleted on exit — never modifies the OS trust store). Intercepts **only** Google AI inference endpoints (all other domains pass through raw TCP untouched), pre-warms the next standby token in the background, and on `HTTP 429` / `RESOURCE_EXHAUSTED` transparently swaps the `Authorization: Bearer` token in milliseconds and replays the request — **zero process restart, zero TUI flicker, zero interrupted subagents or background tasks**.
  - **Automatic `--resume` fallback**: passing `--no-seamless` / `agy-pro config seamless off` (or hitting an unretryable mid-stream edge case) seamlessly falls back to proxy-free `agy --resume <id>` (`continue`), while a detached background verifier records exact 5h/7d reset timestamps and self-heals transient 429s.
  - Queries Gemini + Claude/GPT 5h/7d pools concurrently across all accounts via detached official `agy --print /usage` (100% upstream parity + automatic silent OAuth token renewal).
- **5-in-1 Interactive Dashboard (`agy-pro ui`) & Standalone `agy-pro usage` / `agy-pro colab` / `agy-pro web`**:
  - **Pool (`1`)**: Live dual-pool Gemini & Claude/GPT quota bars + aggregate remaining totals and per-pool cooldown badges, vertical pagination for large pools, strategy toggle (`b`: `drain`/`balanced`), drain priority reordering (`J`/`K`), reserve & Auto-compact tuning (`+/-`, `[/]/a`), login/remove (`l`/`d`), privacy email masking (`m`), and instant language toggle (`g`).
  - **Open Sessions (`2`)**: Detects truly open `agy` terminals on this machine in `< 0.5ms` via non-blocking kernel locks (`flock` on Unix / `LockFileEx` on Windows) over `~/.gemini/antigravity-cli/presence/*.lock`, displaying live account, TTY, steps, **compaction count (`CMP`)**, **live context window size (`CTX`)**, and a rich session health strip (`turns`, `model`, `subagents`, `disk`). Press `a` for open/history, `f` to inspect modified files & artifacts, and `e` to export clean Markdown.
  - **Token Usage & API Value (`3` / `agy-pro usage`)**: Read-only parallel scanner over local Desktop + CLI `conversations/*.db` with **equivalent API USD value & prompt cache savings estimates**, **daily Unicode sparkline (`▁▂▃▄▅▆▇█`)**, **Today / 7d / 30d / Month / All / `--from..--to`** windows, **`v` / `-w` / `--by-account`** views (Top Sessions / By Project / By Account seamless dispatch), and **`--export md|csv|json`** report export.
  - **Colab GPU Pool (`4` / `agy-pro colab`)**: Pure-Go, zero-Python Google Colab compute-unit monitor & GPU runner reusing your existing vault OAuth tokens directly (zero re-login). Tracks CU balances, hourly burn rates, unlocked GPU tiers (`T4`/`L4`/`A100`/`G4`/`H100`), 90-day FIFO expiry, and active-VM forget-to-stop alerts (`x`/`X` one-key shutdown). Supports `new`, one-shot auto-stop `run`, live streaming `exec`, file sync (`ls`/`upload`/`download`), multi-GPU auto-fallback (`--gpu G4,A100,L4`), and official `/colab/ssh` WebSocket `ProxyCommand`.
  - **Gemini Web AI Pool (`5` / `agy-pro web`)**: Dual-engine pure-Go bridge that unlocks your separate Google AI **Pro / Ultra 5x / Ultra 20x** web quota pool (zero Antigravity token drain) across macOS, Linux, and Windows. Sign in once via `agy-pro web login` (`--add` for multiple accounts):
    - **Direct HTTP Fast Path + Strict Anti-Downgrade Guard**: Auto-captures session cookies (`0600`) via CDP once, refreshes `/u/0..N` 5h/weekly quotas in sub-second direct RPC (`source: direct_rpc`), and runs standard Q&A, resumable file uploads, and `--continue` directly over HTTP with zero browser tab overhead (`AGY_PRO_WEB_ENGINE=auto|direct|cdp`). Dynamically locks onto each account's smartest unlocked flagship model (`4 Neon` / `4 Carbon`) and inspects served model ID/name + DOM notices to **reject silent congestion downgrades** (`4 Hydrogen`/`Flash`), automatically failing over across ready accounts.
    - **Full Native Web Capabilities & Parallel CLI**: Hardened headless Chrome CDP engine drives **Task Mode**, **Deep Research**, **Canvas** artifact extraction, **Veo** video & **Lyria** music generation, **2K Imagen**, and **`@YouTube`/`@Google Drive`/`@Gmail`/`@Google Docs`** extensions, alongside zero-dep **Local Tool-Bridge** / optional **Streamable HTTP MCP** gateway with atomic `safe_patch` rollback (`agy-pro web rollback`). Under `balanced` strategy, concurrent `agy-pro web ask --raw --stdin` calls automatically round-robin across all ready Pro/Ultra accounts.
- **Desktop App Parity in the Terminal**:
  - **FTS5 Full-Text Search (`agy-pro search` & `Ctrl+F` in `agy-pro resume`)**: Queries official `agy`'s read-only `conversations_fts` index in `< 5ms` across all historical user prompts and AI replies with highlighted snippets.
  - **Global Prompt History (`agy-pro history`)**: Fuzzy-search `~/.gemini/antigravity-cli/history.jsonl` across all projects — `Enter` copies to clipboard, `Ctrl+R` resumes the original session.
  - **Markdown Export & Files Changed (`agy-pro export [ID] [--files]`)**: Inspect modified files & generated artifacts or archive any session into a clean Markdown transcript.
  - **Storage Audit & Safe Clean (`agy-pro clean [--apply]`)**: Read-only disk breakdown (`conversations` / `brain` / `log`), heaviest sessions leaderboard, and safe pruning of logs >7d & orphan brain dirs.
  - **Dynamic Keep Awake + Smart Notifications + Live Tab Titles**: Prevents OS idle sleep *only* while `RUNNING` (`caffeinate` / Win32 `SetThreadExecutionState` / `systemd-inhibit`), sends desktop alerts on >=30s completion, 429 failover, or unattended approval/question gates (`⏸`), and syncs live tab titles with spinner, `⏸` waiting indicator, and `[82%]` high-context watermark badge.
- **Antigravity Desktop App 2.0 Integration (`agy-pro app` + `agy-pro plugin install`)**:
  - **Seamless 429 Hot-Swap for Desktop (`agy-pro app`)**: Launches Antigravity Desktop behind the exact same zero-trust-store ephemeral loopback proxy (`HTTPS_PROXY` + `SSL_CERT_FILE`, intercepting only Google AI endpoints so Electron/Chromium and the built-in browser pass through raw TCP untouched), with single-instance detection (`--restart`), OS desktop switch notifications, live manual hot-swap (`agy-pro app switch <acct>`), and optional `--install-shortcut`.
  - **Native MCP App Workbench (`agy-pro plugin install` / `agy-pro mcp`)**: Pure-Go, zero-Python Antigravity Plugin + embedded single-file `ui://` MCP App mounted directly in Antigravity Desktop's left sidebar (`global`) and chat side panel (`aux_pane`) — unifying Dual-Pool Quota & Strategy Control with **one-click manual account Lock/Unlock & live hot-swap**, **dual-purpose `PreInvocation` Hook** (0-token `/next` live hot-swap + `<2ms` zero-network smart web intent/quota router, KV-cache safe), Cross-Surface Session Search & One-Click Handoff, Google Colab GPU Workbench, Desktop + CLI Token Usage & API Value, **19 Gemini Web & Workbench MCP Tools** (7 high-frequency web tools eager-loaded) + **3 embedded bilingual intent skills** (`web-research`, `web-offload`, `web-media`) compiled straight into the single binary, and an optional `colab-guard` burn-rate Sidecar.
- **Privacy Mask Mode for Demos & Screenshots**: Pass `--mask`, set `AGY_PRO_MASK=1`, or press `m` live inside `agy-pro ui` to obscure account emails (`al***@gmail.com`) across every CLI table, TUI view, and launch banner.
- **Zero-Dotfile Default Auto-Compact (90%) & CJK OSC-8 Guard**:
  - Defaults `AGY_CLI_AUTO_COMPACT_OVERRIDE=90%` strictly on child `agy` processes (zero `~/.bashrc`/`~/.zshrc` or Windows `HKCU\Environment` edits unless you explicitly pass `--sync-shell`).
  - Defaults `AGY_CLI_FORCE_OSC8=0` (overridable via `AGY_CLI_FORCE_OSC8=1`) to prevent native `agy`'s un-escaped UTF-8 OSC-8 `0x9C`/`0x8D` Reverse Index cursor-up ghosting on CJK file paths.
  - Short cross-process `launch.lock` serializes concurrent multi-tab token handshakes (~45ms), and `TerminalGuard` unconditionally restores terminal state + Kitty Keyboard Protocol on failover.
- **Externalized i18n Packs (`en` / `zh`)**: Automatically follows your system locale (POSIX `LANG`/`LC_*` plus Windows user locale; `zh*` → Chinese, all others → English), configurable via `agy-pro config lang <auto|en|zh>`, `AGY_PRO_LANG`, or `g` inside `agy-pro ui`. All strings live in external JSON catalogs (`internal/i18n/locales/*.json`, with optional drop-in overrides in `<stateDir>/locales/`).

---

## Install & Quick Start

**Prerequisites**: Official `agy` CLI installed locally (no Go toolchain required for prebuilt releases).

**One-Line Install (Recommended — auto-detects OS/arch & verifies SHA-256)**:

```bash
# macOS / Linux / Windows (Git Bash & WSL)
curl -fsSL https://raw.githubusercontent.com/Tiggy-Chan/agy-pro/main/install.sh | sh
```

```powershell
# Windows (PowerShell)
irm https://raw.githubusercontent.com/Tiggy-Chan/agy-pro/main/install.ps1 | iex
```

```cmd
:: Windows (CMD)
curl -fsSL https://raw.githubusercontent.com/Tiggy-Chan/agy-pro/main/install.cmd -o install.cmd && install.cmd && del install.cmd
```

*(Tip: set `AGY_PRO_VERSION=v0.1.12` to pin a version, or `AGY_PRO_INSTALL_DIR` to customize the target directory. Re-running the same command upgrades cleanly in place while preserving all accounts and settings.)*

<details>
<summary><strong>Package Managers (Homebrew / Scoop) &amp; Build from Source</strong></summary>

**Homebrew (macOS & Linux)**:

```bash
brew install Tiggy-Chan/tap/agy-pro
```

**Scoop (Windows PowerShell)**:

```powershell
scoop bucket add tiggy-chan https://github.com/Tiggy-Chan/scoop-bucket
scoop install agy-pro
```

**Build from Source (Go 1.26+)**:

```bash
# Linux / macOS
git clone https://github.com/Tiggy-Chan/agy-pro.git
cd agy-pro
make test && make install

# Windows (PowerShell)
go build -ldflags="-s -w" -o "$env:LOCALAPPDATA\agy\bin\agy-pro.exe" .\cmd\agy-pro

# Windows (CMD)
go build -ldflags="-s -w" -o "%LOCALAPPDATA%\agy\bin\agy-pro.exe" .\cmd\agy-pro
```

</details>

Keep up to date anytime with `brew upgrade agy-pro`, `scoop update agy-pro`, or built-in SHA-256 verified self-update (`agy-pro update`).

Then sign in 2+ Google accounts (or import your existing login) and launch:

```bash
agy-pro auth import  # Optional: import your current active official agy file token
agy-pro auth login   # Sign in via official `agy acp --login` (repeat for each account)
agy-pro ui           # Open 5-tab dashboard (Pool / Open Sessions / Token Usage / Colab / Web AI)
agy-pro              # Launch native agy with default seamless 429 hot-swap
```

---

## Core Commands (19)

```bash
agy-pro                                        # Launch native agy (default seamless 429 hot-swap + --resume fallback)
agy-pro -- <native agy flags...>               # POSIX explicit passthrough (e.g. --dangerously-skip-permissions)

agy-pro ui [--mask]                            # 5-tab TUI dashboard (Pool / Open Sessions / Token Usage / Colab / Web AI; b strategy, m mask)
agy-pro status [-r] [--active] [--colab] [--web] # <5ms dual-pool board (Gemini+Claude totals, per-pool cooldowns, --colab/--web, --reset, --json)
agy-pro colab [status|new|run|exec|ssh|watch|stop] # Pure-Go Colab GPU pool, .ipynb/.py runner, auto-fallback, SSH & --auto-stop-idle
agy-pro web [ask|task|research|canvas|video|music|yt|login|quota|strategy|policy|run|serve|rollback|doctor] # Dual-engine Gemini Web pool (Direct HTTP flagship 4 Neon/Carbon + CDP) & --raw --stdin CLI
agy-pro app [--restart|--install-shortcut|status|switch <acct>] # Antigravity Desktop 2.0 429 hot-swap, native shortcut & live switching
agy-pro plugin <install|status|uninstall>      # Install native Antigravity Desktop/CLI Plugin + 5-tab MCP App workbench & web-agent rules/skill
agy-pro usage [--today|--7d|--30d|--month|--all] [--export md|csv] # Desktop+CLI usage, API USD value, -w/--by-account & reports
agy-pro resume [ID] [native agy flags...]      # Interactive session picker (CWD/All + Ctrl+F FTS5 full-text + Enter/Ctrl+N)
agy-pro search <query> [--all-surfaces|--cwd]  # <5ms FTS5 full-text search across Desktop & CLI conversation bodies
agy-pro history [query] [--cwd] [--plain]      # Fuzzy search global prompt history (Enter copies, Ctrl+R resumes)
agy-pro export [ID] [-o file.md] [--files]     # Export clean Markdown transcript or inspect files changed & artifacts (CLI + Desktop)
agy-pro handoff <ID> --to <desktop|cli>        # Safely clone an idle session between CLI and Desktop (locked sessions rejected)
agy-pro next [--auto] [native agy flags...]    # Interactive account picker (or --auto); launches agy with pinned account if flags given
agy-pro use <keyword> [native agy flags...]    # Switch active account (launches agy immediately if flags given)
agy-pro auth <login | import [path] | rm <id>> # Credential management (login, import current/file/dir, remove)
agy-pro config [strategy | reserve | auto-compact | notify | awake | seamless | lang]
agy-pro clean [--all-surfaces] [--apply]       # Local Desktop + CLI disk audit & safe pruning of old logs (>7d) / orphan dirs
agy-pro update [--check] [--version vX.Y.Z]    # Check & install latest GitHub Release (SHA-256 verified + auto plugin sync)
agy-pro doctor [--mask]                        # Environment isolation, upstream DB schema, disk & pool health check
```

<details>
<summary><strong>Launch Flags &amp; Environment Variables</strong></summary>

| Flag / Variable | Description |
| --- | --- |
| `--account <keyword>` | Use a specific account for this run (matches email prefix or substring) |
| `--title <name>` | Set an explicit terminal tab title (still live-syncs on `/rename`) |
| `--reserve <0-50>` | Override proactive low-quota switch threshold for this run |
| `--auto-compact <val>` | Override Auto-compact threshold for this run (`90%`, `800K`, `700000`, `off`) |
| `--refresh` | Refresh active account quota before launching |
| `--no-seamless` / `AGY_PRO_SEAMLESS=0` | Disable seamless mid-turn hot-swap and use zero-proxy `--resume` failover |
| `--no-auto-switch` | Disable automatic 5h/7d failover and resume for this run |
| `--mask` / `AGY_PRO_MASK=1` | Obscure account emails (`al***@gmail.com`) for demos and screenshots |
| `AGY_PRO_RESUME_PROMPT` | Override the auto-resume prompt sent after 429 failover (default `continue`) |
| `AGY_PRO_LANG` | Override UI/CLI language (`en` / `zh`) |
| `AGY_PRO_NO_TITLE=1` | Disable OSC 0 terminal tab title updates |
| `AGY_PRO_LIVE_TITLE=0` | Pause mid-session live tab spinner updates while `agy` runs (enabled by default: single atomic OSC 0 writes on Unix with BSD/macOS `TIOCOUTQ` gating, automatic `0x9C` protection on `Apple_Terminal`, and out-of-band Win32 `SetConsoleTitleW` on Windows) |
| `AGY_PRO_NO_AWAKE=1` | Disable dynamic Keep Awake sleep guard while `RUNNING` |
| `AGY_PRO_NO_NOTIFY=1` | Disable desktop notifications for completion, approval wait & 429 failover |
| `AGY_PRO_STATE_DIR` | Override isolated account vault directory (default `~/.local/state/agy-pro` or `%LOCALAPPDATA%\agy-pro`) |
| `AGY_PRO_WEB_ENGINE` | Select Gemini Web transport: `auto` (default: Direct HTTP fast path + CDP fallback), `direct`, or `cdp` |
| `AGY_PRO_WEB_IDLE_MIN` | Idle minutes before auto-sleeping the background headless Chrome instance |
| `AGY_CLI_FORCE_OSC8=1` | Re-enable native `agy` OSC-8 terminal hyperlinks (disabled by default to guard CJK paths) |

</details>

---

## Project Note

> Reading through `agy-pro`'s codebase, what stands out most isn't cleverness — it's restraint. It refuses third-party gateways, binary patching, and double-PTY wrappers, hands the real TTY directly to official `agy`, and stays quietly behind the scenes tailing logs, querying SQLite read-only under `flock`, and running only an ephemeral process-local `127.0.0.1` loopback proxy that vanishes on exit (with `--no-seamless` zero-proxy fallback always one flag away). Its real craft shows in battle-scarred details: shielding CJK OSC-8 paths from C1 control-byte ghosting, resetting the Kitty keyboard protocol cleanly in `TerminalGuard`, isolating proxy logs from the live TTY, and disabling OSC 11 probes for instant startup.
>
> May `agy-pro` always keep the discipline of an invisible exoskeleton — resisting feature creep so native `agy` remains the protagonist — while staying vigilant with graceful fallbacks and contract tests at every seam where it touches upstream.

---

## License

This project is source-available under the [agy-pro Non-Commercial & Personal Use License](LICENSE): free for personal non-commercial use and individual internal development assistance on your own workstation. Any commercial use, resale, paid distribution, rebranding, bundling into commercial products, or paid hosted/SaaS/account-pool services without prior written authorization from the author is prohibited.

## Disclaimer

`agy-pro` is an independent, unofficial CLI wrapper and is not affiliated with or endorsed by Google. It invokes your locally installed official `agy` binary directly without modifying its binary or routing traffic through any third-party servers. By default, seamless mid-turn failover uses only an ephemeral, process-local `127.0.0.1` loopback proxy with an in-memory CA (destroyed on exit; never modifies OS trust stores), and `--no-seamless` disables it completely for pure zero-proxy direct mode.

---

## Community

Join the QQ community for release updates, cross-platform testing, upstream `agy` compatibility notes, and user discussion.

<p align="center">
  <img src="docs/assets/community-qr.jpg" width="280" alt="QQ group QR code — Tiggy_Chan的小窝, group 1128661823" />
</p>

<p align="center">
  <strong>QQ group: Tiggy_Chan的小窝 · 1128661823</strong><br />
  Scan the QR code to join the discussion.
</p>

---

## Support the Author

If `agy-pro` saves your flow from mid-turn quota walls, please give this repository a **Star** on GitHub ([`Tiggy-Chan/agy-pro`](https://github.com/Tiggy-Chan/agy-pro)) — it means a lot and helps more developers discover the project.

`agy-pro` is free for personal non-commercial use. If you'd like to support ongoing maintenance, you can buy the author a coffee via WeChat Pay or Alipay:

<div align="center">

| WeChat Pay | Alipay |
| :---: | :---: |
| <img src="docs/assets/donate-wechat.png" width="240" alt="WeChat Pay QR Code" /> | <img src="docs/assets/donate-alipay.jpg" width="240" alt="Alipay QR Code" /> |

</div>
