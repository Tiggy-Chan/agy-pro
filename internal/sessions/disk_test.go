package sessions

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFmtBytesAndDiskAuditSafeClean(t *testing.T) {
	if FmtBytes(0) != "0 B" || FmtBytes(1500) != "2 KB" || FmtBytes(2_500_000) != "2.5 MB" || FmtBytes(1_250_000_000) != "1.25 GB" {
		t.Fatalf("unexpected FmtBytes results")
	}

	tmp := t.TempDir()
	convsDir := filepath.Join(tmp, "conversations")
	brainDir := filepath.Join(tmp, "brain")
	logDir := filepath.Join(tmp, "log")
	_ = os.MkdirAll(convsDir, 0o700)
	_ = os.MkdirAll(brainDir, 0o700)
	_ = os.MkdirAll(logDir, 0o700)

	// Active conversation with DB + brain
	activeID := "11111111-0000-4000-8000-000000000001"
	_ = os.WriteFile(filepath.Join(convsDir, activeID+".db"), make([]byte, 4096), 0o600)
	_ = os.MkdirAll(filepath.Join(brainDir, activeID), 0o700)
	_ = os.WriteFile(filepath.Join(brainDir, activeID, "artifact.md"), make([]byte, 2048), 0o600)

	// Orphan brain dir (no .db, not open) -> reclaimable
	orphanID := "22222222-0000-4000-8000-000000000002"
	_ = os.MkdirAll(filepath.Join(brainDir, orphanID), 0o700)
	_ = os.WriteFile(filepath.Join(brainDir, orphanID, "junk.txt"), make([]byte, 1024), 0o600)

	// Old log (>7d) vs fresh log (<7d)
	oldLog := filepath.Join(logDir, "cli-old.log")
	freshLog := filepath.Join(logDir, "cli-fresh.log")
	_ = os.WriteFile(oldLog, make([]byte, 512), 0o600)
	_ = os.WriteFile(freshLog, make([]byte, 256), 0o600)
	tenDaysAgo := time.Now().Add(-10 * 24 * time.Hour)
	_ = os.Chtimes(oldLog, tenDaysAgo, tenDaysAgo)

	if sz := SessionDiskUsage(tmp, activeID); sz != 6144 {
		t.Fatalf("expected SessionDiskUsage=6144, got %d", sz)
	}

	rep := AuditDisk(tmp, map[string]bool{activeID: true})
	if rep.ConversationsBytes != 4096 || rep.BrainBytes != 3072 || rep.LogsBytes != 768 {
		t.Fatalf("unexpected breakdown: %+v", rep)
	}
	if len(rep.OldLogFiles) != 1 || rep.OldLogBytes != 512 {
		t.Fatalf("expected 1 old log (512B), got %+v", rep.OldLogFiles)
	}
	if len(rep.OrphanBrainDirs) != 1 || rep.OrphanBrainBytes != 1024 {
		t.Fatalf("expected 1 orphan brain dir (1024B), got %+v", rep.OrphanBrainDirs)
	}

	freed, removed := CleanSafe(rep)
	if freed != 1536 || removed != 2 {
		t.Fatalf("expected freed=1536 removed=2, got freed=%d removed=%d", freed, removed)
	}
	// Active conversation DB, active brain, and fresh log MUST remain completely intact!
	for _, keep := range []string{
		filepath.Join(convsDir, activeID+".db"),
		filepath.Join(brainDir, activeID, "artifact.md"),
		freshLog,
	} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("expected %s to be preserved, got err=%v", keep, err)
		}
	}
}
