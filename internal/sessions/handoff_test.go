package sessions

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func createConvSQLiteWithWAL(t *testing.T, dbPath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE steps(idx INT PRIMARY KEY, body TEXT); INSERT INTO steps VALUES(1, 'hello-handoff');`); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffSessionCLIToDesktopAndIdleLockGuard(t *testing.T) {
	cliDir := filepath.Join(t.TempDir(), "antigravity-cli")
	deskDir := filepath.Join(t.TempDir(), "antigravity")
	convID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	now := time.Now().UTC().Format(time.RFC3339)

	seedSurfaceDB(t, cliDir, []struct{ id, title, body, mod string }{
		{convID, "CLI Refactor Plan", "refactored proxy", now},
	})
	seedSurfaceDB(t, deskDir, nil)
	createConvSQLiteWithWAL(t, filepath.Join(cliDir, "conversations", convID+".db"))
	_ = os.MkdirAll(filepath.Join(cliDir, "brain", convID), 0o700)
	_ = os.WriteFile(filepath.Join(cliDir, "brain", convID, "plan.md"), []byte("# Plan"), 0o644)

	// 1. Dry-run makes zero target disk changes
	dry, err := HandoffSession(HandoffOptions{
		ConvID:     "aaaaaaaa",
		ToSurface:  SurfaceDesktop,
		DryRun:     true,
		CLIDir:     cliDir,
		DesktopDir: deskDir,
	})
	if err != nil || !dry.DryRun || dry.ConvID != convID || !dry.CopiedBrain {
		t.Fatalf("unexpected dry-run result: %+v err=%v", dry, err)
	}
	if _, err := os.Stat(filepath.Join(deskDir, "conversations", convID+".db")); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not write target db")
	}

	// 2. Active session lock MUST be refused
	lockDir := filepath.Join(cliDir, "presence")
	_ = os.MkdirAll(lockDir, 0o700)
	lockF, err := os.OpenFile(filepath.Join(lockDir, convID+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.LockFileExclusive(lockF); err != nil {
		t.Fatal(err)
	}
	_, lockErr := HandoffSession(HandoffOptions{
		ConvID:     convID,
		ToSurface:  SurfaceDesktop,
		CLIDir:     cliDir,
		DesktopDir: deskDir,
	})
	_ = vault.UnlockFile(lockF)
	_ = lockF.Close()
	if !errors.Is(lockErr, ErrSessionActive) {
		t.Fatalf("expected ErrSessionActive for locked session, got %v", lockErr)
	}

	// 3. Idle CLI -> Desktop handoff copies DB, brain, and upserts Desktop summary row
	res, err := HandoffSession(HandoffOptions{
		ConvID:     "aaaaaaaa",
		ToSurface:  SurfaceDesktop,
		CLIDir:     cliDir,
		DesktopDir: deskDir,
	})
	if err != nil {
		t.Fatalf("HandoffSession failed: %v", err)
	}
	if res.ConvID != convID || res.FromSurface != SurfaceCLI || res.ToSurface != SurfaceDesktop || !res.CopiedBrain || !res.SummarySynced {
		t.Fatalf("unexpected handoff result: %+v", res)
	}
	// Verify copied SQLite data is intact
	dstDB, err := sql.Open("sqlite", filepath.Join(deskDir, "conversations", convID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	var body string
	if err := dstDB.QueryRow("SELECT body FROM steps WHERE idx=1").Scan(&body); err != nil || body != "hello-handoff" {
		t.Fatalf("copied db check failed: body=%q err=%v", body, err)
	}
	_ = dstDB.Close()
	// Verify brain artifact copied
	if raw, err := os.ReadFile(filepath.Join(deskDir, "brain", convID, "plan.md")); err != nil || string(raw) != "# Plan" {
		t.Fatalf("brain copy failed: %q err=%v", string(raw), err)
	}
	// Verify Desktop conversation_summaries row has app_data_dir='antigravity' & source=''
	sumDB, err := sql.Open("sqlite", filepath.Join(deskDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	var appDataDir, src, status string
	if err := sumDB.QueryRow("SELECT app_data_dir, source, status FROM conversation_summaries WHERE conversation_id=?", convID).Scan(&appDataDir, &src, &status); err != nil {
		t.Fatalf("summary row missing: %v", err)
	}
	_ = sumDB.Close()
	if appDataDir != "antigravity" || src != "" || status != "CASCADE_RUN_STATUS_IDLE" {
		t.Fatalf("unexpected desktop summary row: app_data_dir=%q source=%q status=%q", appDataDir, src, status)
	}

	// 4. Duplicate handoff without --force MUST be rejected
	if _, err := HandoffSession(HandoffOptions{
		ConvID:     convID,
		ToSurface:  SurfaceDesktop,
		CLIDir:     cliDir,
		DesktopDir: deskDir,
	}); !errors.Is(err, ErrSessionExists) {
		t.Fatalf("expected ErrSessionExists without --force, got %v", err)
	}
	// With --force succeeds
	if _, err := HandoffSession(HandoffOptions{
		ConvID:     convID,
		ToSurface:  SurfaceDesktop,
		Force:      true,
		CLIDir:     cliDir,
		DesktopDir: deskDir,
	}); err != nil {
		t.Fatalf("expected --force handoff to succeed, got %v", err)
	}

	// 5. Security hardening: reject path-traversal and empty ConvIDs before touching disk
	for _, bad := range []string{"", ".", "..", "../escape", `a\..\b`, "sub/dir"} {
		if _, err := HandoffSession(HandoffOptions{
			ConvID:     bad,
			ToSurface:  SurfaceDesktop,
			Force:      true,
			CLIDir:     cliDir,
			DesktopDir: deskDir,
		}); err == nil {
			t.Fatalf("expected HandoffSession to reject unsafe ConvID %q", bad)
		}
	}
	if _, _, err := resolveSessionInTargets(nil, "abc"); err == nil {
		t.Fatalf("expected empty targets error without panic")
	}
}
