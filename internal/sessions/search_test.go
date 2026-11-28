package sessions

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestBuildFTSQuerySafety(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"seamless", `"seamless"*`},
		{"--no-seamless 429", `"--no-seamless" "429"*`},
		{`无感热切 "foo"`, `"无感热切" """foo"""`},
		{"a bb", `"a" "bb"*`},
	}
	for _, tc := range cases {
		if got := BuildFTSQuery(tc.in); got != tc.want {
			t.Fatalf("BuildFTSQuery(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSearchFullTextFTS5AndFallback(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}
	_, err = db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT, preview TEXT, step_count INTEGER,
			last_modified_time TEXT, workspace_uris TEXT,
			status TEXT, parent_conversation_id TEXT, nesting_depth INTEGER
		);
		CREATE VIRTUAL TABLE conversations_fts USING fts5(
			conversation_id UNINDEXED,
			chunk_index UNINDEXED,
			chunk_first_step UNINDEXED,
			chunk_last_step UNINDEXED,
			last_modified_time UNINDEXED,
			step_count UNINDEXED,
			last_step_created_at UNINDEXED,
			archived UNINDEXED,
			user_step_byte_offsets UNINDEXED,
			agent_step_byte_offsets UNINDEXED,
			title, workspace, project, user_body, agent_body,
			tokenize = 'unicode61 remove_diacritics 2',
			prefix = '1 2 3'
		);
		INSERT INTO conversation_summaries VALUES
			('11111111-0000-4000-8000-000000000001', 'Seamless Proxy Work', 'hello', 42, '2026-11-28 22:00:00Z', '["file:///work/agy-pro"]', 'IDLE', '', 0),
			('22222222-0000-4000-8000-000000000002', 'Other Chat', 'notes', 10, '2026-11-28 20:00:00Z', '["file:///work/other"]', 'IDLE', '', 0);
		INSERT INTO conversations_fts VALUES
			('11111111-0000-4000-8000-000000000001', 0, 0, 20, '2026-11-28 22:00:00Z', 42, '', 0, '', '',
			 'Seamless Proxy Work', '/work/agy-pro', '', 'Can we add Win32 ROOT store CA bundle?', 'Yes, Crypt32 CertOpenSystemStoreW works great'),
			('11111111-0000-4000-8000-000000000001', 1, 21, 42, '2026-11-28 22:00:00Z', 42, '', 0, '', '',
			 'Seamless Proxy Work', '/work/agy-pro', '', 'Verify Win32 ROOT again', 'All Windows tests green'),
			('22222222-0000-4000-8000-000000000002', 0, 0, 10, '2026-11-28 20:00:00Z', 10, '', 0, '', '',
			 'Other Chat', '/work/other', '', 'Unrelated grocery list', 'Apples and bananas');
	`)
	_ = db.Close()
	if err != nil {
		t.Fatalf("seed fts5 db failed: %v", err)
	}

	// Must match body text absent from title/preview AND deduplicate chunks per conversation
	hits, err := SearchFullText(dbPath, "CertOpenSystemStoreW", 10)
	if err != nil {
		t.Fatalf("SearchFullText failed: %v", err)
	}
	if len(hits) != 1 || hits[0].Session.ID != "11111111-0000-4000-8000-000000000001" {
		t.Fatalf("expected 1 deduplicated hit for conv1, got %+v", hits)
	}
	if hits[0].MatchedIn != "agent" || !strings.Contains(hits[0].Snippet, SnippetMarkOpen+"CertOpenSystemStoreW"+SnippetMarkClose) {
		t.Fatalf("expected agent snippet with highlight markers, got where=%q snip=%q", hits[0].MatchedIn, hits[0].Snippet)
	}

	// Query matching both chunks of conv1 must still deduplicate to 1 hit
	hits2, err := SearchFullText(dbPath, "Win32 ROOT", 10)
	if err != nil || len(hits2) != 1 {
		t.Fatalf("expected 1 deduplicated hit for Win32 ROOT, got err=%v len=%d", err, len(hits2))
	}
	if hits2[0].MatchedIn != "user" {
		t.Fatalf("expected user match priority, got %q", hits2[0].MatchedIn)
	}

	// Graceful fallback when conversations_fts table does not exist
	dbNoFTS := filepath.Join(tmp, "legacy.db")
	db2, _ := sql.Open("sqlite", dbNoFTS)
	_, _ = db2.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT, preview TEXT, step_count INTEGER,
			last_modified_time TEXT, workspace_uris TEXT,
			status TEXT, parent_conversation_id TEXT, nesting_depth INTEGER
		);
		INSERT INTO conversation_summaries VALUES
			('33333333-0000-4000-8000-000000000003', 'Legacy Fallback Title', 'alpha beta', 5, '2026-11-28 20:00:00Z', '[]', 'IDLE', '', 0);
	`)
	_ = db2.Close()

	fbHits, err := SearchFullText(dbNoFTS, "Fallback", 10)
	if err != nil || len(fbHits) != 1 || fbHits[0].Session.ID != "33333333-0000-4000-8000-000000000003" {
		t.Fatalf("expected graceful fallback hit without FTS5 table, got err=%v hits=%+v", err, fbHits)
	}
}
