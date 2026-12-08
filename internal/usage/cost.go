package usage

import (
	"fmt"
	"math"
	"strings"
)

// ModelPrice represents reference public API list pricing (USD per 1M tokens) used solely
// to estimate the equivalent API value of local Antigravity token consumption.
type ModelPrice struct {
	Family         string  `json:"family"`
	InputPerM      float64 `json:"input_per_m"`
	CacheReadPerM  float64 `json:"cache_read_per_m"`
	CacheWritePerM float64 `json:"cache_write_per_m"`
	OutputPerM     float64 `json:"output_per_m"`
}

// LookupModelPrice maps a normalized Antigravity model ID to its conservative reference API rate.
func LookupModelPrice(model string) ModelPrice {
	m := strings.ToLower(strings.TrimSpace(model))
	m = strings.TrimPrefix(m, "agy-cli/")
	m = strings.TrimPrefix(m, "models/")

	switch {
	case strings.Contains(m, "claude") && strings.Contains(m, "opus"):
		if strings.Contains(m, "opus-4-0") || strings.Contains(m, "opus-4-1") || strings.Contains(m, "opus-4.0") || strings.Contains(m, "opus-4.1") || strings.Contains(m, "3-opus") {
			return ModelPrice{Family: "claude-opus-4", InputPerM: 15.00, CacheReadPerM: 1.50, CacheWritePerM: 18.75, OutputPerM: 75.00}
		}
		return ModelPrice{Family: "claude-opus", InputPerM: 5.00, CacheReadPerM: 0.50, CacheWritePerM: 6.25, OutputPerM: 25.00}
	case strings.Contains(m, "claude") && strings.Contains(m, "sonnet"):
		return ModelPrice{Family: "claude-sonnet", InputPerM: 3.00, CacheReadPerM: 0.30, CacheWritePerM: 3.75, OutputPerM: 15.00}
	case strings.Contains(m, "claude") && strings.Contains(m, "haiku"):
		return ModelPrice{Family: "claude-haiku", InputPerM: 0.80, CacheReadPerM: 0.08, CacheWritePerM: 1.00, OutputPerM: 4.00}
	case strings.Contains(m, "claude"):
		return ModelPrice{Family: "claude", InputPerM: 3.00, CacheReadPerM: 0.30, CacheWritePerM: 3.75, OutputPerM: 15.00}

	case strings.Contains(m, "flash-lite") || strings.Contains(m, "flash_lite"):
		return ModelPrice{Family: "gemini-flash-lite", InputPerM: 0.10, CacheReadPerM: 0.01, CacheWritePerM: 0.10, OutputPerM: 0.40}
	case strings.Contains(m, "flash"):
		return ModelPrice{Family: "gemini-flash", InputPerM: 0.30, CacheReadPerM: 0.03, CacheWritePerM: 0.30, OutputPerM: 2.50}
	case strings.Contains(m, "gemini"):
		return ModelPrice{Family: "gemini-pro", InputPerM: 1.25, CacheReadPerM: 0.125, CacheWritePerM: 1.25, OutputPerM: 10.00}

	case strings.Contains(m, "gpt-4o-mini"):
		return ModelPrice{Family: "gpt-4o-mini", InputPerM: 0.15, CacheReadPerM: 0.075, CacheWritePerM: 0.15, OutputPerM: 0.60}
	case strings.Contains(m, "gpt-5") || strings.Contains(m, "codex"):
		return ModelPrice{Family: "gpt-5", InputPerM: 1.25, CacheReadPerM: 0.125, CacheWritePerM: 1.25, OutputPerM: 10.00}
	case strings.Contains(m, "gpt-4"):
		return ModelPrice{Family: "gpt-4o", InputPerM: 2.50, CacheReadPerM: 1.25, CacheWritePerM: 2.50, OutputPerM: 10.00}
	case strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4"):
		return ModelPrice{Family: "openai-o", InputPerM: 2.00, CacheReadPerM: 0.50, CacheWritePerM: 2.00, OutputPerM: 8.00}
	default:
		return ModelPrice{Family: "default", InputPerM: 1.25, CacheReadPerM: 0.125, CacheWritePerM: 1.25, OutputPerM: 10.00}
	}
}

// EstimateCallCost returns (estimated equivalent API cost USD, estimated prompt cache savings USD)
// for a single LLM call. Note: Output already includes thinking tokens in Antigravity telemetry.
func EstimateCallCost(c CallRecord) (costUSD float64, cacheSavedUSD float64) {
	p := LookupModelPrice(c.Model)
	costUSD = (float64(c.Input)*p.InputPerM +
		float64(c.CacheRead)*p.CacheReadPerM +
		float64(c.CacheWrite)*p.CacheWritePerM +
		float64(c.Output)*p.OutputPerM) / 1e6
	if c.CacheRead > 0 && p.InputPerM > p.CacheReadPerM {
		cacheSavedUSD = float64(c.CacheRead) * (p.InputPerM - p.CacheReadPerM) / 1e6
	}
	return costUSD, cacheSavedUSD
}

// FmtUSD formats a USD amount compactly with thousands separators (e.g. "$0.00", "$18.42", "$1,245.80").
func FmtUSD(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return "$0.00"
	}
	if v < 0.01 {
		return fmt.Sprintf("$%.4f", v)
	}
	whole := int64(math.Floor(v + 1e-9))
	frac := int64(math.Round((v - float64(whole)) * 100))
	if frac >= 100 {
		whole++
		frac -= 100
	}
	wStr := fmt.Sprintf("%d", whole)
	if len(wStr) > 3 {
		var parts []string
		for len(wStr) > 3 {
			parts = append(parts, wStr[len(wStr)-3:])
			wStr = wStr[:len(wStr)-3]
		}
		parts = append(parts, wStr)
		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}
		wStr = strings.Join(parts, ",")
	}
	return fmt.Sprintf("$%s.%02d", wStr, frac)
}
