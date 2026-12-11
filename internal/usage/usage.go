package usage

import (
	"bufio"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

type RangeKind int

const (
	RangeToday RangeKind = iota
	Range7Days
	Range30Days
	RangeMonth
	RangeAll
	RangeCustom
)

func (r RangeKind) Code() string {
	switch r {
	case RangeToday:
		return "today"
	case Range7Days:
		return "7d"
	case Range30Days:
		return "30d"
	case RangeMonth:
		return "month"
	case RangeCustom:
		return "custom"
	default:
		return "all"
	}
}

func (r RangeKind) Label() string {
	switch r {
	case RangeToday:
		return i18n.T("usage.range.today")
	case Range7Days:
		return i18n.T("usage.range.7d")
	case Range30Days:
		return i18n.T("usage.range.30d")
	case RangeMonth:
		return i18n.T("usage.range.month")
	case RangeCustom:
		return i18n.T("usage.range.custom")
	default:
		return i18n.T("usage.range.all")
	}
}

// Window specifies a preset or custom [Since, Until) time range for token usage scanning.
type Window struct {
	Kind  RangeKind
	Since time.Time
	Until time.Time
	Label string
}

type CallRecord struct {
	Timestamp  int64
	Model      string
	Input      int64
	CacheRead  int64
	CacheWrite int64
	Output     int64
	Thinking   int64
}

type BucketStats struct {
	Calls         int
	Input         int64
	CacheRead     int64
	CacheWrite    int64
	Output        int64
	Thinking      int64
	CostUSD       float64
	CacheSavedUSD float64
}

func (b *BucketStats) Add(c CallRecord) {
	b.Calls++
	b.Input += c.Input
	b.CacheRead += c.CacheRead
	b.CacheWrite += c.CacheWrite
	b.Output += c.Output
	b.Thinking += c.Thinking
	cost, saved := EstimateCallCost(c)
	b.CostUSD += cost
	b.CacheSavedUSD += saved
}

func (b BucketStats) TotalInput() int64 {
	return b.Input + b.CacheRead + b.CacheWrite
}

func (b BucketStats) TotalTokens() int64 {
	return b.TotalInput() + b.Output
}

func (b BucketStats) CacheHitPct() float64 {
	ti := b.TotalInput()
	if ti <= 0 {
		return 0
	}
	return float64(b.CacheRead) * 100.0 / float64(ti)
}

func (b BucketStats) ThinkingPct() float64 {
	if b.Output <= 0 {
		return 0
	}
	return float64(b.Thinking) * 100.0 / float64(b.Output)
}

type ModelRow struct {
	Model string
	Stats BucketStats
}

// RollupModels caps a sorted model breakdown to maxRows, rolling remaining tail models
// into a single summary row so displayed model totals always sum cleanly to Report.Total.
func RollupModels(models []ModelRow, maxRows int, otherLabel func(count int) string) []ModelRow {
	if maxRows < 2 || len(models) <= maxRows {
		return models
	}
	keep := maxRows - 1
	out := make([]ModelRow, 0, maxRows)
	out = append(out, models[:keep]...)
	var rest BucketStats
	for _, mr := range models[keep:] {
		rest.Calls += mr.Stats.Calls
		rest.Input += mr.Stats.Input
		rest.CacheRead += mr.Stats.CacheRead
		rest.CacheWrite += mr.Stats.CacheWrite
		rest.Output += mr.Stats.Output
		rest.Thinking += mr.Stats.Thinking
		rest.CostUSD += mr.Stats.CostUSD
		rest.CacheSavedUSD += mr.Stats.CacheSavedUSD
	}
	label := fmt.Sprintf("other (+%d)", len(models)-keep)
	if otherLabel != nil {
		label = otherLabel(len(models) - keep)
	}
	out = append(out, ModelRow{Model: label, Stats: rest})
	return out
}

type SessionRow struct {
	ConvID      string
	Title       string
	Workspace   string
	Stats       BucketStats
	LastAt      time.Time
	PeakContext int64
	Turns180k   int
	HasMedia    bool
}

type ContextHealth struct {
	PeakContext       int64 `json:"peak_context_tokens"`
	Calls150k         int   `json:"calls_ge_150k"`
	Calls300k         int   `json:"calls_ge_300k"`
	CacheMissCalls    int   `json:"cache_miss_calls"`
	MediaHighCtxCalls int   `json:"media_ge_180k_calls"`
	MediaHighCtxConvs int   `json:"media_ge_180k_convs"`
}

type WorkspaceRow struct {
	Workspace string
	Sessions  int
	Stats     BucketStats
}

type DayBucket struct {
	Date    string  `json:"date"`    // MM-DD (local date)
	Tokens  int64   `json:"tokens"`
	Calls   int     `json:"calls"`
	CostUSD float64 `json:"cost_usd"`
}

type Report struct {
	Range       RangeKind
	RangeLabel  string
	Total       BucketStats
	Health      ContextHealth
	ActiveConvs int
	ByModel     []ModelRow
	BySession   []SessionRow
	ByWorkspace []WorkspaceRow
	Daily       []DayBucket
	ScannedDBs  int
	ElapsedMs   int64
}

// WindowLabel returns the display label for the report's time window.
func (r Report) WindowLabel() string {
	if strings.TrimSpace(r.RangeLabel) != "" {
		return r.RangeLabel
	}
	return r.Range.Label()
}

// RenderSparkline builds a compact Unicode sparkline (▁▂▃▄▅▆▇█, · for zero days)
// alongside peak token count and date label.
func RenderSparkline(days []DayBucket) (spark string, peakTokens int64, peakDate string) {
	if len(days) == 0 {
		return "", 0, ""
	}
	for _, d := range days {
		if d.Tokens > peakTokens {
			peakTokens = d.Tokens
			peakDate = d.Date
		}
	}
	if peakTokens <= 0 {
		return strings.Repeat("·", len(days)), 0, ""
	}
	blocks := []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
	var b strings.Builder
	for _, d := range days {
		if d.Tokens <= 0 {
			b.WriteRune('·')
			continue
		}
		idx := int(float64(d.Tokens) / float64(peakTokens) * float64(len(blocks)-1))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(blocks) {
			idx = len(blocks) - 1
		}
		b.WriteRune(blocks[idx])
	}
	return b.String(), peakTokens, peakDate
}

type fileCacheEntry struct {
	size    int64
	modNano int64
	records []CallRecord
}

// Scanner caches parsed per-conversation token records by (size, mtime) so switching
// time ranges in `agy-pro ui` is instantaneous (<1ms) and refreshes stay sub-100ms.
type Scanner struct {
	convDir   string
	summaryDB string
	mu        sync.Mutex
	cache     map[string]fileCacheEntry
}

// DesktopDir returns the Antigravity Desktop App data directory (~/.gemini/antigravity).
func DesktopDir() string {
	return filepath.Join(vault.HomeDir(), ".gemini", "antigravity")
}

// DesktopConversationsDir returns Antigravity Desktop App's conversations directory.
func DesktopConversationsDir() string {
	return filepath.Join(DesktopDir(), "conversations")
}

// DesktopSummaryDBPath returns Antigravity Desktop App's conversation_summaries.db path.
func DesktopSummaryDBPath() string {
	return filepath.Join(DesktopDir(), "conversation_summaries.db")
}

// MergeReports combines multiple Reports (e.g. Desktop App + CLI) into one unified Report.
func MergeReports(rk RangeKind, reports ...Report) Report {
	out := Report{Range: rk}
	modelMap := map[string]BucketStats{}
	wsMap := map[string]*WorkspaceRow{}
	dayMap := map[string]*DayBucket{}
	sessMap := map[string]*SessionRow{}
	var allSess []SessionRow

	addStats := func(dst *BucketStats, src BucketStats) {
		dst.Calls += src.Calls
		dst.Input += src.Input
		dst.CacheRead += src.CacheRead
		dst.CacheWrite += src.CacheWrite
		dst.Output += src.Output
		dst.Thinking += src.Thinking
		dst.CostUSD += src.CostUSD
		dst.CacheSavedUSD += src.CacheSavedUSD
	}

	for _, r := range reports {
		if out.RangeLabel == "" && r.RangeLabel != "" {
			out.RangeLabel = r.RangeLabel
		}
		addStats(&out.Total, r.Total)
		if r.Health.PeakContext > out.Health.PeakContext {
			out.Health.PeakContext = r.Health.PeakContext
		}
		out.Health.Calls150k += r.Health.Calls150k
		out.Health.Calls300k += r.Health.Calls300k
		out.Health.CacheMissCalls += r.Health.CacheMissCalls
		out.ScannedDBs += r.ScannedDBs
		out.ElapsedMs += r.ElapsedMs
		for _, mr := range r.ByModel {
			cur := modelMap[mr.Model]
			addStats(&cur, mr.Stats)
			modelMap[mr.Model] = cur
		}
		for _, sr := range r.BySession {
			if existing := sessMap[sr.ConvID]; existing != nil {
				addStats(&existing.Stats, sr.Stats)
				if sr.LastAt.After(existing.LastAt) {
					existing.LastAt = sr.LastAt
				}
				if sr.PeakContext > existing.PeakContext {
					existing.PeakContext = sr.PeakContext
				}
				existing.Turns180k += sr.Turns180k
				existing.HasMedia = existing.HasMedia || sr.HasMedia
				continue
			}
			cp := sr
			sessMap[sr.ConvID] = &cp
		}
		for _, wr := range r.ByWorkspace {
			cur := wsMap[wr.Workspace]
			if cur == nil {
				cur = &WorkspaceRow{Workspace: wr.Workspace}
				wsMap[wr.Workspace] = cur
			}
			cur.Sessions += wr.Sessions
			addStats(&cur.Stats, wr.Stats)
		}
		for _, d := range r.Daily {
			cur := dayMap[d.Date]
			if cur == nil {
				cur = &DayBucket{Date: d.Date}
				dayMap[d.Date] = cur
			}
			cur.Tokens += d.Tokens
			cur.Calls += d.Calls
			cur.CostUSD += d.CostUSD
		}
	}

	for _, sr := range sessMap {
		if sr.HasMedia && sr.Turns180k > 0 {
			out.Health.MediaHighCtxConvs++
			out.Health.MediaHighCtxCalls += sr.Turns180k
		}
		allSess = append(allSess, *sr)
	}
	out.ActiveConvs = len(allSess)
	for m, st := range modelMap {
		out.ByModel = append(out.ByModel, ModelRow{Model: m, Stats: st})
	}
	sort.Slice(out.ByModel, func(i, j int) bool {
		return out.ByModel[i].Stats.TotalTokens() > out.ByModel[j].Stats.TotalTokens()
	})
	sort.Slice(allSess, func(i, j int) bool {
		return allSess[i].Stats.TotalTokens() > allSess[j].Stats.TotalTokens()
	})
	out.BySession = allSess

	for _, wr := range wsMap {
		out.ByWorkspace = append(out.ByWorkspace, *wr)
	}
	sort.Slice(out.ByWorkspace, func(i, j int) bool {
		return out.ByWorkspace[i].Stats.TotalTokens() > out.ByWorkspace[j].Stats.TotalTokens()
	})

	// Preserve chronological daily bucket order from the first non-empty report's calendar axis
	var dayKeys []string
	seenDay := map[string]bool{}
	for _, r := range reports {
		for _, d := range r.Daily {
			if !seenDay[d.Date] {
				seenDay[d.Date] = true
				dayKeys = append(dayKeys, d.Date)
			}
		}
	}
	for _, dk := range dayKeys {
		out.Daily = append(out.Daily, *dayMap[dk])
	}
	return out
}

func NewScanner(convDir, summaryDB string) *Scanner {
	if convDir == "" {
		convDir = vault.ConversationsDir()
	}
	if summaryDB == "" {
		summaryDB = sessions.DefaultDBPath()
	}
	return &Scanner{
		convDir:   convDir,
		summaryDB: summaryDB,
		cache:     map[string]fileCacheEntry{},
	}
}

// ClearCache drops cached per-DB parse results so the next Scan re-reads every DB from disk.
func (s *Scanner) ClearCache() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cache = map[string]fileCacheEntry{}
	s.mu.Unlock()
}

// FmtTokens formats a token count compactly (e.g. 1.45B, 72.8M, 630.6K, 919).
func FmtTokens(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.2fB", float64(n)/1e9)
	case n >= 100_000_000:
		return fmt.Sprintf("%.0fM", float64(n)/1e6)
	case n >= 10_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 100_000:
		return fmt.Sprintf("%.0fK", float64(n)/1e3)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func normalizeModelName(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "agy-cli/")
	if s == "" {
		return "unknown"
	}
	return s
}

func readVarint(b []byte) (uint64, int) {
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

type pbField struct {
	num    uint64
	wt     uint64
	varint uint64
	bytes  []byte
}

func parsePB(b []byte) []pbField {
	var out []pbField
	for len(b) > 0 {
		tag, n := readVarint(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		num, wt := tag>>3, tag&7
		if num == 0 {
			break
		}
		f := pbField{num: num, wt: wt}
		switch wt {
		case 0:
			v, m := readVarint(b)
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
			l, m := readVarint(b)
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

func parseStepTimestamp(meta []byte) int64 {
	for _, f := range parsePB(meta) {
		if f.num == 1 && f.wt == 2 {
			for _, sf := range parsePB(f.bytes) {
				if sf.num == 1 && sf.wt == 0 && sf.varint >= 1_500_000_000 && sf.varint <= 2_500_000_000 {
					return int64(sf.varint)
				}
			}
		}
	}
	return 0
}

// ParseGenMetadataRecord decodes one `gen_metadata.data` protobuf blob into a CallRecord + first step index.
func ParseGenMetadataRecord(data []byte) (CallRecord, int, bool) {
	var rec CallRecord
	stepIdx := -1
	foundUsage := false

	for _, f := range parsePB(data) {
		switch {
		case f.num == 2 && f.wt == 2 && len(f.bytes) > 0:
			// Packed varint step_indices
			if v, n := readVarint(f.bytes); n > 0 {
				stepIdx = int(v)
			}
		case f.num == 2 && f.wt == 0:
			if stepIdx < 0 {
				stepIdx = int(f.varint)
			}
		case f.num == 1 && f.wt == 2:
			for _, f2 := range parsePB(f.bytes) {
				switch {
				case f2.num == 19 && f2.wt == 2:
					rec.Model = normalizeModelName(string(f2.bytes))
				case f2.num == 4 && f2.wt == 2:
					for _, f3 := range parsePB(f2.bytes) {
						if f3.wt != 0 {
							continue
						}
						switch f3.num {
						case 2:
							rec.Input = int64(f3.varint)
						case 3:
							rec.Output = int64(f3.varint)
						case 4:
							rec.CacheWrite = int64(f3.varint)
						case 5:
							rec.CacheRead = int64(f3.varint)
						case 9:
							rec.Thinking = int64(f3.varint)
						}
					}
					if rec.Input > 0 || rec.Output > 0 || rec.CacheRead > 0 || rec.CacheWrite > 0 {
						foundUsage = true
					}
				}
			}
		}
	}
	if !foundUsage {
		return CallRecord{}, -1, false
	}
	if rec.Model == "" {
		rec.Model = "unknown"
	}
	return rec, stepIdx, true
}

func scanConversationDB(dbPath string, fallbackTS int64) []CallRecord {
	dsn := vault.SQLiteReadOnlyDSN(dbPath, 500)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil
	}
	defer db.Close()

	stepTS := map[int]int64{}
	if sRows, sErr := db.Query(`SELECT idx, metadata FROM steps WHERE metadata IS NOT NULL`); sErr == nil {
		for sRows.Next() {
			var idx int
			var meta []byte
			if sRows.Scan(&idx, &meta) == nil {
				if ts := parseStepTimestamp(meta); ts > 0 {
					stepTS[idx] = ts
				}
			}
		}
		_ = sRows.Close()
	}

	gRows, err := db.Query(`SELECT data FROM gen_metadata WHERE data IS NOT NULL`)
	if err != nil {
		return nil
	}
	defer gRows.Close()

	var out []CallRecord
	for gRows.Next() {
		var data []byte
		if gRows.Scan(&data) != nil {
			continue
		}
		rec, sIdx, ok := ParseGenMetadataRecord(data)
		if !ok {
			continue
		}
		if sIdx >= 0 {
			if ts, found := stepTS[sIdx]; found {
				rec.Timestamp = ts
			}
		}
		if rec.Timestamp == 0 {
			rec.Timestamp = fallbackTS
		}
		out = append(out, rec)
	}
	return out
}

type summaryInfo struct {
	title     string
	workspace string
	parentID  string
	depth     int
}

func loadSummaryMap(dbPath string) map[string]summaryInfo {
	out := map[string]summaryInfo{}
	if _, err := os.Stat(dbPath); err != nil {
		return out
	}
	dsn := vault.SQLiteReadOnlyDSN(dbPath, 1000)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return out
	}
	defer db.Close()

	rows, err := db.Query(`SELECT conversation_id, COALESCE(title, ''), COALESCE(preview, ''), COALESCE(workspace_uris, ''), COALESCE(parent_conversation_id, ''), COALESCE(nesting_depth, 0) FROM conversation_summaries`)
	hasWS := true
	if err != nil {
		// Backward-compatible fallback if an older/minimal schema lacks workspace_uris
		hasWS = false
		rows, err = db.Query(`SELECT conversation_id, COALESCE(title, ''), COALESCE(preview, ''), COALESCE(parent_conversation_id, ''), COALESCE(nesting_depth, 0) FROM conversation_summaries`)
		if err != nil {
			return out
		}
	}
	defer rows.Close()
	home := vault.HomeDir()
	for rows.Next() {
		var id, title, preview, wsRaw, parent string
		var depth int
		if hasWS {
			if rows.Scan(&id, &title, &preview, &wsRaw, &parent, &depth) != nil {
				continue
			}
		} else {
			if rows.Scan(&id, &title, &preview, &parent, &depth) != nil {
				continue
			}
		}
		t := strings.TrimSpace(strings.Join(strings.Fields(title), " "))
		if t == "" {
			t = strings.TrimSpace(strings.Join(strings.Fields(preview), " "))
		}
		ws := "-"
		if parsed := sessions.ParseWorkspaceURIs(wsRaw); len(parsed) > 0 {
			s := sessions.Session{Workspaces: parsed}
			ws = s.PrimaryWorkspace(home)
		}
		out[id] = summaryInfo{title: t, workspace: ws, parentID: strings.TrimSpace(parent), depth: depth}
	}
	return out
}

func resolveRootFromMap(id string, m map[string]summaryInfo) string {
	cur := id
	seen := map[string]bool{cur: true}
	for i := 0; i < 8; i++ {
		info, ok := m[cur]
		if !ok || info.depth <= 0 || info.parentID == "" || seen[info.parentID] {
			break
		}
		seen[info.parentID] = true
		cur = info.parentID
	}
	return cur
}

func cutoffForRange(rk RangeKind, now time.Time) int64 {
	loc := now.Location()
	switch rk {
	case RangeToday:
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		return start.Unix()
	case Range7Days:
		return now.Add(-7 * 24 * time.Hour).Unix()
	case Range30Days:
		return now.Add(-30 * 24 * time.Hour).Unix()
	case RangeMonth:
		start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
		return start.Unix()
	default:
		return 0
	}
}

func boundsForWindow(w Window, now time.Time) (sinceUnix int64, untilUnix int64) {
	if w.Kind == RangeCustom {
		if !w.Since.IsZero() {
			sinceUnix = w.Since.Unix()
		}
		if !w.Until.IsZero() {
			untilUnix = w.Until.Unix()
		}
		return sinceUnix, untilUnix
	}
	return cutoffForRange(w.Kind, now), 0
}

// Scan aggregates local token usage across all conversations/*.db for the requested preset range.
// Safe to call concurrently or repeatedly; unchanged DB files are served from in-memory cache.
func (s *Scanner) Scan(rk RangeKind, now time.Time) Report {
	return s.ScanWindow(Window{Kind: rk}, now)
}

// ScanWindow aggregates local token usage across conversations/*.db for a preset or custom time window.
func (s *Scanner) ScanWindow(w Window, now time.Time) Report {
	t0 := time.Now()
	if now.IsZero() {
		now = time.Now()
	}
	rep := Report{Range: w.Kind, RangeLabel: w.Label}
	sinceUnix, untilUnix := boundsForWindow(w, now)

	loc := now.Location()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	trendEnd := todayStart
	trendDays := 7
	switch w.Kind {
	case Range30Days:
		trendDays = 30
	case RangeMonth:
		trendDays = now.Day()
		if trendDays < 1 {
			trendDays = 1
		}
	case RangeAll:
		trendDays = 14
	case RangeCustom:
		endRef := now
		if !w.Until.IsZero() {
			endRef = w.Until.In(loc).Add(-time.Second)
		}
		trendEnd = time.Date(endRef.Year(), endRef.Month(), endRef.Day(), 0, 0, 0, 0, loc)
		if !w.Since.IsZero() {
			startDay := time.Date(w.Since.In(loc).Year(), w.Since.In(loc).Month(), w.Since.In(loc).Day(), 0, 0, 0, 0, loc)
			span := int(trendEnd.Sub(startDay)/(24*time.Hour)) + 1
			if span < 1 {
				span = 1
			}
			if span > 31 {
				span = 31
			}
			trendDays = span
		} else {
			trendDays = 14
		}
	}
	trendCutoff := trendEnd.AddDate(0, 0, -(trendDays - 1)).Unix()
	fileCutoff := sinceUnix
	if fileCutoff > 0 && trendCutoff < fileCutoff {
		fileCutoff = trendCutoff
	}

	entries, err := os.ReadDir(s.convDir)
	if err != nil {
		rep.ElapsedMs = time.Since(t0).Milliseconds()
		return rep
	}

	type dbJob struct {
		id      string
		path    string
		size    int64
		modNano int64
		modUnix int64
	}
	var jobs []dbJob
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".db")
		if len(id) != 36 {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		// Account for WAL file mtime when checking whether DB changed or falls in range
		modTime := info.ModTime()
		size := info.Size()
		full := filepath.Join(s.convDir, e.Name())
		if walInfo, walErr := os.Stat(full + "-wal"); walErr == nil {
			if walInfo.ModTime().After(modTime) {
				modTime = walInfo.ModTime()
			}
			size += walInfo.Size()
		}
		if fileCutoff > 0 && modTime.Unix() < fileCutoff {
			continue
		}
		jobs = append(jobs, dbJob{
			id:      id,
			path:    full,
			size:    size,
			modNano: modTime.UnixNano(),
			modUnix: modTime.Unix(),
		})
	}

	type dbResult struct {
		id      string
		records []CallRecord
	}
	resCh := make(chan dbResult, len(jobs))
	jobCh := make(chan dbJob, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	workers := 6
	if len(jobs) < workers {
		workers = len(jobs)
	}
	if workers < 1 {
		workers = 1
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				s.mu.Lock()
				cached, hit := s.cache[j.path]
				s.mu.Unlock()
				if hit && cached.size == j.size && cached.modNano == j.modNano {
					resCh <- dbResult{id: j.id, records: cached.records}
					continue
				}
				recs := scanConversationDB(j.path, j.modUnix)
				s.mu.Lock()
				s.cache[j.path] = fileCacheEntry{size: j.size, modNano: j.modNano, records: recs}
				s.mu.Unlock()
				resCh <- dbResult{id: j.id, records: recs}
			}
		}()
	}
	go func() {
		wg.Wait()
		close(resCh)
	}()

	summaries := loadSummaryMap(s.summaryDB)
	byModel := map[string]*BucketStats{}
	bySession := map[string]*SessionRow{}
	byWorkspace := map[string]*WorkspaceRow{}
	wsSeenConv := map[string]map[string]bool{}

	// Daily trend buckets aligned to the selected window
	dayIndex := map[string]int{}
	daily := make([]DayBucket, trendDays)
	for i := 0; i < trendDays; i++ {
		d := trendEnd.AddDate(0, 0, -(trendDays - 1 - i))
		key := d.Format("2006-01-02")
		daily[i] = DayBucket{Date: d.Format("01-02")}
		dayIndex[key] = i
	}

	for r := range resCh {
		rootID := resolveRootFromMap(r.id, summaries)
		for _, rec := range r.records {
			costUSD, _ := EstimateCallCost(rec)
			if rec.Timestamp > 0 {
				dayKey := time.Unix(rec.Timestamp, 0).In(loc).Format("2006-01-02")
				if idx, ok := dayIndex[dayKey]; ok {
					daily[idx].Tokens += rec.Input + rec.CacheRead + rec.CacheWrite + rec.Output
					daily[idx].Calls++
					daily[idx].CostUSD += costUSD
				}
			}
			if sinceUnix > 0 && rec.Timestamp < sinceUnix {
				continue
			}
			if untilUnix > 0 && rec.Timestamp >= untilUnix {
				continue
			}
			rep.Total.Add(rec)
			ctxTok := rec.Input + rec.CacheRead + rec.CacheWrite
			if ctxTok > rep.Health.PeakContext {
				rep.Health.PeakContext = ctxTok
			}
			if ctxTok >= 150000 {
				rep.Health.Calls150k++
			}
			if ctxTok >= 300000 {
				rep.Health.Calls300k++
			}
			if ctxTok >= 25000 && float64(rec.CacheRead)/float64(ctxTok) < 0.50 {
				rep.Health.CacheMissCalls++
			}
			ms, ok := byModel[rec.Model]
			if !ok {
				ms = &BucketStats{}
				byModel[rec.Model] = ms
			}
			ms.Add(rec)

			sr, ok := bySession[rootID]
			if !ok {
				info := summaries[rootID]
				title := info.title
				if title == "" {
					title = rootID[:8]
				}
				ws := info.workspace
				if ws == "" {
					ws = "-"
				}
				sr = &SessionRow{ConvID: rootID, Title: title, Workspace: ws}
				bySession[rootID] = sr
			}
			sr.Stats.Add(rec)
			if ctxTok > sr.PeakContext {
				sr.PeakContext = ctxTok
			}
			if ctxTok >= 180000 {
				sr.Turns180k++
			}
			if rec.Timestamp > sr.LastAt.Unix() {
				sr.LastAt = time.Unix(rec.Timestamp, 0)
			}

			wsKey := sr.Workspace
			wr, ok := byWorkspace[wsKey]
			if !ok {
				wr = &WorkspaceRow{Workspace: wsKey}
				byWorkspace[wsKey] = wr
				wsSeenConv[wsKey] = map[string]bool{}
			}
			if !wsSeenConv[wsKey][rootID] {
				wsSeenConv[wsKey][rootID] = true
				wr.Sessions++
			}
			wr.Stats.Add(rec)
		}
	}

	rep.ScannedDBs = len(jobs)
	rep.ActiveConvs = len(bySession)
	rep.Daily = daily

	rep.ByModel = make([]ModelRow, 0, len(byModel))
	for m, st := range byModel {
		rep.ByModel = append(rep.ByModel, ModelRow{Model: m, Stats: *st})
	}
	sort.Slice(rep.ByModel, func(i, j int) bool {
		ti, tj := rep.ByModel[i].Stats.TotalTokens(), rep.ByModel[j].Stats.TotalTokens()
		if ti != tj {
			return ti > tj
		}
		return rep.ByModel[i].Model < rep.ByModel[j].Model
	})

	brainDir := filepath.Join(filepath.Dir(s.convDir), "brain")
	rep.BySession = make([]SessionRow, 0, len(bySession))
	for _, sr := range bySession {
		if sr.Turns180k > 0 && detectSessionMedia(brainDir, sr.ConvID) {
			sr.HasMedia = true
			rep.Health.MediaHighCtxConvs++
			rep.Health.MediaHighCtxCalls += sr.Turns180k
		}
		rep.BySession = append(rep.BySession, *sr)
	}
	sort.Slice(rep.BySession, func(i, j int) bool {
		ti, tj := rep.BySession[i].Stats.TotalTokens(), rep.BySession[j].Stats.TotalTokens()
		if ti != tj {
			return ti > tj
		}
		return rep.BySession[i].LastAt.After(rep.BySession[j].LastAt)
	})

	rep.ByWorkspace = make([]WorkspaceRow, 0, len(byWorkspace))
	for _, wr := range byWorkspace {
		rep.ByWorkspace = append(rep.ByWorkspace, *wr)
	}
	sort.Slice(rep.ByWorkspace, func(i, j int) bool {
		ti, tj := rep.ByWorkspace[i].Stats.TotalTokens(), rep.ByWorkspace[j].Stats.TotalTokens()
		if ti != tj {
			return ti > tj
		}
		return rep.ByWorkspace[i].Workspace < rep.ByWorkspace[j].Workspace
	})

	rep.ElapsedMs = time.Since(t0).Milliseconds()
	return rep
}

// detectSessionMedia checks whether a conversation loaded images/media (user attachments or
// read_file media calls). Bounded to lightweight directory stat + <=2 MiB transcript scan.
func detectSessionMedia(brainDir, convID string) bool {
	if brainDir == "" || convID == "" {
		return false
	}
	convBrain := filepath.Join(brainDir, convID)
	if entries, err := os.ReadDir(filepath.Join(convBrain, ".user_uploaded")); err == nil && len(entries) > 0 {
		return true
	}
	f, err := os.Open(filepath.Join(convBrain, ".system_generated", "logs", "transcript.jsonl"))
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 2<<20))
	sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, "uploaded_media") {
			return true
		}
		if strings.Contains(line, "read_file") {
			low := strings.ToLower(line)
			if strings.Contains(low, ".png") || strings.Contains(low, ".jpg") || strings.Contains(low, ".jpeg") || strings.Contains(low, ".webp") {
				return true
			}
		}
	}
	return false
}
