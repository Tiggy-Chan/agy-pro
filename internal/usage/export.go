package usage

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/ui"
)

// FormatReportMarkdown renders a clean, self-contained Markdown report with token stats,
// estimated equivalent API value, cache savings, per-model / per-project / per-account breakdowns.
func FormatReportMarkdown(rep Report, accts []AccountDispatchRow, surfaceLabel string, masked bool) string {
	var b strings.Builder
	period := rep.WindowLabel()
	if surfaceLabel == "" {
		surfaceLabel = "Desktop + CLI"
	}
	b.WriteString(fmt.Sprintf("# agy-pro Token Usage & Value Report (%s)\n\n", period))
	b.WriteString(fmt.Sprintf("- **Generated:** %s\n", time.Now().Format("2006-01-02 15:04:05")))
	b.WriteString(fmt.Sprintf("- **Surfaces:** %s\n", surfaceLabel))
	b.WriteString(fmt.Sprintf("- **Total Tokens:** %s (%d calls across %d sessions)\n", FmtTokens(rep.Total.TotalTokens()), rep.Total.Calls, rep.ActiveConvs))
	b.WriteString(fmt.Sprintf("- **Est. Equivalent API Value:** **%s** (Cache saved ~%s · %.1f%% cache hit)\n",
		FmtUSD(rep.Total.CostUSD), FmtUSD(rep.Total.CacheSavedUSD), rep.Total.CacheHitPct()))
	b.WriteString(fmt.Sprintf("- **Breakdown:** Input %s · Cache Read %s · Cache Write %s · Output %s (Thinking %.0f%%)\n",
		FmtTokens(rep.Total.Input), FmtTokens(rep.Total.CacheRead), FmtTokens(rep.Total.CacheWrite),
		FmtTokens(rep.Total.Output), rep.Total.ThinkingPct()))
	if rep.Total.Calls > 0 {
		pct150 := float64(rep.Health.Calls150k) * 100.0 / float64(rep.Total.Calls)
		pct300 := float64(rep.Health.Calls300k) * 100.0 / float64(rep.Total.Calls)
		b.WriteString(fmt.Sprintf("- **Context & Cache Health:** Peak %s · `>=150k` %.0f%% (%d) · `>=300k` %.0f%% (%d) · Cache misses (<50%% @ >=25k): %d · Media `>=180k`: %d turns (%d sessions)\n\n",
			FmtTokens(rep.Health.PeakContext), pct150, rep.Health.Calls150k, pct300, rep.Health.Calls300k,
			rep.Health.CacheMissCalls, rep.Health.MediaHighCtxCalls, rep.Health.MediaHighCtxConvs))
	} else {
		b.WriteByte('\n')
	}

	if len(rep.ByModel) > 0 {
		b.WriteString("## By Model\n\n")
		b.WriteString("| Model | Calls | Total Tokens | Input | Cache Read | Hit% | Output | Est. API Value |\n")
		b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		for _, m := range rep.ByModel {
			b.WriteString(fmt.Sprintf("| `%s` | %d | %s | %s | %s | %.1f%% | %s | %s |\n",
				escapeMDCell(m.Model), m.Stats.Calls, FmtTokens(m.Stats.TotalTokens()),
				FmtTokens(m.Stats.Input), FmtTokens(m.Stats.CacheRead), m.Stats.CacheHitPct(),
				FmtTokens(m.Stats.Output), FmtUSD(m.Stats.CostUSD)))
		}
		b.WriteByte('\n')
	}

	if len(rep.ByWorkspace) > 0 {
		b.WriteString("## By Project / Workspace\n\n")
		b.WriteString("| Workspace | Sessions | Calls | Total Tokens | Hit% | Output | Est. API Value |\n")
		b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		for _, w := range rep.ByWorkspace {
			b.WriteString(fmt.Sprintf("| `%s` | %d | %d | %s | %.1f%% | %s | %s |\n",
				escapeMDCell(w.Workspace), w.Sessions, w.Stats.Calls, FmtTokens(w.Stats.TotalTokens()),
				w.Stats.CacheHitPct(), FmtTokens(w.Stats.Output), FmtUSD(w.Stats.CostUSD)))
		}
		b.WriteByte('\n')
	}

	if len(accts) > 0 {
		b.WriteString("## By Account (Seamless Proxy Dispatch)\n\n")
		b.WriteString("| Account | Routed Calls | Share | Gemini | Claude/GPT | 429 Failovers |\n")
		b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")
		for _, a := range accts {
			b.WriteString(fmt.Sprintf("| `%s` | %d | %.1f%% | %d | %d | %d |\n",
				escapeMDCell(ui.DisplayEmail(a.Email, masked)), a.TotalCalls, a.SharePct,
				a.GeminiCalls, a.ClaudeCalls, a.FailoversOut))
		}
		b.WriteByte('\n')
	}

	if len(rep.Daily) > 0 {
		b.WriteString("## Daily Trend\n\n")
		b.WriteString("| Date | Calls | Tokens | Est. API Value |\n")
		b.WriteString("| --- | ---: | ---: | ---: |\n")
		for _, d := range rep.Daily {
			b.WriteString(fmt.Sprintf("| %s | %d | %s | %s |\n", d.Date, d.Calls, FmtTokens(d.Tokens), FmtUSD(d.CostUSD)))
		}
		b.WriteByte('\n')
	}

	b.WriteString("> _Note: Equivalent API USD values are conservative local estimates based on public reference per-1M token list prices and strictly read-only local SQLite telemetry._\n")
	return b.String()
}

// FormatReportCSV renders a tidy multi-section UTF-8 CSV report suitable for spreadsheets / BI.
func FormatReportCSV(rep Report, accts []AccountDispatchRow, masked bool) (string, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	header := []string{
		"section", "name", "sessions", "calls",
		"total_tokens", "input_tokens", "cache_read_tokens", "cache_write_tokens",
		"output_tokens", "thinking_tokens", "cache_hit_pct", "est_cost_usd", "cache_saved_usd",
		"share_pct", "gemini_calls", "claude_calls", "failovers_out",
	}
	if err := w.Write(header); err != nil {
		return "", err
	}
	writeBucket := func(section, name string, sess int, s BucketStats) error {
		return w.Write([]string{
			section,
			name,
			fmt.Sprintf("%d", sess),
			fmt.Sprintf("%d", s.Calls),
			fmt.Sprintf("%d", s.TotalTokens()),
			fmt.Sprintf("%d", s.Input),
			fmt.Sprintf("%d", s.CacheRead),
			fmt.Sprintf("%d", s.CacheWrite),
			fmt.Sprintf("%d", s.Output),
			fmt.Sprintf("%d", s.Thinking),
			fmt.Sprintf("%.2f", s.CacheHitPct()),
			fmt.Sprintf("%.4f", s.CostUSD),
			fmt.Sprintf("%.4f", s.CacheSavedUSD),
			"", "", "", "",
		})
	}

	if err := writeBucket("summary", rep.WindowLabel(), rep.ActiveConvs, rep.Total); err != nil {
		return "", err
	}
	for _, m := range rep.ByModel {
		if err := writeBucket("model", m.Model, 0, m.Stats); err != nil {
			return "", err
		}
	}
	for _, ws := range rep.ByWorkspace {
		if err := writeBucket("workspace", ws.Workspace, ws.Sessions, ws.Stats); err != nil {
			return "", err
		}
	}
	for _, s := range rep.BySession {
		if err := writeBucket("session", s.ConvID+" "+s.Title, 1, s.Stats); err != nil {
			return "", err
		}
	}
	for _, d := range rep.Daily {
		if err := w.Write([]string{
			"daily", d.Date, "0", fmt.Sprintf("%d", d.Calls),
			fmt.Sprintf("%d", d.Tokens), "0", "0", "0", "0", "0", "0.00",
			fmt.Sprintf("%.4f", d.CostUSD), "0.0000",
			"", "", "", "",
		}); err != nil {
			return "", err
		}
	}
	for _, a := range accts {
		if err := w.Write([]string{
			"account", ui.DisplayEmail(a.Email, masked), "0", fmt.Sprintf("%d", a.TotalCalls),
			"0", "0", "0", "0", "0", "0", "0.00",
			"0.0000", "0.0000",
			fmt.Sprintf("%.2f", a.SharePct),
			fmt.Sprintf("%d", a.GeminiCalls),
			fmt.Sprintf("%d", a.ClaudeCalls),
			fmt.Sprintf("%d", a.FailoversOut),
		}); err != nil {
			return "", err
		}
	}
	w.Flush()
	return buf.String(), w.Error()
}

func escapeMDCell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}
