package seamless

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultFailoverCooldownSec is the fallback cooldown (30m) when Google's 429 response
	// provides neither a quota reset timestamp nor a retryDelay / Retry-After hint.
	DefaultFailoverCooldownSec = 1800
	MinFailoverCooldownSec     = 15
	MaxFailoverCooldownSec     = 7 * 24 * 3600
	retrySafetyMarginSec       = 5
)

// RetryHint captures the parsed backoff / reset window extracted from an existing 429 or
// gRPC RESOURCE_EXHAUSTED response with zero extra outbound API requests.
type RetryHint struct {
	CooldownSec int
	Source      string
	ErrorReason string
}

var (
	reDayDuration  = regexp.MustCompile(`(?i)^\s*(?:(\d+)\s*d)?\s*(?:(\d+)\s*h)?\s*(?:(\d+)\s*m)?\s*(?:(\d+(?:\.\d+)?)\s*s)?\s*$`)
	reMillisInMsg  = regexp.MustCompile(`(?i)(?:resets?\s+in|retry\s+(?:in|after)|try\s+again\s+in)\s+(\d+(?:\.\d+)?)\s*(?:ms|milliseconds?)\b`)
	reResetsInMsg  = regexp.MustCompile(`(?i)(?:resets?\s+in|retry\s+(?:in|after)|try\s+again\s+in)\s+(?:(\d+)\s*d(?:ays?)?\b\s*)?(?:(\d+)\s*h(?:ours?|rs?)?\b\s*)?(?:(\d+)\s*m(?:in(?:ute)?s?)?\b\s*)?(?:(\d+(?:\.\d+)?)\s*s(?:ec(?:ond)?s?)?\b)?`)
	reRFC3339InMsg = regexp.MustCompile(`\b20\d{2}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\b`)
)

// ParseRetryHint extracts the most accurate cooldown duration from a 429 / gRPC 8 response
// (inspecting JSON google.rpc.ErrorInfo / RetryInfo, gRPC Grpc-Status-Details-Bin protobuf,
// HTTP Retry-After header, and human-readable error messages).
func ParseRetryHint(resp *http.Response, body []byte, grpcMsg string, now time.Time) RetryHint {
	if now.IsZero() {
		now = time.Now()
	}

	var quotaSec int
	var quotaSrc string
	var retrySec int
	var retrySrc string
	var errReason string

	recordQuota := func(sec int, src string) {
		if sec <= 0 {
			return
		}
		if sec > quotaSec {
			quotaSec = sec
			quotaSrc = src
		}
	}
	recordRetry := func(sec int, src string) {
		if sec <= 0 {
			return
		}
		if sec > retrySec {
			retrySec = sec
			retrySrc = src
		}
	}

	// 1. JSON body (google.rpc.Status / Code Assist / Gemini API error envelope)
	if len(body) > 0 {
		qSec, qSrc, rSec, rSrc, reason := parseJSON429(body, now)
		if reason != "" {
			errReason = reason
		}
		recordQuota(qSec, qSrc)
		recordRetry(rSec, rSrc)
	}

	// 2. gRPC Grpc-Status-Details-Bin (Trailer or Header: base64-encoded google.rpc.Status protobuf)
	if resp != nil {
		for _, rawBin := range []string{
			resp.Trailer.Get("Grpc-Status-Details-Bin"),
			resp.Header.Get("Grpc-Status-Details-Bin"),
		} {
			if strings.TrimSpace(rawBin) == "" {
				continue
			}
			qSec, qSrc, rSec, rSrc, reason := parseGrpcStatusDetailsBin(rawBin, now)
			if errReason == "" && reason != "" {
				errReason = reason
			}
			recordQuota(qSec, qSrc)
			recordRetry(rSec, rSrc)
		}

		// 3. Standard HTTP Retry-After header (integer delta-seconds or HTTP-date)
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			if sec, ok := parseRetryAfterHeader(ra, now); ok {
				recordRetry(sec, "retry-after")
			}
		}
	}

	// 4. Fallback text parsing on gRPC status message
	if strings.TrimSpace(grpcMsg) != "" {
		if sec, src := parseMessageResetHint(grpcMsg, now); sec > 0 {
			if src == "message-timestamp" {
				recordQuota(sec, src)
			} else {
				recordRetry(sec, src)
			}
		}
	}

	if quotaSec > 0 {
		return RetryHint{
			CooldownSec: clampHintCooldown(quotaSec + retrySafetyMarginSec),
			Source:      quotaSrc,
			ErrorReason: errReason,
		}
	}
	if retrySec > 0 {
		return RetryHint{
			CooldownSec: clampHintCooldown(retrySec + retrySafetyMarginSec),
			Source:      retrySrc,
			ErrorReason: errReason,
		}
	}
	return RetryHint{
		CooldownSec: DefaultFailoverCooldownSec,
		Source:      "default",
		ErrorReason: errReason,
	}
}

func clampHintCooldown(sec int) int {
	if sec < MinFailoverCooldownSec {
		return MinFailoverCooldownSec
	}
	if sec > MaxFailoverCooldownSec {
		return MaxFailoverCooldownSec
	}
	return sec
}

func parseJSON429(raw []byte, now time.Time) (quotaSec int, quotaSrc string, retrySec int, retrySrc string, reason string) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return 0, "", 0, "", ""
	}

	var envelopes []map[string]any
	if trimmed[0] == '[' {
		var arr []map[string]any
		if json.Unmarshal([]byte(trimmed), &arr) == nil {
			envelopes = arr
		}
	} else {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			envelopes = []map[string]any{obj}
		}
	}

	for _, env := range envelopes {
		errObj := env
		if inner, ok := env["error"].(map[string]any); ok {
			errObj = inner
		}
		if details, ok := errObj["details"].([]any); ok {
			for _, item := range details {
				dm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if r, ok := dm["reason"].(string); ok && strings.TrimSpace(r) != "" && reason == "" {
					reason = strings.TrimSpace(r)
				}
				// RetryInfo: {"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"45s"}
				for _, k := range []string{"retryDelay", "retry_delay"} {
					if v, exists := dm[k]; exists {
						if sec, ok := parseAnyDurationValue(v); ok && sec > retrySec {
							retrySec = sec
							retrySrc = "retryDelay"
						}
					}
				}
				// ErrorInfo.metadata: quotaResetTimeStamp / quotaResetDelay / resetTime / retryDelay
				if meta, ok := dm["metadata"].(map[string]any); ok {
					for mk, mv := range meta {
						sv, ok := mv.(string)
						if !ok || strings.TrimSpace(sv) == "" {
							continue
						}
						low := strings.ToLower(strings.TrimSpace(mk))
						switch low {
						case "quotaresettimestamp", "quota_reset_timestamp", "resettime", "reset_time", "quota_reset_time":
							if sec, ok := parseTimestampWaitSec(sv, now); ok && sec > quotaSec {
								quotaSec = sec
								quotaSrc = mk
							}
						case "quotaresetdelay", "quota_reset_delay", "resetdelay", "reset_delay":
							if sec, ok := parseFlexibleDurationSec(sv); ok && sec > quotaSec {
								quotaSec = sec
								quotaSrc = mk
							}
						case "retrydelay", "retry_delay":
							if sec, ok := parseFlexibleDurationSec(sv); ok && sec > retrySec {
								retrySec = sec
								retrySrc = mk
							}
						}
					}
				}
			}
		}
		if msg, ok := errObj["message"].(string); ok && strings.TrimSpace(msg) != "" {
			if sec, src := parseMessageResetHint(msg, now); sec > 0 {
				if src == "message-timestamp" {
					if sec > quotaSec {
						quotaSec = sec
						quotaSrc = src
					}
				} else if sec > retrySec {
					retrySec = sec
					retrySrc = src
				}
			}
		}
	}
	return quotaSec, quotaSrc, retrySec, retrySrc, reason
}

func safeSecondsInt(f float64) (int, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
		return 0, false
	}
	if f >= float64(MaxFailoverCooldownSec) {
		return MaxFailoverCooldownSec, true
	}
	return int(math.Ceil(f)), true
}

func parseAnyDurationValue(v any) (int, bool) {
	switch tv := v.(type) {
	case string:
		return parseFlexibleDurationSec(tv)
	case float64:
		return safeSecondsInt(tv)
	case map[string]any:
		// Protobuf JSON Duration object {"seconds": 120, "nanos": 0}
		var sec float64
		switch sv := tv["seconds"].(type) {
		case float64:
			sec = sv
		case string:
			sec, _ = strconv.ParseFloat(strings.TrimSpace(sv), 64)
		}
		if nv, ok := tv["nanos"].(float64); ok && nv > 0 {
			sec += nv / 1e9
		}
		return safeSecondsInt(sec)
	}
	return 0, false
}

func parseFlexibleDurationSec(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return safeSecondsInt(f)
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return safeSecondsInt(d.Seconds())
	}
	if m := reDayDuration.FindStringSubmatch(s); m != nil {
		if sec := matchPartsToSec(m[1], m[2], m[3], m[4]); sec > 0 {
			return sec, true
		}
	}
	return 0, false
}

func parseTimestampWaitSec(raw string, now time.Time) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, s); err == nil {
			return safeSecondsInt(ts.Sub(now).Seconds())
		}
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
		if n >= 1_500_000_000_000 {
			n /= 1000.0
		}
		if n >= 1_500_000_000 {
			return safeSecondsInt(n - float64(now.UnixNano())/1e9)
		}
	}
	return 0, false
}

func parseRetryAfterHeader(val string, now time.Time) (int, bool) {
	if sec, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && sec > 0 {
		return safeSecondsInt(float64(sec))
	}
	if ts, err := http.ParseTime(strings.TrimSpace(val)); err == nil {
		return safeSecondsInt(ts.Sub(now).Seconds())
	}
	return 0, false
}

func parseMessageResetHint(msg string, now time.Time) (int, string) {
	if m := reMillisInMsg.FindStringSubmatch(msg); m != nil {
		if ms, err := strconv.ParseFloat(m[1], 64); err == nil && ms > 0 {
			if sec, ok := safeSecondsInt(ms / 1000.0); ok {
				return sec, "message-duration"
			}
		}
	}
	if m := reResetsInMsg.FindStringSubmatch(msg); m != nil {
		if sec := matchPartsToSec(m[1], m[2], m[3], m[4]); sec > 0 {
			return sec, "message-duration"
		}
	}
	if tsStr := reRFC3339InMsg.FindString(msg); tsStr != "" {
		if sec, ok := parseTimestampWaitSec(tsStr, now); ok {
			return sec, "message-timestamp"
		}
	}
	return 0, ""
}

func matchPartsToSec(dStr, hStr, mStr, sStr string) int {
	var total float64
	if dStr != "" {
		if v, err := strconv.ParseFloat(dStr, 64); err == nil {
			total += v * 86400
		}
	}
	if hStr != "" {
		if v, err := strconv.ParseFloat(hStr, 64); err == nil {
			total += v * 3600
		}
	}
	if mStr != "" {
		if v, err := strconv.ParseFloat(mStr, 64); err == nil {
			total += v * 60
		}
	}
	if sStr != "" {
		if v, err := strconv.ParseFloat(sStr, 64); err == nil {
			total += v
		}
	}
	s, _ := safeSecondsInt(total)
	return s
}

func decodeBase64Flexible(s string) ([]byte, bool) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{
		base64.RawStdEncoding,
		base64.StdEncoding,
		base64.RawURLEncoding,
		base64.URLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) > 0 {
			return b, true
		}
	}
	return nil, false
}

func parseGrpcStatusDetailsBin(rawB64 string, now time.Time) (quotaSec int, quotaSrc string, retrySec int, retrySrc string, reason string) {
	bin, ok := decodeBase64Flexible(rawB64)
	if !ok {
		return 0, "", 0, "", ""
	}
	// google.rpc.Status: field 3 = repeated google.protobuf.Any details
	for _, f := range parseSimplePB(bin) {
		if f.num != 3 || f.wt != 2 {
			continue
		}
		var typeURL string
		var valBytes []byte
		for _, af := range parseSimplePB(f.bytes) {
			if af.num == 1 && af.wt == 2 {
				typeURL = string(af.bytes)
			} else if af.num == 2 && af.wt == 2 {
				valBytes = af.bytes
			}
		}
		if len(valBytes) == 0 {
			continue
		}
		switch {
		case strings.Contains(typeURL, "google.rpc.RetryInfo"):
			// field 1: google.protobuf.Duration retry_delay
			for _, rf := range parseSimplePB(valBytes) {
				if rf.num == 1 && rf.wt == 2 {
					var sec float64
					for _, df := range parseSimplePB(rf.bytes) {
						if df.num == 1 && df.wt == 0 {
							sec += float64(int64(df.varint))
						} else if df.num == 2 && df.wt == 0 {
							sec += float64(int64(df.varint)) / 1e9
						}
					}
					if s, ok := safeSecondsInt(sec); ok && s > retrySec {
						retrySec = s
						retrySrc = "grpc-retryDelay"
					}
				}
			}
		case strings.Contains(typeURL, "google.rpc.ErrorInfo"):
			// field 1: reason, field 3: repeated map<string, string> metadata
			for _, ef := range parseSimplePB(valBytes) {
				if ef.num == 1 && ef.wt == 2 && reason == "" {
					reason = strings.TrimSpace(string(ef.bytes))
				}
				if ef.num == 3 && ef.wt == 2 {
					var mk, mv string
					for _, mf := range parseSimplePB(ef.bytes) {
						if mf.num == 1 && mf.wt == 2 {
							mk = string(mf.bytes)
						} else if mf.num == 2 && mf.wt == 2 {
							mv = string(mf.bytes)
						}
					}
					low := strings.ToLower(strings.TrimSpace(mk))
					switch low {
					case "quotaresettimestamp", "quota_reset_timestamp", "resettime", "reset_time", "quota_reset_time":
						if s, ok := parseTimestampWaitSec(mv, now); ok && s > quotaSec {
							quotaSec = s
							quotaSrc = "grpc-" + mk
						}
					case "quotaresetdelay", "quota_reset_delay", "resetdelay", "reset_delay":
						if s, ok := parseFlexibleDurationSec(mv); ok && s > quotaSec {
							quotaSec = s
							quotaSrc = "grpc-" + mk
						}
					case "retrydelay", "retry_delay":
						if s, ok := parseFlexibleDurationSec(mv); ok && s > retrySec {
							retrySec = s
							retrySrc = "grpc-" + mk
						}
					}
				}
			}
		}
	}
	return quotaSec, quotaSrc, retrySec, retrySrc, reason
}

type simplePBField struct {
	num    uint64
	wt     uint64
	varint uint64
	bytes  []byte
}

func readPBVarint(b []byte) (uint64, int) {
	var x uint64
	var s uint
	for i, c := range b {
		if i == 10 {
			return 0, 0
		}
		if c < 0x80 {
			return x | uint64(c)<<s, i + 1
		}
		x |= uint64(c&0x7f) << s
		s += 7
	}
	return 0, 0
}

func parseSimplePB(b []byte) []simplePBField {
	var out []simplePBField
	for len(b) > 0 {
		tag, n := readPBVarint(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		num, wt := tag>>3, tag&7
		if num == 0 {
			break
		}
		f := simplePBField{num: num, wt: wt}
		switch wt {
		case 0:
			v, m := readPBVarint(b)
			if m <= 0 {
				return out
			}
			f.varint = v
			b = b[m:]
		case 1:
			if len(b) < 8 {
				return out
			}
			b = b[8:]
		case 2:
			l, m := readPBVarint(b)
			if m <= 0 || l > uint64(len(b[m:])) {
				return out
			}
			f.bytes = b[m : m+int(l)]
			b = b[m+int(l):]
		case 5:
			if len(b) < 4 {
				return out
			}
			b = b[4:]
		default:
			return out
		}
		out = append(out, f)
	}
	return out
}
