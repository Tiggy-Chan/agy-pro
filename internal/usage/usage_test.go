package usage

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func appendVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func appendTag(dst []byte, num, wt uint64) []byte {
	return appendVarint(dst, (num<<3)|wt)
}

func appendVarintField(dst []byte, num, v uint64) []byte {
	dst = appendTag(dst, num, 0)
	return appendVarint(dst, v)
}

func appendBytesField(dst []byte, num uint64, b []byte) []byte {
	dst = appendTag(dst, num, 2)
	dst = appendVarint(dst, uint64(len(b)))
	return append(dst, b...)
}

func buildStepMeta(ts int64) []byte {
	var tsMsg []byte
	tsMsg = appendVarintField(tsMsg, 1, uint64(ts))
	return appendBytesField(nil, 1, tsMsg)
}

func buildGenMeta(stepIdx int, model string, inp, out, cw, cr, think int64) []byte {
	var stats []byte
	stats = appendVarintField(stats, 2, uint64(inp))
	stats = appendVarintField(stats, 3, uint64(out))
	if cw > 0 {
		stats = appendVarintField(stats, 4, uint64(cw))
	}
	if cr > 0 {
		stats = appendVarintField(stats, 5, uint64(cr))
	}
	if think > 0 {
		stats = appendVarintField(stats, 9, uint64(think))
	}

	var f1 []byte
	f1 = appendBytesField(f1, 4, stats)
	f1 = appendBytesField(f1, 19, []byte(model))

	var stepPacked []byte
	stepPacked = appendVarint(stepPacked, uint64(stepIdx))

	var root []byte
	root = appendBytesField(root, 1, f1)
	root = appendBytesField(root, 2, stepPacked)
	return root
}

func TestUsageScannerAggregatesModelsSessionsAndRanges(t *testing.T) {
	tmp := t.TempDir()
	convDir := filepath.Join(tmp, "conversations")
	_ = os.MkdirAll(convDir, 0o700)
	sumDB := filepath.Join(tmp, "conversation_summaries.db")

	now := time.Date(2026, 11, 27, 17, 0, 0, 0, time.Local)
	tsToday := now.Add(-2 * time.Hour).Unix()
	ts3Days := now.Add(-72 * time.Hour).Unix()
	tsOld := now.Add(-20 * 24 * time.Hour).Unix()

	mainID := "11111111-0000-4000-8000-000000000001"
	subID := "22222222-0000-4000-8000-000000000002"

	// Summary DB maps mainID title and subID -> parent mainID
	sdb, err := sql.Open("sqlite", sumDB)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sdb.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT, preview TEXT,
			parent_conversation_id TEXT DEFAULT '',
			nesting_depth INTEGER DEFAULT 0
		);
	`)
	_, _ = sdb.Exec(`INSERT INTO conversation_summaries VALUES (?, '核心架构重构', 'preview', '', 0)`, mainID)
	_, _ = sdb.Exec(`INSERT INTO conversation_summaries VALUES (?, '子任务', '', ?, 1)`, subID, mainID)
	_ = sdb.Close()

	// Main conversation DB has 3 calls spanning today, 3 days ago, and 20 days ago
	mdb, err := sql.Open("sqlite", filepath.Join(convDir, mainID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = mdb.Exec(`CREATE TABLE steps (idx INTEGER PRIMARY KEY, metadata BLOB);`)
	_, _ = mdb.Exec(`CREATE TABLE gen_metadata (idx INTEGER PRIMARY KEY, data BLOB);`)
	_, _ = mdb.Exec(`INSERT INTO steps VALUES (1, ?), (2, ?), (3, ?)`, buildStepMeta(tsOld), buildStepMeta(ts3Days), buildStepMeta(tsToday))
	_, _ = mdb.Exec(`INSERT INTO gen_metadata VALUES (0, ?), (1, ?), (2, ?)`,
		buildGenMeta(1, "gemini-3.8-flash-n", 1000, 200, 0, 9000, 50),
		buildGenMeta(2, "agy-cli/gemini-4-neon", 5000, 1000, 0, 45000, 400),
		buildGenMeta(3, "gemini-4-neon", 2000, 500, 0, 18000, 200),
	)
	_ = mdb.Close()

	// Subagent DB has 1 call today — must roll up into mainID!
	subdb, err := sql.Open("sqlite", filepath.Join(convDir, subID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = subdb.Exec(`CREATE TABLE steps (idx INTEGER PRIMARY KEY, metadata BLOB);`)
	_, _ = subdb.Exec(`CREATE TABLE gen_metadata (idx INTEGER PRIMARY KEY, data BLOB);`)
	_, _ = subdb.Exec(`INSERT INTO steps VALUES (1, ?)`, buildStepMeta(tsToday))
	_, _ = subdb.Exec(`INSERT INTO gen_metadata VALUES (0, ?)`, buildGenMeta(1, "gemini-4-neon", 500, 100, 0, 4500, 40))
	_ = subdb.Close()

	sc := NewScanner(convDir, sumDB)

	// 1. Today: should see 2 calls (main today + subagent today), rolled into 1 session (mainID)
	repToday := sc.Scan(RangeToday, now)
	if repToday.Total.Calls != 2 || repToday.Total.Input != 2500 || repToday.Total.CacheRead != 22500 || repToday.Total.Output != 600 || repToday.Total.Thinking != 240 {
		t.Fatalf("unexpected Today totals: %+v", repToday.Total)
	}
	if len(repToday.BySession) != 1 || repToday.BySession[0].ConvID != mainID || repToday.BySession[0].Title != "核心架构重构" {
		t.Fatalf("expected subagent rolled into mainID, got %+v", repToday.BySession)
	}

	// 2. 7 Days: should see 3 calls, normalized model 'gemini-4-neon' combining 'agy-cli/gemini-4-neon'
	rep7d := sc.Scan(Range7Days, now)
	if rep7d.Total.Calls != 3 || len(rep7d.ByModel) != 1 || rep7d.ByModel[0].Model != "gemini-4-neon" {
		t.Fatalf("unexpected 7d report: total=%+v models=%+v", rep7d.Total, rep7d.ByModel)
	}

	// 3. All: should see all 4 calls across 2 models
	repAll := sc.Scan(RangeAll, now)
	if repAll.Total.Calls != 4 || len(repAll.ByModel) != 2 {
		t.Fatalf("unexpected All report: total=%+v models=%+v", repAll.Total, repAll.ByModel)
	}
	if len(repAll.ByWorkspace) == 0 || len(repAll.Daily) != 14 {
		t.Fatalf("expected ByWorkspace and 14d Daily trend, got ws=%d daily=%d", len(repAll.ByWorkspace), len(repAll.Daily))
	}
	if len(rep7d.Daily) != 7 {
		t.Fatalf("expected 7d Daily trend, got %d", len(rep7d.Daily))
	}
	spark, peakTok, peakDate := RenderSparkline([]DayBucket{
		{Date: "11-23", Tokens: 0},
		{Date: "11-24", Tokens: 25_000_000},
		{Date: "11-25", Tokens: 100_000_000},
	})
	if peakTok != 100_000_000 || peakDate != "11-25" || len([]rune(spark)) != 3 || !strings.HasPrefix(spark, "·") || !strings.HasSuffix(spark, "█") {
		t.Fatalf("unexpected RenderSparkline: spark=%q peak=%d date=%q", spark, peakTok, peakDate)
	}
	if FmtTokens(1_454_413_413) != "1.45B" || FmtTokens(72_763_694) != "72.8M" || FmtTokens(630_647) != "631K" {
		t.Fatalf("unexpected FmtTokens formatting")
	}
}

func TestCostEstimationCustomWindowsDispatchAndExports(t *testing.T) {
	// 1. Pricing & FmtUSD
	cost, saved := EstimateCallCost(CallRecord{
		Model:     "claude-sonnet-5-5-high",
		Input:     1_000_000, // $3.00
		CacheRead: 2_000_000, // $0.60 (saved 2 * ($3.00 - $0.30) = $5.40)
		Output:    500_000,   // $7.50
	})
	if cost < 11.09 || cost > 11.11 {
		t.Fatalf("expected ~$11.10 cost, got %.4f", cost)
	}
	if saved < 5.39 || saved > 5.41 {
		t.Fatalf("expected ~$5.40 cache saved, got %.4f", saved)
	}
	if got := FmtUSD(1234.56); got != "$1,234.56" {
		t.Fatalf("FmtUSD(1234.56) = %q, want $1,234.56", got)
	}

	// 2. Custom window + 30d + Month scanning
	tmp := t.TempDir()
	convDir := filepath.Join(tmp, "conversations")
	_ = os.MkdirAll(convDir, 0o700)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	id := "33333333-0000-4000-8000-000000000003"
	db, err := sql.Open("sqlite", filepath.Join(convDir, id+".db"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.Exec(`CREATE TABLE steps (idx INTEGER PRIMARY KEY, metadata BLOB);`)
	_, _ = db.Exec(`CREATE TABLE gen_metadata (idx INTEGER PRIMARY KEY, data BLOB);`)
	tsNov20 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.Local).Unix()
	tsDec05 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.Local).Unix()
	tsDec15 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.Local).Unix()
	_, _ = db.Exec(`INSERT INTO steps VALUES (1, ?), (2, ?), (3, ?)`, buildStepMeta(tsNov20), buildStepMeta(tsDec05), buildStepMeta(tsDec15))
	_, _ = db.Exec(`INSERT INTO gen_metadata VALUES (0, ?), (1, ?), (2, ?)`,
		buildGenMeta(1, "gemini-4-neon", 1_000_000, 100_000, 0, 0, 0),
		buildGenMeta(2, "claude-opus-5-5-high", 200_000, 50_000, 0, 0, 0),
		buildGenMeta(3, "gemini-3.8-flash-n", 500_000, 100_000, 0, 2_000_000, 0),
	)
	_ = db.Close()

	sc := NewScanner(convDir, "")
	repMonth := sc.Scan(RangeMonth, now)
	if repMonth.Total.Calls != 2 || len(repMonth.Daily) != 15 {
		t.Fatalf("expected 2 calls in December and 15 daily buckets, got calls=%d daily=%d", repMonth.Total.Calls, len(repMonth.Daily))
	}
	rep30d := sc.Scan(Range30Days, now)
	if rep30d.Total.Calls != 3 || len(rep30d.Daily) != 30 {
		t.Fatalf("expected 3 calls in 30d and 30 daily buckets, got calls=%d daily=%d", rep30d.Total.Calls, len(rep30d.Daily))
	}
	repCustom := sc.ScanWindow(Window{
		Kind:  RangeCustom,
		Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local),
		Until: time.Date(2026, 12, 10, 0, 0, 0, 0, time.Local),
		Label: "2026-12-01..2026-12-09",
	}, now)
	if repCustom.Total.Calls != 1 || repCustom.ByModel[0].Model != "claude-opus-5-5-high" || repCustom.Total.CostUSD <= 0 {
		t.Fatalf("unexpected custom window report: %+v", repCustom)
	}

	// 3. Account dispatch ledger + Markdown/CSV exports
	stateDir := filepath.Join(tmp, "state")
	_ = os.MkdirAll(stateDir, 0o700)
	AppendDispatchEvent(stateDir, DispatchEvent{TS: tsDec15, Email: "alice@gmail.com", Pool: "gemini", Model: "gemini-4-neon"})
	AppendDispatchEvent(stateDir, DispatchEvent{TS: tsDec15 + 10, Email: "alice@gmail.com", Pool: "claude", Model: "claude-opus-5-5-high"})
	AppendDispatchEvent(stateDir, DispatchEvent{TS: tsDec15 + 20, Email: "bob@gmail.com", Pool: "gemini", Model: "gemini-4-neon"})
	accts := ScanAccountDispatch(stateDir, "", Window{Kind: RangeMonth}, now)
	if len(accts) != 2 || accts[0].Email != "alice@gmail.com" || accts[0].GeminiCalls != 1 || accts[0].ClaudeCalls != 1 {
		t.Fatalf("unexpected ScanAccountDispatch: %+v", accts)
	}

	md := FormatReportMarkdown(repMonth, accts, "Desktop + CLI", false)
	if !strings.Contains(md, "Est. Equivalent API Value") || !strings.Contains(md, "alice@gmail.com") || !strings.Contains(md, "claude-opus-5-5-high") {
		t.Fatalf("markdown export missing expected sections:\n%s", md)
	}
	csvOut, err := FormatReportCSV(repMonth, accts, false)
	if err != nil || !strings.Contains(csvOut, "est_cost_usd") || !strings.Contains(csvOut, "model,") || !strings.Contains(csvOut, "account,alice@gmail.com") {
		t.Fatalf("csv export unexpected (err=%v):\n%s", err, csvOut)
	}
}

func TestContextHealthAndMediaDetection(t *testing.T) {
	tmp := t.TempDir()
	convDir := filepath.Join(tmp, "conversations")
	brainDir := filepath.Join(tmp, "brain")
	_ = os.MkdirAll(convDir, 0o700)
	convID := "33333333-0000-4000-8000-000000000003"
	_ = os.MkdirAll(filepath.Join(brainDir, convID, ".user_uploaded"), 0o700)
	_ = os.WriteFile(filepath.Join(brainDir, convID, ".user_uploaded", "shot.png"), []byte("png"), 0o600)

	now := time.Now()
	db, err := sql.Open("sqlite", filepath.Join(convDir, convID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.Exec(`CREATE TABLE steps (idx INTEGER PRIMARY KEY, metadata BLOB);`)
	_, _ = db.Exec(`CREATE TABLE gen_metadata (idx INTEGER PRIMARY KEY, data BLOB);`)
	_, _ = db.Exec(`INSERT INTO steps VALUES (1, ?), (2, ?)`, buildStepMeta(now.Unix()-60), buildStepMeta(now.Unix()-30))
	// Turn 1: 200k ctx, 90% cache hit; Turn 2: 320k ctx, 10% cache hit (cache miss!)
	_, _ = db.Exec(`INSERT INTO gen_metadata VALUES (0, ?), (1, ?)`,
		buildGenMeta(1, "gemini-4-neon", 20000, 500, 0, 180000, 100),
		buildGenMeta(2, "gemini-4-neon", 288000, 800, 0, 32000, 100),
	)
	_ = db.Close()

	rep := NewScanner(convDir, filepath.Join(tmp, "none.db")).Scan(RangeToday, now)
	if rep.Health.PeakContext != 320000 || rep.Health.Calls150k != 2 || rep.Health.Calls300k != 1 {
		t.Fatalf("unexpected context health counts: %+v", rep.Health)
	}
	if rep.Health.CacheMissCalls != 1 {
		t.Fatalf("expected 1 cache miss call, got %d", rep.Health.CacheMissCalls)
	}
	if rep.Health.MediaHighCtxConvs != 1 || rep.Health.MediaHighCtxCalls != 2 {
		t.Fatalf("expected media>=180k 2 calls / 1 conv, got %+v", rep.Health)
	}
	md := FormatReportMarkdown(rep, nil, "CLI", false)
	if !strings.Contains(md, "Context & Cache Health") {
		t.Fatalf("expected Context & Cache Health line in markdown export:\n%s", md)
	}
}
