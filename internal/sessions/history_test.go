package sessions

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadHistoryNewestFirstDedupAndFilter(t *testing.T) {
	tmp := t.TempDir()
	hp := filepath.Join(tmp, "history.jsonl")
	content := "" +
		`{"display":"fix auth login bug","timestamp":1795800000000,"workspace":"/work/app","conversationId":"11111111-0000-4000-8000-000000000001","type":"prompt"}` + "\n" +
		`{"display":"/compact","timestamp":1795800060000,"workspace":"/work/app","conversationId":"11111111-0000-4000-8000-000000000001","type":"slash_command"}` + "\n" +
		`{"display":"design seamless proxy","timestamp":1795800120000,"workspace":"/work/agy-pro","conversationId":"22222222-0000-4000-8000-000000000002"}` + "\n" +
		`{"display":"design seamless proxy","timestamp":1795800130000,"workspace":"/work/agy-pro","conversationId":"22222222-0000-4000-8000-000000000002"}` + "\n" +
		`not-valid-json` + "\n"
	if err := os.WriteFile(hp, []byte(content), 0o600); err != nil {
		t.Fatalf("write history failed: %v", err)
	}

	entries, err := LoadHistory(hp, 50)
	if err != nil {
		t.Fatalf("LoadHistory failed: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 deduplicated entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].Text != "design seamless proxy" || entries[1].Text != "/compact" || entries[2].Text != "fix auth login bug" {
		t.Fatalf("unexpected ordering: %+v", entries)
	}
	if !entries[1].IsSlash() || entries[0].IsSlash() {
		t.Fatalf("unexpected IsSlash classification")
	}
	if !entries[0].MatchesQuery("seamless agy-pro") || entries[0].MatchesQuery("seamless nonexistent") {
		t.Fatalf("MatchesQuery failed")
	}
	if !entries[2].MatchesDir("/work/app") || entries[0].MatchesDir("/work/app") {
		t.Fatalf("MatchesDir failed")
	}
}
