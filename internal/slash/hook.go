package slash

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/desktop"
	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

type CmdKind int

const (
	CmdNone CmdKind = iota
	CmdNext
)

type ParsedCommand struct {
	Kind CmdKind
	Args []string
}

type preInvocationInput struct {
	InvocationNum         int    `json:"invocationNum"`
	LastUserInput         string `json:"lastUserInput"`
	ModelName             string `json:"modelName"`
	ConversationID        string `json:"conversationId"`
	ArtifactDirectoryPath string `json:"artifactDirectoryPath"`
	TranscriptPath        string `json:"transcriptPath"`
	CWD                   string `json:"cwd"`
}

type hookResponse struct {
	InjectSteps         []hookStep `json:"injectSteps,omitempty"`
	TerminationBehavior string     `json:"terminationBehavior,omitempty"`
}

type hookStep struct {
	SystemMessage *hookSystemMessage `json:"systemMessage,omitempty"`
	ErrorMessage  *hookErrorMessage  `json:"errorMessage,omitempty"`
}

type hookSystemMessage struct {
	SystemMessage string         `json:"systemMessage"`
	Metadata      map[string]any `json:"metadata,omitempty"`
}

type hookErrorMessage struct {
	UserMessage string `json:"userMessage"`
}

// ParseCommand checks whether raw user input is an agy-pro in-session `/next` command
// (`/next`, `/next <keyword>`, `/agy-pro:next`, `/agy-next`).
// Multi-line prompts or normal prose mentioning `/next` mid-sentence never match.
func ParseCommand(raw string) ParsedCommand {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") {
		return ParsedCommand{}
	}
	if strings.ContainsAny(trimmed, "\r\n") {
		return ParsedCommand{}
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return ParsedCommand{}
	}
	head := strings.ToLower(fields[0])
	switch head {
	case "/next", "/agy-next", "/agy-pro:next":
		return ParsedCommand{Kind: CmdNext, Args: fields[1:]}
	default:
		return ParsedCommand{}
	}
}

func useMarkdownRender() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("AGY_PRO_HOOK_RENDER")))
	return v == "markdown" || v == "user_markdown"
}

// RunHook is the ultra-fast zero-IO entry point invoked by `agy-pro _hook`.
// On 99.9% of turns (invocationNum > 0 or non-/next prompts), it outputs `{}` and
// exits in <5ms without touching state.json or initializing i18n.
func RunHook(stateDir string, stdin io.Reader, stdout io.Writer) int {
	raw, err := io.ReadAll(io.LimitReader(stdin, 256<<10))
	if err != nil {
		writeHookJSON(stdout, hookResponse{})
		return 0
	}
	var in preInvocationInput
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &in) != nil {
		writeHookJSON(stdout, hookResponse{})
		return 0
	}
	if in.InvocationNum > 0 {
		writeHookJSON(stdout, hookResponse{})
		return 0
	}
	cmd := ParseCommand(in.LastUserInput)
	if cmd.Kind == CmdNone {
		if stateDir == "" {
			stateDir = os.Getenv("AGY_PRO_STATE_DIR")
		}
		if hint := buildWebRouteHint(stateDir, nil, in); hint != "" {
			writeHookJSON(stdout, hookResponse{
				InjectSteps: []hookStep{
					{SystemMessage: &hookSystemMessage{SystemMessage: hint}},
				},
			})
			return 0
		}
		writeHookJSON(stdout, hookResponse{})
		return 0
	}

	if stateDir == "" {
		stateDir = os.Getenv("AGY_PRO_STATE_DIR")
	}
	v := vault.New(stateDir)
	savedLang := ""
	if _, err := os.Stat(v.StateFile); err == nil {
		savedLang = v.LoadState().Language
	}
	i18n.Init(savedLang, v.StateDir)

	return handleNextCommand(v, in, cmd.Args, stdout)
}

// HandlePreInvocation executes the PreInvocation hook against an already-initialized Vault (used in tests).
func HandlePreInvocation(v *vault.Vault, stdin io.Reader, stdout io.Writer) int {
	raw, err := io.ReadAll(io.LimitReader(stdin, 256<<10))
	if err != nil {
		writeHookJSON(stdout, hookResponse{})
		return 0
	}
	var in preInvocationInput
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &in) != nil {
		writeHookJSON(stdout, hookResponse{})
		return 0
	}
	if in.InvocationNum > 0 {
		writeHookJSON(stdout, hookResponse{})
		return 0
	}
	cmd := ParseCommand(in.LastUserInput)
	if cmd.Kind == CmdNone {
		stateDir := ""
		if v != nil {
			stateDir = v.StateDir
		}
		if hint := buildWebRouteHint(stateDir, v, in); hint != "" {
			writeHookJSON(stdout, hookResponse{
				InjectSteps: []hookStep{
					{SystemMessage: &hookSystemMessage{SystemMessage: hint}},
				},
			})
			return 0
		}
		writeHookJSON(stdout, hookResponse{})
		return 0
	}
	return handleNextCommand(v, in, cmd.Args, stdout)
}

func handleNextCommand(v *vault.Vault, in preInvocationInput, args []string, stdout io.Writer) int {
	parsed := parseNextHookArgs(args)
	if parsed.showHelp {
		emitResponse(stdout, renderNextHelpPlain(), renderNextHelpMD())
		return 0
	}

	pool := parsed.pool
	if pool == router.PoolAny && in.ModelName != "" {
		pool = router.ClassifyModelPool(in.ModelName)
	}
	res := executeNext(v, in, parsed.target, pool, parsed.masked)
	emitResponse(stdout, formatNextPlain(v, res), formatNextMD(v, res))
	return 0
}

func emitResponse(stdout io.Writer, plain, md string) {
	if useMarkdownRender() {
		writeHookJSON(stdout, hookResponse{
			InjectSteps: []hookStep{
				{
					SystemMessage: &hookSystemMessage{
						SystemMessage: "",
						Metadata: map[string]any{
							"user_markdown": md,
						},
					},
				},
			},
			TerminationBehavior: "terminate",
		})
		return
	}
	writeHookJSON(stdout, hookResponse{
		InjectSteps: []hookStep{
			{
				ErrorMessage: &hookErrorMessage{
					UserMessage: strings.TrimRight(plain, "\n"),
				},
			},
		},
		TerminationBehavior: "terminate",
	})
}

func writeHookJSON(w io.Writer, resp hookResponse) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(resp)
}

type nextHookArgs struct {
	target   string
	pool     router.Pool
	masked   bool
	showHelp bool
}

func parseNextHookArgs(args []string) nextHookArgs {
	var out nextHookArgs
	maskFlag := false
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		low := strings.ToLower(a)
		switch {
		case low == "-h" || low == "--help" || low == "help":
			out.showHelp = true
		case low == "--mask" || low == "-m":
			maskFlag = true
		case low == "--pool" && i+1 < len(args):
			out.pool = parsePoolArg(args[i+1])
			i++
		case strings.HasPrefix(low, "--pool="):
			out.pool = parsePoolArg(strings.TrimPrefix(low, "--pool="))
		case !strings.HasPrefix(a, "-") && out.target == "":
			out.target = a
		}
	}
	out.masked = maskFlag || ui.MaskEnabled()
	return out
}

func parsePoolArg(raw string) router.Pool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "3p", "gpt":
		return router.PoolClaude
	case "gemini", "g":
		return router.PoolGemini
	default:
		return router.PoolAny
	}
}

func isDesktopSurface(in preInvocationInput) bool {
	for _, p := range []string{in.ArtifactDirectoryPath, in.TranscriptPath} {
		norm := strings.ToLower(filepath.ToSlash(strings.TrimSpace(p)))
		if norm == "" {
			continue
		}
		if strings.Contains(norm, "/.gemini/antigravity/") &&
			!strings.Contains(norm, "/.gemini/antigravity-cli/") &&
			!strings.Contains(norm, "/.gemini/antigravity-ide/") {
			return true
		}
	}
	return false
}

type ctrlSwitchResp struct {
	OldEmail    string `json:"old_email"`
	NewEmail    string `json:"new_email"`
	PinnedEmail string `json:"pinned_email"`
	Locked      bool   `json:"locked"`
	Mode        string `json:"mode"`
	Switches    int    `json:"switches"`
	Error       string `json:"error"`
}

func directLoopbackClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil, // Always connect directly to 127.0.0.1 control endpoint
		},
	}
}

func callLiveCtrlSwitch(target string, pool router.Pool) (*ctrlSwitchResp, bool, error) {
	ctrlURL := strings.TrimSpace(os.Getenv(vault.CtrlURLEnvKey))
	ctrlTok := strings.TrimSpace(os.Getenv(vault.CtrlTokenEnvKey))
	if ctrlURL == "" || ctrlTok == "" {
		return nil, false, nil
	}
	payload, _ := json.Marshal(map[string]any{
		"target": target,
		"pool":   string(pool),
		"reason": "manual-slash-next",
	})
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(ctrlURL, "/")+"/_agy_pro/switch", bytes.NewReader(payload))
	if err != nil {
		return nil, true, err
	}
	req.Header.Set("Authorization", "Bearer "+ctrlTok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := directLoopbackClient(28 * time.Second).Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	var out ctrlSwitchResp
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != http.StatusOK {
		msg := out.Error
		if msg == "" {
			msg = fmt.Sprintf("control API HTTP %d", resp.StatusCode)
		}
		return &out, true, fmt.Errorf("%s", msg)
	}
	return &out, true, nil
}

type nextResult struct {
	live      bool
	desktop   bool
	locked    bool
	oldEmail  string
	newEmail  string
	pool      router.Pool
	reserve   float64
	masked    bool
	ctxTokens int
	errMsg    string
}

// HighContextWarnTokens is the context-size threshold (200k tokens) above which switching
// accounts invalidates the prompt cache and triggers a heavy cold-prefill on the new account.
const HighContextWarnTokens = 200_000

// ReadLatestContextTokens inspects the tail of a session transcript.jsonl (at most 128 KiB)
// and returns the most recent PLANNER_RESPONSE total context size (input_tokens + cache_read_tokens).
func ReadLatestContextTokens(transcriptPath string) int {
	p := strings.TrimSpace(transcriptPath)
	if p == "" {
		return 0
	}
	f, err := os.Open(p)
	if err != nil {
		return 0
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return 0
	}
	const tailMax = 128 * 1024
	offset := int64(0)
	if info.Size() > tailMax {
		offset = info.Size() - tailMax
	}
	buf := make([]byte, info.Size()-offset)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0
	}
	lines := strings.Split(string(buf[:n]), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		ln := strings.TrimSpace(lines[i])
		if ln == "" || !strings.Contains(ln, `"PLANNER_RESPONSE"`) {
			continue
		}
		var rec struct {
			Type            string `json:"type"`
			InputTokens     int    `json:"input_tokens"`
			CacheReadTokens int    `json:"cache_read_tokens"`
		}
		if json.Unmarshal([]byte(ln), &rec) == nil && rec.Type == "PLANNER_RESPONSE" {
			total := rec.InputTokens + rec.CacheReadTokens
			if total > 0 {
				return total
			}
		}
	}
	return 0
}

func formatHighCtxWarning(ctxTokens int, md bool) string {
	if ctxTokens < HighContextWarnTokens {
		return ""
	}
	k := float64(ctxTokens) / 1000.0
	if isZH() {
		if md {
			return fmt.Sprintf("\n\n> ⚠️ **高上下文预警（约 %.0fk tokens）**：跨账号切换后 Prompt Cache 会失效，新账号首轮需冷启动重吞全部上下文。建议先 `/compact` 或新开会话承接，避免瞬间打穿新号 5h 额度。", k)
		}
		return fmt.Sprintf("\n⚠ 高上下文预警（约 %.0fk tokens）：跨号切换后 Prompt Cache 将失效，建议先 /compact 或新开会话承接，避免瞬间打穿新号 5h 额度。", k)
	}
	if md {
		return fmt.Sprintf("\n\n> ⚠️ **High-Context Warning (~%.0fk tokens)**: Prompt cache resets across accounts, so the next turn will cold-prefill the full context on the new account. Consider `/compact` or a fresh session first.", k)
	}
	return fmt.Sprintf("\n⚠ High-context warning (~%.0fk tokens): prompt cache resets across accounts; consider /compact or a fresh session first to avoid burning the new account's 5h quota.", k)
}

func executeNext(v *vault.Vault, in preInvocationInput, target string, pool router.Pool, masked bool) nextResult {
	st := v.LoadState()
	desktopSurf := isDesktopSurface(in)
	base := nextResult{
		desktop:   desktopSurf,
		pool:      pool,
		reserve:   st.ReservePct,
		masked:    masked,
		ctxTokens: ReadLatestContextTokens(in.TranscriptPath),
	}

	// 1. Fast path: per-session loopback control API (works for both `agy-pro` CLI & `agy-pro app` Desktop)
	if res, hasCtrl, err := callLiveCtrlSwitch(target, pool); hasCtrl {
		base.live = true
		if err != nil {
			base.errMsg = err.Error()
			return base
		}
		base.oldEmail = res.OldEmail
		base.newEmail = res.NewEmail
		base.locked = res.Locked
		return base
	}

	// 2. Desktop managed fallback: if Antigravity Desktop stripped custom env vars from hooks,
	// talk directly to the running `agy-pro app` ControlServer via desktop-live.json.
	if desktopSurf {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		prevEmail := st.Active
		if curLive, err := desktop.QueryLiveStatus(ctx, v.StateDir); err == nil && curLive != nil && curLive.ActiveEmail != "" {
			prevEmail = curLive.ActiveEmail
		}
		updated, err := desktop.RequestLiveNext(ctx, v.StateDir, target, pool, "manual-slash-next")
		if err == nil && updated != nil {
			base.live = true
			base.oldEmail = prevEmail
			base.newEmail = updated.ActiveEmail
			base.locked = updated.Locked
			return base
		}
		if err != nil && !errors.Is(err, desktop.ErrNoManagedSession) {
			base.live = true
			base.errMsg = err.Error()
			return base
		}
	}

	// 3. Fallback (--no-seamless CLI or standalone native agy / standalone Desktop):
	// update vault active account + active token file for next launch.
	accounts := v.ListAccounts()
	order := v.OrderedEmails(accounts, st)
	if len(order) == 0 {
		if isZH() {
			base.errMsg = "号池为空，请先运行 agy-pro auth login。"
		} else {
			base.errMsg = "Account pool is empty. Run `agy-pro auth login` first."
		}
		return base
	}

	now := float64(time.Now().UnixNano()) / 1e9
	quotas := quota.Effective(st, now)
	oldEmail := st.Active
	effPool := pool
	if effPool == router.PoolAny {
		effPool = router.PoolGemini
	}
	var nextEmail string
	locked := false

	if target == "" {
		nxt, msg := router.PickForPool(order, oldEmail, effPool, st, quotas, true, st.ReservePct, now)
		if nxt == "" || nxt == oldEmail {
			if isZH() {
				base.errMsg = fmt.Sprintf("没有其他可用账号（%s）", msg)
			} else {
				base.errMsg = fmt.Sprintf("No other available account (%s)", msg)
			}
			return base
		}
		nextEmail = nxt
	} else {
		q := strings.ToLower(strings.TrimSpace(target))
		var hits []string
		for _, e := range order {
			if e == q {
				hits = []string{e}
				break
			}
			if strings.Contains(e, q) {
				hits = append(hits, e)
			}
		}
		if len(hits) != 1 {
			if isZH() {
				base.errMsg = fmt.Sprintf("未唯一匹配到账号 %q（匹配 %d 个）", target, len(hits))
			} else {
				base.errMsg = fmt.Sprintf("Could not uniquely match %q (%d matches)", target, len(hits))
			}
			return base
		}
		nextEmail = hits[0]
		locked = true
	}

	_ = v.UpdateState(func(s *vault.State) {
		s.Active = nextEmail
		s.Order = order
		if locked {
			delete(s.Cooldowns, nextEmail)
			delete(s.PoolCooldowns, nextEmail)
		}
	})
	if acct := accounts[nextEmail]; acct != nil {
		_ = v.ActivateToken(acct)
	}
	base.oldEmail = oldEmail
	base.newEmail = nextEmail
	base.locked = locked
	return base
}

func isZH() bool {
	return i18n.Lang() == "zh"
}

func plainBar(used *float64, width int) string {
	if used == nil {
		return strings.Repeat("─", width) + "    -"
	}
	v := *used
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	filled := int(math.Round(v / 100.0 * float64(width)))
	if v > 0 && filled == 0 {
		filled = 1
	}
	if filled > width {
		filled = width
	}
	return fmt.Sprintf("%s%s %3.0f%%", strings.Repeat("━", filled), strings.Repeat("─", width-filled), v)
}

func formatAccountQuotaPlain(v *vault.Vault, email string, pool router.Pool) string {
	st := v.LoadState()
	now := float64(time.Now().UnixNano()) / 1e9
	q := quota.Effective(st, now)[email]
	if q == nil {
		return ""
	}
	if pool == router.PoolClaude && (q.C5Used != nil || q.C7Used != nil) {
		return fmt.Sprintf(" · Claude 5h %s · 7d %s", plainBar(q.C5Used, 5), plainBar(q.C7Used, 5))
	}
	return fmt.Sprintf(" · 5h %s · 7d %s", plainBar(q.H5Used, 5), plainBar(q.D7Used, 5))
}

func formatNextPlain(v *vault.Vault, r nextResult) string {
	if r.errMsg != "" {
		if isZH() {
			return fmt.Sprintf("agy-pro · 热切账号失败: %s", r.errMsg)
		}
		return fmt.Sprintf("agy-pro · Live account switch failed: %s", r.errMsg)
	}
	oldDisp := ui.DisplayEmail(r.oldEmail, r.masked)
	if oldDisp == "" {
		oldDisp = "-"
	}
	newDisp := ui.DisplayEmail(r.newEmail, r.masked)
	qNote := formatAccountQuotaPlain(v, r.newEmail, r.pool)
	lockTag := ""
	if r.locked {
		if isZH() {
			lockTag = " [已锁定]"
		} else {
			lockTag = " [locked]"
		}
	}
	metaTag := ""
	if r.reserve > 0 {
		metaTag = fmt.Sprintf(" (reserve %.0f%%)", r.reserve)
	}
	warn := formatHighCtxWarning(r.ctxTokens, false)
	if r.live {
		if isZH() {
			return fmt.Sprintf("agy-pro · ✓ 已在当前会话无感热切账号: %s → %s%s%s%s\n零中断立即生效，后续对话将直接使用新账号（0 Token）%s", oldDisp, newDisp, lockTag, qNote, metaTag, warn)
		}
		return fmt.Sprintf("agy-pro · ✓ Hot-swapped live session account: %s → %s%s%s%s\nActive immediately with zero interruption (0 tokens).%s", oldDisp, newDisp, lockTag, qNote, metaTag, warn)
	}
	if r.desktop {
		if isZH() {
			return fmt.Sprintf("agy-pro · ✓ 默认主号已切换: %s → %s%s\n当前桌面端未通过 agy-pro app 托管启动，无法热替换当前进程；请通过 agy-pro app 启动桌面端以启用对话内实时热切。", oldDisp, newDisp, qNote)
		}
		return fmt.Sprintf("agy-pro · ✓ Default active account switched: %s → %s%s\nDesktop is not managed by `agy-pro app`; launch Desktop via `agy-pro app` for live in-chat hot-swap.", oldDisp, newDisp, qNote)
	}
	if isZH() {
		return fmt.Sprintf("agy-pro · ✓ 默认主号已切换: %s → %s%s\n当前会话未处于 agy-pro seamless 热切代理中，将于下次启动生效（请使用 agy-pro 启动以启用对话内即时热切）。", oldDisp, newDisp, qNote)
	}
	return fmt.Sprintf("agy-pro · ✓ Default active account switched: %s → %s%s\nCurrent session is not running behind agy-pro's seamless proxy; takes effect on next launch.", oldDisp, newDisp, qNote)
}

func formatNextMD(v *vault.Vault, r nextResult) string {
	if r.errMsg != "" {
		if isZH() {
			return fmt.Sprintf("⚠️ **agy-pro** · 热切账号失败：%s", r.errMsg)
		}
		return fmt.Sprintf("⚠️ **agy-pro** · Live account switch failed: %s", r.errMsg)
	}
	oldDisp := ui.DisplayEmail(r.oldEmail, r.masked)
	if oldDisp == "" {
		oldDisp = "-"
	}
	newDisp := ui.DisplayEmail(r.newEmail, r.masked)
	qNote := formatAccountQuotaPlain(v, r.newEmail, r.pool)
	lockTag := ""
	if r.locked {
		if isZH() {
			lockTag = " · 🔒 **已锁定**"
		} else {
			lockTag = " · 🔒 **Locked**"
		}
	}
	warn := formatHighCtxWarning(r.ctxTokens, true)
	if r.live {
		if isZH() {
			return fmt.Sprintf("✓ **agy-pro** · 已在当前会话**无感热切账号**：`%s` → **`%s`**%s%s\n\n> 零中断立即生效，后续对话将直接使用新账号（0 Token）。%s", oldDisp, newDisp, lockTag, qNote, warn)
		}
		return fmt.Sprintf("✓ **agy-pro** · Hot-swapped live session account: `%s` → **`%s`**%s%s\n\n> Active immediately with zero interruption (0 tokens).%s", oldDisp, newDisp, lockTag, qNote, warn)
	}
	if r.desktop {
		if isZH() {
			return fmt.Sprintf("✓ **agy-pro** · 默认主号已切换：`%s` → **`%s`**%s\n\n> 当前桌面端未通过 `agy-pro app` 启动，请使用 `agy-pro app` 启动以启用实时热切。", oldDisp, newDisp, qNote)
		}
		return fmt.Sprintf("✓ **agy-pro** · Default active account switched: `%s` → **`%s`**%s\n\n> Launch Desktop via `agy-pro app` for live in-chat hot-swap.", oldDisp, newDisp, qNote)
	}
	if isZH() {
		return fmt.Sprintf("✓ **agy-pro** · 默认主号已切换：`%s` → **`%s`**%s\n\n> 当前会话未启用 seamless 代理，将于下次启动生效。", oldDisp, newDisp, qNote)
	}
	return fmt.Sprintf("✓ **agy-pro** · Default active account switched: `%s` → **`%s`**%s\n\n> Current session is not running behind agy-pro's seamless proxy; takes effect on next launch.", oldDisp, newDisp, qNote)
}

func renderNextHelpPlain() string {
	if isZH() {
		return strings.Join([]string{
			fmt.Sprintf("agy-pro v%s · /next 对话内热切命令（0 Token · 零重启）", vault.Version),
			strings.Repeat("─", 60),
			"  /next                  按当前策略与水位线热切到下一个有额度账号",
			"  /next <关键词>         热切并锁定到指定账号（支持邮箱片段）",
			"  /next --pool claude    按 Claude/GPT 池可用额度切到下一个账号",
			"  /next --mask           隐私打码显示邮箱",
		}, "\n")
	}
	return strings.Join([]string{
		fmt.Sprintf("agy-pro v%s · /next In-Session Hot-Swap (0 tokens · zero restart)", vault.Version),
		strings.Repeat("─", 64),
		"  /next                  Hot-swap to next eligible account (respects reserve)",
		"  /next <keyword>        Hot-swap & lock onto a matching account",
		"  /next --pool claude    Pick next account with available Claude/GPT quota",
		"  /next --mask           Mask email addresses in output",
	}, "\n")
}

func renderNextHelpMD() string {
	return "```\n" + renderNextHelpPlain() + "\n```\n"
}
