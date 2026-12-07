package sessions

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func seedSurfaceDB(t *testing.T, dir string, rows []struct{ id, title, body string; mod string }) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			preview TEXT NOT NULL DEFAULT '',
			step_count INTEGER NOT NULL DEFAULT 0,
			last_modified_time TEXT NOT NULL DEFAULT '',
			workspace_uris TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			project_id TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0,
			battle_id TEXT NOT NULL DEFAULT '',
			winning_conversation_id TEXT NOT NULL DEFAULT '',
			not_fully_idle INTEGER NOT NULL DEFAULT 0,
			killed INTEGER NOT NULL DEFAULT 0,
			last_user_input_time TEXT NOT NULL DEFAULT '',
			last_user_input_step_index INTEGER NOT NULL DEFAULT -1,
			app_data_dir TEXT NOT NULL DEFAULT '',
			raw_summary BLOB,
			group_id TEXT NOT NULL DEFAULT ''
		);
		CREATE VIRTUAL TABLE conversations_fts USING fts5(
			conversation_id UNINDEXED, chunk_index UNINDEXED, chunk_first_step UNINDEXED,
			chunk_last_step UNINDEXED, last_modified_time UNINDEXED, step_count UNINDEXED,
			last_step_created_at UNINDEXED, archived UNINDEXED, user_step_byte_offsets UNINDEXED,
			agent_step_byte_offsets UNINDEXED, title, workspace, project, user_body, agent_body
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		_, err := db.Exec(`INSERT INTO conversation_summaries(conversation_id, title, preview, step_count, last_modified_time, workspace_uris) VALUES(?,?,?,5,?,'[]')`, r.id, r.title, r.body, r.mod)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`INSERT INTO conversations_fts(conversation_id, chunk_index, chunk_first_step, chunk_last_step, last_modified_time, step_count, last_step_created_at, archived, user_step_byte_offsets, agent_step_byte_offsets, title, workspace, project, user_body, agent_body) VALUES(?,0,0,5,?,5,?,0,'','',?,'','',?,?)`, r.id, r.mod, r.mod, r.title, r.body, r.body)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCrossSurfaceSearchDeduplicatesInFavorOfOwner(t *testing.T) {
	cliDir := filepath.Join(t.TempDir(), "antigravity-cli")
	deskDir := filepath.Join(t.TempDir(), "antigravity")
	idCLI := "11111111-1111-1111-1111-111111111111"
	idDesk := "22222222-2222-2222-2222-222222222222"
	now := time.Now().UTC().Format(time.RFC3339)

	// Both DBs cross-index both IDs (matching real Antigravity behavior!)
	sharedRows := []struct{ id, title, body, mod string }{
		{idCLI, "CLI Vulkan Fix", "debugged vulkan shader pipeline", now},
		{idDesk, "Desktop Vulkan UI", "rendered vulkan canvas panel", now},
	}
	seedSurfaceDB(t, cliDir, sharedRows)
	seedSurfaceDB(t, deskDir, sharedRows)

	// Each surface only holds its own .db file on disk
	_ = os.WriteFile(filepath.Join(cliDir, "conversations", idCLI+".db"), []byte("cli"), 0o600)
	_ = os.WriteFile(filepath.Join(deskDir, "conversations", idDesk+".db"), []byte("desk"), 0o600)

	targets := surfaceTargetsWithDirs(SurfaceAll, cliDir, deskDir)
	hits, err := searchFullTextTargets(targets, "vulkan", 10)
	if err != nil {
		t.Fatalf("searchFullTextTargets: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 deduplicated hits, got %d", len(hits))
	}
	surfByID := map[string]string{}
	for _, h := range hits {
		surfByID[h.Session.ID] = h.Session.Surface
	}
	if surfByID[idCLI] != SurfaceCLI || surfByID[idDesk] != SurfaceDesktop {
		t.Fatalf("expected owner surface mapping cli/desktop, got %+v", surfByID)
	}

	// ResolveSessionInSurfaces finds desktop session and returns deskDir
	sess, ownerDir, err := resolveSessionInTargets(targets, "22222222")
	if err != nil || sess.ID != idDesk || ownerDir != deskDir {
		t.Fatalf("resolve desktop prefix failed: sess=%+v dir=%q err=%v", sess, ownerDir, err)
	}

	// AuditDiskSurfaces merges both surfaces cleanly
	rep := auditDiskTargets(targets)
	if rep.SessionCount != 2 || len(rep.TopSessions) != 2 {
		t.Fatalf("expected merged disk audit with 2 sessions, got count=%d rows=%d", rep.SessionCount, len(rep.TopSessions))
	}
}
