package vault

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanupStaleTempDirs(t *testing.T) {
	dir := t.TempDir()
	oldCA := filepath.Join(dir, "agy-seamless-ca-1111")
	oldLogin := filepath.Join(dir, "agy_login_2222")
	freshCA := filepath.Join(dir, "agy-seamless-ca-3333")
	keepDir := filepath.Join(dir, "accounts")

	for _, d := range []string{oldCA, oldLogin, freshCA, keepDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(d, "dummy"), []byte("hello"), 0o600)
	}
	past := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(oldCA, past, past)
	_ = os.Chtimes(oldLogin, past, past)

	removed, freed := CleanupStaleTempDirs(dir, 24*time.Hour)
	if removed != 2 || freed < 10 {
		t.Fatalf("expected 2 stale dirs removed, got removed=%d freed=%d", removed, freed)
	}
	if _, err := os.Stat(oldCA); !os.IsNotExist(err) {
		t.Fatalf("expected oldCA removed")
	}
	if _, err := os.Stat(freshCA); err != nil {
		t.Fatalf("expected freshCA kept: %v", err)
	}
	if _, err := os.Stat(keepDir); err != nil {
		t.Fatalf("expected accounts dir kept: %v", err)
	}
}
