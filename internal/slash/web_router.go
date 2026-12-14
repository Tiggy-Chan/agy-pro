package slash

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tiggy-Chan/agy-pro/internal/quota"
	"github.com/Tiggy-Chan/agy-pro/internal/router"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

type webRouteMatch struct {
	Category string
	Tool     string
	Skill    string
	Hint     string
	Tier     string // "p0" (web-exclusive) | "p1" (daily offload)
}

// buildWebRouteHint performs a zero-network, <2ms local check on invocationNum==0 and returns
// a concise 1-line systemMessage nudge ONLY when:
//  1. A ready Gemini Web account exists with remaining 5h quota (>=10%) and policy != manual; AND
//  2. Either the user's prompt clearly matches a high-value Gemini Web capability (per policy),
//     OR local Antigravity active account 5h remaining quota is low (<20%) while web pool is healthy.
//
// Routine short local coding prompts return "" so normal turns incur zero noise.
func buildWebRouteHint(stateDir string, v *vault.Vault, in preInvocationInput) string {
	prompt := strings.TrimSpace(in.LastUserInput)
	if prompt == "" || strings.HasPrefix(prompt, "/") {
		return ""
	}
	if utf8.RuneCountInString(prompt) < 6 {
		return ""
	}

	ws := webagent.NewStore(stateDir)
	if _, err := os.Stat(ws.StatePath()); err != nil {
		return ""
	}
	wst := ws.LoadState()
	policy := webagent.EffectivePolicy(wst)
	if policy == webagent.PolicyManual {
		return ""
	}
	now := float64(time.Now().UnixNano()) / 1e9
	sum := webagent.SummarizePool(wst.Accounts, now)
	if sum.ReadyAccounts <= 0 {
		return ""
	}
	if sum.KnownCount > 0 && sum.H5Sum < 10 {
		return ""
	}

	lowLocalQuota := isLocalAGYQuotaLow(stateDir, v, in.ModelName, now)
	match := classifyWebRouteIntent(prompt, policy, lowLocalQuota)

	poolTag := fmt.Sprintf("%d ready", sum.ReadyAccounts)
	if sum.PaidAccounts > 0 {
		poolTag = fmt.Sprintf("%d Pro/Ultra", sum.PaidAccounts)
	}
	if sum.KnownCount > 0 {
		poolTag += fmt.Sprintf(", 5h Σ%.0f%%", sum.H5Sum)
	}

	if match != nil {
		return fmt.Sprintf(
			"[agy-pro web-router · %s · smartest model locked] Matches %s (%s): prefer calling %s directly (0 AGY quota; %s; fall back silently to native only on error).",
			poolTag, match.Category, match.Skill, match.Tool, match.Hint,
		)
	}

	// Quota-pressure nudge (debounced once per 10 minutes per conversation) when local AGY 5h < 20%
	// and Gemini Web pool has ample 5h capacity (>=50%).
	if (policy == webagent.PolicyAggressive || policy == webagent.PolicyQuotaGuard) &&
		lowLocalQuota && (sum.KnownCount == 0 || sum.H5Sum >= 50) &&
		!isRoutineLocalShortPrompt(prompt) {
		if shouldEmitDebouncedQuotaHint(in.ArtifactDirectoryPath, in.ConversationID, now) {
			return fmt.Sprintf(
				"[agy-pro web-router · %s] Local Antigravity 5h quota is low (<20%%) while Gemini Web pool has plenty of free quota: offload non-local research, code/diff reviews, large logs, or media analysis to `gemini_web_*` (0 AGY quota, smartest model locked).",
				poolTag,
			)
		}
	}
	return ""
}

func classifyWebRouteIntent(prompt, policy string, lowLocalQuota bool) *webRouteMatch {
	low := strings.ToLower(prompt)
	allowP1 := policy == webagent.PolicyAggressive || (policy == webagent.PolicyQuotaGuard && lowLocalQuota)

	// P0: Web-exclusive capabilities (active in balanced, quota-guard, aggressive).
	if containsAny(low, prompt,
		"youtube.com/", "youtu.be/", "@youtube", "youtube 视频", "youtube视频", "总结视频", "总结这个视频",
		"google drive", "@google drive", "@drive", "查 gmail", "搜 gmail", "@gmail", "google docs", "@google docs",
	) {
		return &webRouteMatch{
			Category: "Google Workspace / YouTube",
			Tool:     "`gemini_web_workspace`",
			Skill:    "web-media",
			Hint:     "pass matching extensions such as ['youtube'] / ['drive','docs'] / ['gmail']",
			Tier:     "p0",
		}
	}
	if containsAny(low, prompt,
		"deep research", "深度调研", "深度研究", "调研一下", "调研报告", "竞品对比", "竞品分析",
		"技术选型", "方案对比", "文献综述", "学术综述", "market research", "literature review", "compare architectures",
	) {
		return &webRouteMatch{
			Category: "Multi-Source Deep Research",
			Tool:     "`gemini_web_deep_research` (or `gemini_web_task`)",
			Skill:    "web-research",
			Hint:     "use wait:false + save_to for long reports",
			Tier:     "p0",
		}
	}
	if containsAny(low, prompt,
		"生成视频", "制作视频", "做个视频", "veo", "text-to-video", "image-to-video", "create video", "generate video",
	) {
		return &webRouteMatch{
			Category: "Veo Video Generation",
			Tool:     "`gemini_web_video`",
			Skill:    "web-media",
			Hint:     "set output_path + wait:false for async render",
			Tier:     "p0",
		}
	}
	if containsAny(low, prompt,
		"生成音乐", "制作音乐", "配乐", "做首歌", "lyria", "create music", "generate music", "soundtrack",
	) {
		return &webRouteMatch{
			Category: "Lyria Music Generation",
			Tool:     "`gemini_web_music`",
			Skill:    "web-media",
			Hint:     "set output_path to auto-download audio",
			Tier:     "p0",
		}
	}
	if containsAny(low, prompt,
		"分析视频", "分析音频", "分析这个视频", "分析这个音频", "看这个 pdf", "分析这个 pdf", "读这个 pdf",
		"多张截图", "批量截图", "ui 质检", "模拟器截图", "analyze video", "analyze audio", "analyze pdf",
		".mp4", ".mov", ".webm", ".wav", ".mp3", ".pdf",
	) {
		return &webRouteMatch{
			Category: "Multimodal Media / PDF / Multi-Screenshot QA",
			Tool:     "`gemini_web_analyze_media`",
			Skill:    "web-media",
			Hint:     "native upload avoids AGY multimodal cache cliff; iterate via continue_task",
			Tier:     "p0",
		}
	}

	if !allowP1 {
		return nil
	}

	// P1: High-frequency daily offload (active in aggressive, or quota-guard when local AGY <25%).
	if containsAny(low, prompt,
		"冷审", "二审", "独立 review", "第二视角", "换个视角", "审一下 diff", "审查 diff", "架构二审",
		"架构审计", "cold review", "second opinion", "pre-refactor audit", "code review",
	) {
		return &webRouteMatch{
			Category: "Independent Cold Review / Second Opinion",
			Tool:     "`gemini_web_ask` (with `files`)",
			Skill:    "web-offload",
			Hint:     "2-8s Direct HTTP fast path with smartest model locked",
			Tier:     "p1",
		}
	}
	if containsAny(low, prompt,
		"大日志", "压测报告", "压测分析", "崩溃堆栈", "全量统计", "批量分析", "批量语义", "语义归因",
		"语义甄别", "语义判断", "语义分析", "上下文语义", "语义标注", "语义打标", "语义分类",
		"逐条甄别", "逐条审阅", "逐条分析", "候选片段", "命中片段",
		"几千条", "几百条", "benchmark dump", "log root cause", "stress report", "semantic classification", "batch classify",
	) {
		return &webRouteMatch{
			Category: "Large Log / Bulk Semantic Analysis",
			Tool:     "`gemini_web_ask` (or parallel CLI `agy-pro web ask --raw --stdin`)",
			Skill:    "web-offload",
			Hint:     "2-8s Direct HTTP fast path; script-parallel across web Pro/Ultra pool",
			Tier:     "p1",
		}
	}
	if containsAny(low, prompt,
		"交互式 html", "html 原型", "交互式看板", "canvas 原型", "canvas prototype", "interactive html", "多维度 html", "多维度的html",
	) {
		return &webRouteMatch{
			Category: "Interactive HTML / Canvas Prototype",
			Tool:     "`gemini_web_canvas`",
			Skill:    "web-offload",
			Hint:     "pass save_to to extract full Canvas artifact straight to disk",
			Tier:     "p1",
		}
	}
	return nil
}

func containsAny(low, raw string, patterns ...string) bool {
	for _, p := range patterns {
		if strings.Contains(low, p) || strings.Contains(raw, p) {
			return true
		}
	}
	return false
}

func isRoutineLocalShortPrompt(prompt string) bool {
	if utf8.RuneCountInString(prompt) > 48 {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(prompt))
	for _, kw := range []string{"git ", "commit", "push", "pull", "build", "test", "编译", "提交", "部署", "继续", "好的", "开始", "ok", "yes"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isLocalAGYQuotaLow(stateDir string, v *vault.Vault, modelName string, now float64) bool {
	if v == nil {
		v = vault.New(stateDir)
	}
	if _, err := os.Stat(v.StateFile); err != nil {
		return false
	}
	st := v.LoadState()
	active := strings.TrimSpace(st.Active)
	if active == "" {
		return false
	}
	q := quota.Effective(st, now)[active]
	if q == nil {
		return false
	}
	pool := router.ClassifyModelPool(modelName)
	if pool == router.PoolClaude && q.C5Rem != nil {
		return *q.C5Rem < 20.0
	}
	if q.H5Rem != nil {
		return *q.H5Rem < 20.0
	}
	return false
}

type hookDebounceState struct {
	ConversationID string  `json:"conversation_id"`
	LastQuotaHint  float64 `json:"last_quota_hint"`
}

func shouldEmitDebouncedQuotaHint(artifactDir, convID string, now float64) bool {
	if strings.TrimSpace(artifactDir) == "" {
		return true
	}
	scratchDir := filepath.Join(artifactDir, "scratch")
	statePath := filepath.Join(scratchDir, ".agy_pro_web_router.json")
	var st hookDebounceState
	if raw, err := os.ReadFile(statePath); err == nil {
		if json.Unmarshal(raw, &st) == nil && st.ConversationID == convID && now-st.LastQuotaHint < 600 {
			return false
		}
	}
	_ = os.MkdirAll(scratchDir, 0o755)
	next := hookDebounceState{ConversationID: convID, LastQuotaHint: now}
	if b, err := json.Marshal(next); err == nil {
		_ = os.WriteFile(statePath, b, 0o600)
	}
	return true
}
