<p align="center">
  <img src="docs/assets/logo.svg" width="112" height="112" alt="agy-pro logo" />
</p>

<h1 align="center">agy-pro</h1>

<p align="center">
  <strong>面向官方 Antigravity CLI（<code>agy</code>）与桌面端 2.0 的零中断双池热切、原生 MCP 工作台、Gemini 网页端多账号子代理与实时额度池、纯 Go Colab 显卡调度与等值 API 用量分析工具。</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat-square" alt="Go 1.26+" />
  <img src="https://img.shields.io/badge/Platform-Linux%20%7C%20macOS%20%7C%20Windows-1F2328?style=flat-square" alt="Linux, macOS & Windows" />
  <img src="https://img.shields.io/badge/Antigravity-CLI%20%2B%20Desktop%202.0%20%7C%20MCP%20App-2E7D32?style=flat-square" alt="Antigravity CLI 与桌面端 2.0 MCP 工作台" />
  <img src="https://img.shields.io/badge/Colab%20GPU-%E7%BA%AF%20Go%20%7C%20%E9%9B%B6%20Python-D97706?style=flat-square" alt="纯 Go Colab 显卡零 Python" />
  <img src="https://img.shields.io/badge/i18n-EN%20%7C%20%E4%B8%AD%E6%96%87-5B6678?style=flat-square" alt="中英双语" />
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Non--Commercial-3A6FE0?style=flat-square" alt="非商业自用许可" /></a>
</p>

<p align="center">
  <a href="README.md">English</a> · <a href="README_CN.md"><strong>简体中文</strong></a> · <a href="CHANGELOG.md">更新日志</a>
</p>

<p align="center">
  <img src="docs/assets/demo-seamless-zh.svg" width="880" alt="agy-pro 中途 8ms 无感热切 429 矢量动图演示（精准解析 retryDelay、零重启、不断任务）" />
</p>

<p align="center">
  <img src="docs/assets/demo-zh.svg" width="880" alt="agy-pro v0.1.6 四合一交互面板动态演示（Gemini/Claude 双池策略与分池冷却 / 当前打开 CLI+桌面端 / 等值 API 价值与缓存省费 / Colab GPU 算力池）" />
</p>

**agy-pro** 是基于 Go 实现的单文件二进制、零 CGO 多账号增强工作台，完整支持 **Antigravity CLI（`agy`）** 与 **Antigravity 桌面端 2.0**。它直接把真实 TTY 交给本机官方 `agy`——不套二层 PTY、不强锁模型、不污染系统钥匙串与 dotfiles，并在账号触顶 429 时**不中断当前任务、毫秒级静默热切 Gemini/Claude 双池备号**，同时提供原生桌面端 MCP App 图形工作台、CLI ↔ 桌面端安全会话交接、纯 Go Google Colab GPU 调度以及本地等值 API 价值估算。

---

## Antigravity 桌面端 2.0 与原生 MCP 工作台

零 Python 依赖，一行命令将内嵌五视图 **agy-pro 工作台**直接挂载到 Antigravity 桌面端左侧栏（`global`）与对话右侧辅助栏（`aux_pane`）——一屏打通双池额度与 `drain`/`balanced` 策略切换、跨端 FTS5 会话检索与一键 Handoff、Google Colab GPU 算力分配与防忘关机守卫、桌面端 + CLI 合并用量与等值 API 美元估算，以及 **Gemini 网页端多账号额度池与本地子代理委派**：

<p align="center">
  <img src="docs/assets/workbench-desktop.png" width="880" alt="agy-pro v0.1.6 Antigravity 桌面端 2.0 原生 MCP App 工作台四视图截图（双池额度与策略 / 跨端检索与一键 Handoff / Colab GPU 算力池 / 统一用量与等值 API 价值）" />
</p>

```bash
agy-pro app --install-shortcut                             # 无感热切启动桌面端 + 原生 macOS .app / Win .lnk / Linux .desktop 快捷方式
agy-pro plugin install                                     # 安装原生 Antigravity 插件 + 五视图 MCP 工作台 + 3 个意图型 Skill + PreInvocation 轻路由
agy-pro web login && agy-pro web quota                     # 一次登录持久化 Profile，之后通过直连 RPC 秒级刷新 /u/0..N 实时 5h/每周额度
agy-pro web policy balanced                                # 一键切换网页端自动分流档位（balanced | aggressive | quota-guard | manual）
echo "diff..." | agy-pro web ask --raw --stdin "审一下"      # 纯 Go HTTP 直连旗舰模型（4 Neon/Carbon 防降级、0 AGY 额度、适合脚本并发）
agy-pro handoff <会话ID> --to desktop                       # 安全离线单向交接 idle 会话（CLI ↔ 桌面端，活跃锁自动拒绝）
agy-pro colab run train.ipynb --gpu G4,A100,L4 --in-place  # 云端 Colab GPU 跑 .ipynb / .py（多卡自动回退 + 跑完自动停机核验归零）
agy-pro usage --month --export md -o usage-report.md       # 一键导出本月桌面端+CLI 合并用量、等值 API 价值与缓存省费报表
```

---

## 核心特性

- **极速单文件二进制（零 CGO）**：支持 **Homebrew**、**Scoop**、SHA-256 一行安装脚本与内置 **`agy-pro update`** 原子自更新，覆盖 Linux / macOS / Windows（`amd64`/`arm64`，兼容 PowerShell / CMD / Windows Terminal），无需安装 Go 环境；本地命令 `< 5ms` 瞬出，常驻内存仅 ~4 MB。
- **独立凭据号池**：独立凭据仓位于 `~/.local/state/agy-pro/`（Windows 为 `%LOCALAPPDATA%\agy-pro\`），通过官方 `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1` 实现文件凭据隔离（零 `SSH_CONNECTION` 伪造，不碰系统钥匙串），自动发现本机官方 `agy`（含 Windows `%LOCALAPPDATA%\agy\bin\agy.exe`），支持零参数 `agy-pro auth import` 一键纳管本机当前已登录账号。
- **全平台默认零中断静默热切 + `--resume` 双保险兜底**：
  - 支持 **`drain`（单号耗尽优先）** 与 **`balanced`（余量最多优先）** 双策略自由切换（`agy-pro config strategy <drain|balanced>` / TUI 按 `b`），支持低余量提前切号水位线（**默认 `2%`**，支持 `agy-pro config reserve <0-50>` 或 `--reserve` 覆写），支持 **对话内 0-Token `/next` 原生热切指令**（CLI + Desktop 2.0 通用，基于 `PreInvocation` Hook，遵循当前水位线与双池路由），支持 **终端 `agy-pro next` 交互式选号器**（预选推荐号，也可手动任选并锁定任意 `LOW` 残血号），并**零额外请求解析 429 响应自带的真实 `quotaResetTimeStamp` / `retryDelay` / gRPC `Grpc-Status-Details-Bin` / `Retry-After` 冷却时间**。
  - **任务中途无感热切（Linux / macOS / Windows 均默认开启）**：为子进程启动本地环回 HTTP/2 代理与仅存在于内存的临时 ECDSA CA（自动只读拼接系统根证书 / Windows `ROOT` 证书库生成临时 `SSL_CERT_FILE`，退出即删，**绝不碰系统钥匙串/信任库**）。仅定向拦截 Google AI 推理域名，其他所有域名全走透明 TCP 放行；后台提前预热备号 token，遇到 `HTTP 429` / `RESOURCE_EXHAUSTED` 时毫秒级原地替换凭据重放——**进程零重启、画面零闪烁、不断后台任务与子代理**。
  - **零代理 `--resume` 自动兜底**：传入 `--no-seamless` 或 `agy-pro config seamless off`（或遇极端半途断流边界）自动回退为纯零代理直连 + `--resume` 自动续跑（默认发 `continue`），独立后台进程异步核验精准 5h/7d 重置时间（临时 429 自动解冻）。
  - 通过脱离 TTY 的官方 `agy --print /usage` 并发探测全部账号的 Gemini + Claude/GPT 双池 5h/7d 实时额度与精准重置时间（100% 与官方一致，并顺带静默续签过期 OAuth token）。
- **五合一交互式终端面板（`agy-pro ui`）+ 独立 `agy-pro usage` / `agy-pro colab` / `agy-pro web` 命令**：
  - **号池（`1`）**：Gemini + Claude/GPT 双池余量总量与独立冷却态看板（支持多账号分页滚动）、按 `b` 一键切 `drain`/`balanced` 策略、`J`/`K` 调序、`+/-` 调水位线、`[/]/a` 调压缩阈值、`l`/`d` 登录与移除、`m` 一键隐私打码、`g` 实时切语言。
  - **当前打开（`2`）**：基于官方 `~/.gemini/antigravity-cli/presence/*.lock` 非阻塞内核锁 `< 0.5ms` 精准探测本机真实打开的所有 `agy` 终端，展示实时账号、TTY、步数、**压缩次数（`CMP`）**、**实时上下文占用（`CTX`）**与底部完整画像（对话轮数 / 模型 / 子代理 / 占盘）。支持 `a` 切仅打开/历史、`f` 查看改动文件与产物、`e` 一键导出纯净 Markdown。
  - **用量统计与等值 API 估算（`3` / `agy-pro usage`）**：只读并发扫描本地桌面端 + CLI `conversations/*.db`，计算**等值 API 美元价值与缓存命中省费**，支持 **今日 / 7天 / 30天 / 本月 / 全部 / `--from..--to`** 周期、Unicode 趋势图（`▁▂▃▄▅▆▇█`）、按 `v` / `-w` / `--by-account` 切换「Top 会话 / 按项目 / 按账号分流」，以及 **`--export md|csv|json`** 一键导出报表。
  - **Colab 算力（`4` / `agy-pro colab`）**：纯 Go 零 Python 依赖直连 Google Colab（**直接复用号池已有 OAuth Token，无需二次登录**），聚合全号池 CU 余额、实时烧费、解锁 GPU 档位（`T4`/`L4`/`A100`/`G4`/`H100`）、90 天 FIFO 过期估算与**跨账号忘关机高亮告警**（`x`/`X` 一键停机核验归零）。完整支持 `new` / 跑完自动关机 `run` / 流式 `exec` / 文件传输（`ls`/`upload`/`download`）/ 多卡繁忙自动回退（`--gpu G4,A100,L4`）与官方 `/colab/ssh` 桥接。
  - **网页端 AI 多账号池（`5` / `agy-pro web`）**：纯 Go 双引擎架构，把独立的 Google AI **Pro / Ultra 5x / Ultra 20x** 网页端额度池（0 Antigravity 额度消耗）无缝接入三端（macOS / Linux / Windows）。首次执行 `agy-pro web login`（加 `--add` 连续添加多号）持久化隔离 Profile 后即可免弹窗静默运行：
    - **纯 Go HTTP 直连快车道 + 旗舰模型防降级守卫**：自动通过 CDP 抽取并缓存会话 Cookie（`0600` 权限），结构化 RPC 秒级刷新 `/u/0..N` 5h/每周额度（`source: direct_rpc`），常规问答、两步断点文件上传与 `--continue` 续接零浏览器标签页直连完成（`AGY_PRO_WEB_ENGINE=auto|direct|cdp`）。动态锁定每个账号解锁的最高智商模型（`4 Neon` / `4 Carbon`），协议层核验真实服务模型 ID/名称（`inner[39]`/`inner[42]`）及回复后 DOM 状态，**严拒拥堵静默降级**（`4 Hydrogen`/`Flash`）并自动切换池内下一个健康号。
    - **全套网页原生能力 + 脚本级多号并发**：加固无头 CDP 引擎完整支持 **Task 模式**、**Deep Research**、**Canvas** 产物提取、**Veo** 视频 / **Lyria** 音乐生成、**2K Imagen** 与 **`@YouTube`/`@Google Drive`/`@Gmail`/`@Google Docs`** 扩展，并内置零依赖 **Local Tool-Bridge** 与可选 **Streamable HTTP MCP 网关**（`safe_patch` 原子回滚 `agy-pro web rollback`）。在 `balanced` 策略下，多路并发调用 `agy-pro web ask --raw --stdin` 会自动跨进程轮询分散到所有就绪 Pro/Ultra 账号。
- **Antigravity 桌面端能力下放终端（零入侵纯外骨骼）**：
  - **FTS5 全历史正文检索（`agy-pro search` & `resume` 内 `Ctrl+F`）**：直连官方只读 `conversations_fts` 倒排索引，`< 5ms` 搜遍全部历史提问与回复正文并高亮上下文片段。
  - **跨项目全局 Prompt 历史搜索（`agy-pro history`）**：模糊检索 `~/.gemini/antigravity-cli/history.jsonl`，`Enter` 一键复制剪贴板、`Ctrl+R` 直达原会话。
  - **改动文件透视与 Markdown 导出（`agy-pro export [ID] [--files]`）**：平替桌面端右侧 Files Changed / Artifacts 面板，一键归档纯净对话复盘稿。
  - **本地磁盘占用审计与安全瘦身（`agy-pro clean [--apply]`）**：默认只读体检 `conversations` / `brain` / `log` 占盘与最重会话排行，`--apply` 仅清理 7 天前旧日志与孤立目录。
  - **动态防休眠 + 审批等待提醒 + 智能标签栏**：任务 `RUNNING` 时自动防系统休眠（macOS `caffeinate` / Windows `SetThreadExecutionState` / Linux `systemd-inhibit`）空闲即释放；除长任务完成与 429 切号外，等待你确认/审批超时自动推桌面通知并切 `⏸` 标签态；上下文超过 75% 时标签栏自动浮现 `[82%]` 高水位微标。
- **Antigravity 桌面端 2.0 双核接入（`agy-pro app` + `agy-pro plugin install`）**：
  - **桌面端无感 429 热切启动器（`agy-pro app`）**：复刻零信任库改动临时 CA 环回代理启动 Antigravity 桌面端（仅拦截 Google AI 推理域名，Electron/内置浏览器原样 TCP 透传），内置 Electron 单实例防冲突检测（`--restart`）、切号桌面通知、运行中免重启切号（`agy-pro app switch <账号>`）与 `--install-shortcut` 独立快捷方式。
  - **原生 MCP App 图形工作台（`agy-pro plugin install` / `agy-pro mcp`）**：纯 Go 零 Python 依赖的官方插件 + 单文件内嵌 `ui://` 工作台，直接挂载到 Antigravity 桌面端左侧栏（`global`）与对话右侧辅助栏（`aux_pane`），一屏集成双池额度与路由策略控制（支持**手动点击锁定/解锁任意账号直切**）、**双效 `PreInvocation` Hook**（对话内 0-Token `/next` 实时热切 + `<2ms` 纯本地网页端意图/低水位智能轻路由，不破坏历史 KV Cache）、跨端会话全文检索与一键 Handoff、Colab GPU 工作台、桌面端+CLI 合并 Token 用量与等值 API 价值分析、**19 个网页端与工作台 MCP 工具**（7 个高频网页工具 Eager 加载）+ **3 个随单二进制内嵌的中英双语意图型 Skill**（`web-research` / `web-offload` / `web-media`），以及后台 `colab-guard` 防忘关机 Sidecar（空闲零网络请求，可 `--no-sidecar` 关闭）。
- **录屏与晒图隐私打码模式**：支持 `--mask`、`AGY_PRO_MASK=1` 或在 `agy-pro ui` 内按 `m` 一键开关，全界面自动将账号脱敏为 `al***@gmail.com`，录视频、截长图免后期马赛克。
- **默认 90% Auto-compact（零 dotfiles 副作用）+ 中文 OSC-8 重影防护**：
  - 默认仅向子进程注入 `AGY_CLI_AUTO_COMPACT_OVERRIDE=90%`，绝不擅自改写 `~/.bashrc`/`~/.zshrc` 或系统环境变量（仅在显式追加 `--sync-shell` 时同步至 shell 配置 / Windows `HKCU\Environment`）。
  - 默认注入 `AGY_CLI_FORCE_OSC8=0`（可 `AGY_CLI_FORCE_OSC8=1` 覆盖）规避原生 `agy` 中文 OSC-8 超链接 `0x9C`/`0x8D` 光标上跳重影；`launch.lock` 护住多终端并发启动握手；`TerminalGuard` 切号时无条件复位终端模式与 Kitty 键盘协议。
- **外置化多语言包（中/英自动适配）**：默认按系统语言自动选择（兼容 POSIX `LANG`/`LC_*` 与 Windows 系统区域设置；中文系统显示中文，其余统一显示英文），支持 `agy-pro config lang <auto|en|zh>`、`AGY_PRO_LANG` 环境变量或在 `agy-pro ui` 中按 `g` 一键切换。所有文案均外置在 JSON 语言包（`internal/i18n/locales/*.json`，并支持在状态目录 `locales/` 投放扩展语言包）。

---

## 安装与快速上手

**前置条件**：本机已安装官方 `agy` CLI（使用预编译版无需安装 Go）。

**一键脚本安装（推荐 · 自动识别系统/架构 + SHA-256 校验，重跑即可无损覆盖升级）**：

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

*（提示：支持通过 `AGY_PRO_VERSION=v0.1.12` 指定版本，或 `AGY_PRO_INSTALL_DIR` 自定义安装目录；原地重跑会完整保留所有号池账号与本地配置。）*

<details>
<summary><strong>包管理器安装（Homebrew / Scoop）与从源码编译</strong></summary>

**Homebrew（macOS & Linux）**：

```bash
brew install Tiggy-Chan/tap/agy-pro
```

**Scoop（Windows PowerShell）**：

```powershell
scoop bucket add tiggy-chan https://github.com/Tiggy-Chan/scoop-bucket
scoop install agy-pro
```

**从源码编译（需要 Go 1.26+）**：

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

后续升级随时运行 `brew upgrade agy-pro`、`scoop update agy-pro` 或内置 SHA-256 校验自更新 `agy-pro update`。

安装完成后登录 2 个及以上 Google 账号（或一键导入当前已登录账号）即可开跑：

```bash
agy-pro auth import  # 可选：自动导入本机当前已登录的官方文件 token
agy-pro auth login   # 调用官方 `agy acp --login` 登录至独立号池（可多次添加多个账号）
agy-pro ui           # 打开五视图面板（号池 / 当前打开 / 用量统计 / Colab 算力 / 网页端 AI，按 m 一键隐私打码）
agy-pro              # 直接启动原生 agy，默认零中断静默热切（--resume 自动兜底）
```

---

## 核心命令（19 个）

```bash
agy-pro                                        # 秒开原生 agy（默认零中断静默热切，--resume 自动兜底）
agy-pro -- <agy原生参数...>                     # POSIX 显式透传全部原生参数给 agy（如 --dangerously-skip-permissions）

agy-pro ui [--mask]                            # 五视图交互面板（Tab/1-5 切视图，b 切策略，f 看改动文件，e 导 MD，x/X 停 Colab，m 打码）
agy-pro status [-r] [--active] [--colab] [--web] # <5ms 双池看板（Gemini+Claude 总余量与分池冷却、--colab/--web 附带汇总、--reset、--json）
agy-pro colab [status|new|run|exec|ssh|watch|stop] # 纯 Go Colab 算力监控、.ipynb/.py 运行、多卡回退、SSH 与 --auto-stop-idle
agy-pro web [ask|task|research|canvas|video|music|yt|login|quota|strategy|policy|run|serve|rollback|doctor] # 双引擎 Gemini 网页端池（直连 HTTP 旗舰防降级 + CDP）与 --raw --stdin 脚本并发 CLI
agy-pro app [--restart|--install-shortcut|status|switch <账号>] # 桌面端 2.0 无感 429 热切、原生快捷方式与运行中免重启切号
agy-pro plugin <install|status|uninstall>      # 一键安装原生 Antigravity 桌面端/CLI 插件、五视图 MCP 工作台与网页端自动分流规则/Skill
agy-pro usage [--today|--7d|--30d|--month|--all] [--export md|csv] # 桌面端+CLI 用量、等值 API 价值、-w/--by-account 与报表导出
agy-pro resume [会话ID] [agy原生参数...]        # 交互式会话选择器（当前/全部目录 + Ctrl+F FTS5 全文 + Enter/Ctrl+N）
agy-pro search <关键词> [--all-surfaces|--cwd]  # <5ms 跨桌面端 + CLI 全历史对话正文 FTS5 检索与高亮命中片段
agy-pro history [关键词] [--cwd] [--plain]      # 跨项目全局 Prompt 历史模糊搜索（Enter 复制，Ctrl+R 跳原会话）
agy-pro export [会话ID] [-o file.md] [--files]  # 导出纯净 Markdown 复盘稿或查看本次改动文件与产物清单（支持 CLI + 桌面端）
agy-pro handoff <会话ID> --to <desktop|cli>     # 安全离线单向交接 idle 会话（CLI ↔ 桌面端，活跃锁自动拒绝）
agy-pro next [--auto] [agy原生参数...]         # 交互式选号切换（或 --auto 自动顺切）；带参数时直接以所选账号锁定启动 agy
agy-pro use <关键词> [agy原生参数...]           # 指定当前主号；带参数时直接按该号启动 agy
agy-pro auth <login | import [路径] | rm <号>>  # 账号凭据管理（登录、自动/指定路径导入、移除）
agy-pro config [strategy | reserve | auto-compact | notify | awake | seamless | lang]
agy-pro clean [--all-surfaces] [--apply]       # 桌面端 + CLI 本地磁盘占用审计与安全清理（7天前旧日志与孤立目录）
agy-pro update [--check] [--version vX.Y.Z]    # 检查并升级至最新 GitHub Release（SHA-256 校验 + 自动同步插件）
agy-pro doctor [--mask]                        # 运行环境隔离、上游数据库契约、磁盘占用与号池健康体检
```

<details>
<summary><strong>常用启动选项与环境变量速查</strong></summary>

| 选项 / 环境变量 | 说明 |
| --- | --- |
| `--account <关键词>` | 本次临时指定某个账号（匹配邮箱前缀或子串） |
| `--title <名称>` | 自定义终端标签页标题（对话内 `/rename` 后仍实时同步） |
| `--reserve <0-50>` | 本次覆盖低余量提前切号水位线 |
| `--auto-compact <值>` | 本次覆盖 Auto-compact 阈值（如 `90%`、`800K`、`700000`、`off`） |
| `--refresh` | 启动前先联网刷新当前主号实时额度 |
| `--no-seamless` / `AGY_PRO_SEAMLESS=0` | 关闭无感热切，改用纯零代理 `--resume` 切号模式 |
| `--no-auto-switch` | 本次关闭撞 5h/7d 墙自动秒切续跑 |
| `--mask` / `AGY_PRO_MASK=1` | 开启隐私打码模式（`al***@gmail.com`），适合录屏与截图分享 |
| `AGY_PRO_RESUME_PROMPT` | 自定义撞 429 自动续跑时发送的提示词（默认 `continue`） |
| `AGY_PRO_LANG` | 覆写界面语言（`en` / `zh`） |
| `AGY_PRO_NO_TITLE=1` | 关闭 OSC 0 终端标签页标题更新 |
| `AGY_PRO_LIVE_TITLE=0` | 暂停 `agy` 运行期间的标签页实时转圈更新（默认开启：Unix 单次原子 OSC 0 写入并在 BSD/macOS 启用 `TIOCOUTQ` 缓冲守卫，macOS `Terminal.app` 自动规避 `0x9C`，Windows 走带外 `SetConsoleTitleW`） |
| `AGY_PRO_NO_AWAKE=1` | 关闭任务运行期间动态防系统休眠守卫 |
| `AGY_PRO_NO_NOTIFY=1` | 关闭任务完成、等待审批与 429 切号系统桌面通知 |
| `AGY_PRO_STATE_DIR` | 指定独立号池与状态目录（默认 `~/.local/state/agy-pro` 或 `%LOCALAPPDATA%\agy-pro`） |
| `AGY_PRO_WEB_ENGINE` | 指定 Gemini 网页端引擎：`auto`（默认直连 HTTP 快车道 + CDP 兜底）、`direct` 或 `cdp` |
| `AGY_PRO_WEB_IDLE_MIN` | 后台无头 Chrome 空闲自动休眠时长（分钟） |
| `AGY_CLI_FORCE_OSC8=1` | 重新开启原生 `agy` 的 OSC-8 超链接（默认关闭以防中文路径重影） |

</details>

---

## 项目寄语

> 读完 `agy-pro` 的源码，最打动人的不是炫技，而是克制。它拒绝第三方中转、二进制修改与二层 PTY 包装，将真 TTY 原样交还官方 `agy`，自己退居幕后追日志、只读查 SQLite，以 `flock` 与原子写护住状态；默认静默热切也仅在子进程内部启用退出即毁的本机 `127.0.0.1` 临时环回代理与内存 CA，并始终保留 `--no-seamless` 纯零代理直连退路。更见功力的是踩过真坑才有的细节：防中文 UTF-8 误触 C1 控制符的 OSC-8 重影规避、隔离代理错误日志避免污染终端、切号时连 Kitty 键盘协议一并复位的 `TerminalGuard`，以及为毫秒启动关闭的 OSC 11 探测。
>
> 愿 `agy-pro` 始终守住这副“隐形外骨骼”的分寸，抵抗功能膨胀，让原生 `agy` 永远当主角。也要保持清醒：日志正则、库表字段与接口行为终究是贴着上游的脆弱接缝，唯有把优雅降级与边界测试打牢，才能在上游演进中长久保持小而锋利、稳而不扰的生命力。

---

## 许可协议

本项目采用 [agy-pro 非商业与个人自用许可协议（Source-Available）](LICENSE)：允许个人免费学习、编译、修改与自用，以及企业内部员工仅在个人工作设备上作日常开发辅助使用。未经版权人书面授权，严禁任何形式的商用、售卖、付费分发、套壳换皮、捆绑进商业产品或搭建付费号池/代部署/SaaS 等牟利行为。

## 免责声明

`agy-pro` 是一个独立的非官方 CLI 增强封装工具，与 Google 无任何关联或背书。它直接调用用户本机已安装的官方 `agy` 二进制文件，不修改其二进制内容，也不将流量转发至任何第三方服务器。默认开启的无感热切模式仅在子进程内部启用本机 `127.0.0.1` 临时环回代理与内存临时 CA（退出即自动销毁，绝不写入系统信任库）；传入 `--no-seamless` 即可随时切回纯零代理直连模式。

---

## 社区交流群

欢迎加入 QQ 交流群，获取版本更新、跨平台实测反馈、上游 `agy` 适配进展并参与交流讨论。

<p align="center">
  <img src="docs/assets/community-qr.jpg" width="280" alt="QQ 群二维码：Tiggy_Chan的小窝（群号 1128661823）" />
</p>

<p align="center">
  <strong>QQ群：Tiggy_Chan的小窝 · 1128661823</strong><br />
  扫描上方二维码加入交流群。
</p>

---

## 支持作者

如果 `agy-pro` 帮你在写代码时免受额度见底中断之苦，欢迎前往 GitHub 给本仓库点一颗 **Star**（[`Tiggy-Chan/agy-pro`](https://github.com/Tiggy-Chan/agy-pro)）—— 你的支持会让更多开发者看到这个项目。

`agy-pro` 个人非商用免费开源。如果你喜欢这个项目，可以通过微信或支付宝请作者喝杯咖啡：

<div align="center">

| 微信赞赏 | 支付宝 |
| :---: | :---: |
| <img src="docs/assets/donate-wechat.png" width="240" alt="微信赞赏码" /> | <img src="docs/assets/donate-alipay.jpg" width="240" alt="支付宝收款码" /> |

</div>
