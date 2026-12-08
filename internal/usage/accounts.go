package usage

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const AccountDispatchFileName = "account_dispatch.jsonl"

// DispatchEvent records one locally routed inference RPC served through agy-pro's seamless proxy.
type DispatchEvent struct {
	TS    int64  `json:"ts"`
	Email string `json:"email"`
	Pool  string `json:"pool,omitempty"`
	Model string `json:"model,omitempty"`
}

// AccountDispatchRow summarizes local per-account request routing over a selected time window.
type AccountDispatchRow struct {
	Email        string    `json:"email"`
	TotalCalls   int       `json:"total_calls"`
	GeminiCalls  int       `json:"gemini_calls"`
	ClaudeCalls  int       `json:"claude_calls"`
	OtherCalls   int       `json:"other_calls"`
	FailoversOut int       `json:"failovers_out"`
	SharePct     float64   `json:"share_pct"`
	LastAt       time.Time `json:"last_at,omitempty"`
}

var dispatchWriteMu sync.Mutex

// AppendDispatchEvent appends a lightweight local-only JSONL record to stateDir/account_dispatch.jsonl.
// Never performs network calls and silently ignores errors so proxy throughput is unaffected.
func AppendDispatchEvent(stateDir string, ev DispatchEvent) {
	if strings.TrimSpace(stateDir) == "" || strings.TrimSpace(ev.Email) == "" {
		return
	}
	if ev.TS <= 0 {
		ev.TS = time.Now().Unix()
	}
	ev.Email = strings.ToLower(strings.TrimSpace(ev.Email))
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	dispatchWriteMu.Lock()
	defer dispatchWriteMu.Unlock()

	p := filepath.Join(stateDir, AccountDispatchFileName)
	// Soft cap at 8 MiB: remove existing backup first so rotation also succeeds on Windows
	if info, err := os.Stat(p); err == nil && info.Size() > 8<<20 {
		_ = os.Remove(p + ".1")
		_ = os.Rename(p, p+".1")
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(raw)
	_ = f.Close()
}

var (
	reLogRPC    = regexp.MustCompile(`^\[(\d{2}:\d{2}:\d{2})(?:\.\d+)?\]\s+RPC\s+\S+\s+acct=([^\s]+)\s+http=(\d+)\s+grpc="([^"]*)"`)
	reLogSwitch = regexp.MustCompile(`^\[(\d{2}:\d{2}:\d{2})(?:\.\d+)?\]\s+SEAMLESS SWITCH\s+([^\s]+)\s+->\s+([^\s]+)`)
)

func isInferenceLogLine(line string) bool {
	low := strings.ToLower(line)
	return strings.Contains(low, "generatecontent") ||
		strings.Contains(low, "predictionservice") ||
		strings.Contains(low, "streamgenerate") ||
		strings.Contains(low, "predict")
}

// ScanAccountDispatch aggregates per-account routing stats from local stateDir/account_dispatch.jsonl
// and supplements with any existing logs/*seamless-*.log files for retroactive attribution.
func ScanAccountDispatch(stateDir, logsDir string, w Window, now time.Time) []AccountDispatchRow {
	if now.IsZero() {
		now = time.Now()
	}
	sinceUnix, untilUnix := boundsForWindow(w, now)
	byAcct := map[string]*AccountDispatchRow{}
	ensure := func(email string) *AccountDispatchRow {
		e := strings.ToLower(strings.TrimSpace(email))
		if e == "" {
			return nil
		}
		r := byAcct[e]
		if r == nil {
			r = &AccountDispatchRow{Email: e}
			byAcct[e] = r
		}
		return r
	}

	var ledgerMinTS int64
	// 1. Structured local ledger (account_dispatch.jsonl + rotated .1)
	if strings.TrimSpace(stateDir) != "" {
		for _, name := range []string{AccountDispatchFileName + ".1", AccountDispatchFileName} {
			p := filepath.Join(stateDir, name)
			f, err := os.Open(p)
			if err != nil {
				continue
			}
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 32<<10), 1<<20)
			for sc.Scan() {
				var ev DispatchEvent
				if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Email == "" {
					continue
				}
				if ev.TS > 0 && (ledgerMinTS == 0 || ev.TS < ledgerMinTS) {
					ledgerMinTS = ev.TS
				}
				if sinceUnix > 0 && ev.TS < sinceUnix {
					continue
				}
				if untilUnix > 0 && ev.TS >= untilUnix {
					continue
				}
				r := ensure(ev.Email)
				if r == nil {
					continue
				}
				r.TotalCalls++
				switch strings.ToLower(ev.Pool) {
				case "gemini":
					r.GeminiCalls++
				case "claude":
					r.ClaudeCalls++
				default:
					r.OtherCalls++
				}
				if ts := time.Unix(ev.TS, 0); ts.After(r.LastAt) {
					r.LastAt = ts
				}
			}
			_ = f.Close()
		}
	}

	// 2. Retroactive read-only scan of existing local seamless logs for events predating the ledger
	//    (and always extract SEAMLESS SWITCH failover counts).
	if strings.TrimSpace(logsDir) != "" {
		if entries, err := os.ReadDir(logsDir); err == nil {
			loc := now.Location()
			for _, ent := range entries {
				if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".log") {
					continue
				}
				if !strings.HasPrefix(ent.Name(), "seamless-") && !strings.HasPrefix(ent.Name(), "desktop-seamless-") {
					continue
				}
				info, err := ent.Info()
				if err != nil {
					continue
				}
				mod := info.ModTime().In(loc)
				if sinceUnix > 0 && mod.Unix() < sinceUnix-86400 {
					continue
				}
				f, err := os.Open(filepath.Join(logsDir, ent.Name()))
				if err != nil {
					continue
				}
				baseDate := time.Date(mod.Year(), mod.Month(), mod.Day(), 0, 0, 0, 0, loc)
				sc := bufio.NewScanner(f)
				sc.Buffer(make([]byte, 32<<10), 1<<20)
				for sc.Scan() {
					line := sc.Text()
					if m := reLogSwitch.FindStringSubmatch(line); m != nil {
						ts := combineDateAndHMS(baseDate, m[1], mod)
						u := ts.Unix()
						if (sinceUnix == 0 || u >= sinceUnix) && (untilUnix == 0 || u < untilUnix) {
							if r := ensure(m[2]); r != nil {
								r.FailoversOut++
							}
						}
						continue
					}
					if !isInferenceLogLine(line) {
						continue
					}
					m := reLogRPC.FindStringSubmatch(line)
					if m == nil || m[3] != "200" || (m[4] != "" && m[4] != "0") {
						continue
					}
					ts := combineDateAndHMS(baseDate, m[1], mod)
					u := ts.Unix()
					// Avoid double-counting calls already captured in account_dispatch.jsonl
					if ledgerMinTS > 0 && u >= ledgerMinTS {
						continue
					}
					if (sinceUnix > 0 && u < sinceUnix) || (untilUnix > 0 && u >= untilUnix) {
						continue
					}
					if r := ensure(m[2]); r != nil {
						r.TotalCalls++
						r.OtherCalls++
						if ts.After(r.LastAt) {
							r.LastAt = ts
						}
					}
				}
				_ = f.Close()
			}
		}
	}

	var total int
	out := make([]AccountDispatchRow, 0, len(byAcct))
	for _, r := range byAcct {
		total += r.TotalCalls
		out = append(out, *r)
	}
	for i := range out {
		if total > 0 {
			out[i].SharePct = float64(out[i].TotalCalls) * 100.0 / float64(total)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalCalls != out[j].TotalCalls {
			return out[i].TotalCalls > out[j].TotalCalls
		}
		return out[i].Email < out[j].Email
	})
	return out
}

func combineDateAndHMS(baseDate time.Time, hms string, fileMod time.Time) time.Time {
	t, err := time.ParseInLocation("15:04:05", hms, baseDate.Location())
	if err != nil {
		return fileMod
	}
	cand := time.Date(baseDate.Year(), baseDate.Month(), baseDate.Day(), t.Hour(), t.Minute(), t.Second(), 0, baseDate.Location())
	// If log spanned midnight and entry clock is later than file mtime, it belongs to the previous day.
	if cand.After(fileMod.Add(5 * time.Minute)) {
		cand = cand.AddDate(0, 0, -1)
	}
	return cand
}
