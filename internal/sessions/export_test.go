package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectSessionFilesAndExportMarkdown(t *testing.T) {
	tmp := t.TempDir()
	cid := "11111111-0000-4000-8000-000000000001"
	tDir := filepath.Join(tmp, "brain", cid, ".system_generated", "logs")
	_ = os.MkdirAll(tDir, 0o700)
	_ = os.WriteFile(filepath.Join(tmp, "brain", cid, "plan.md"), []byte("# Plan"), 0o600)

	tr := "" +
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-28T10:00:00Z","content":"<USER_REQUEST>\nFix login bug\n</USER_REQUEST>\n<ADDITIONAL_METADATA>secret meta</ADDITIONAL_METADATA>"}` + "\n" +
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-28T10:00:05Z","model":"gemini-4-neon","tool_calls":[{"name":"read_file","args":{"Path":"\"/work/app/auth.go\""}},{"name":"edit_file","args":{"Path":"\"/work/app/auth.go\""}},{"name":"write_file","args":{"Path":"\"/work/app/auth_test.go\""}},{"name":"run_command","args":{"CommandLine":"\"go test ./...\"","toolSummary":"\"Run tests\""}}]}` + "\n" +
		`{"step_index":2,"type":"CHECKPOINT","created_at":"2026-11-28T10:05:00Z"}` + "\n" +
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-11-28T10:05:10Z","model":"gemini-4-neon","content":"Fixed the login bug and added tests."}` + "\n"
	_ = os.WriteFile(filepath.Join(tDir, "transcript.jsonl"), []byte(tr), 0o600)

	art, err := InspectSessionFiles(tmp, cid)
	if err != nil {
		t.Fatalf("InspectSessionFiles failed: %v", err)
	}
	if art.UserTurns != 1 || art.AssistantReplies != 1 || art.Commands != 1 || len(art.Artifacts) != 1 {
		t.Fatalf("unexpected artifacts summary: %+v", art)
	}
	if len(art.TouchedFiles) != 2 || !art.TouchedFiles[0].Modified() || !art.TouchedFiles[1].Modified() {
		t.Fatalf("expected 2 modified files, got %+v", art.TouchedFiles)
	}

	md, err := ExportMarkdown(tmp, cid, Session{ID: cid, Title: "Fix Login", Steps: 4, Compacts: 1, Model: "gemini-4-neon"}, true)
	if err != nil {
		t.Fatalf("ExportMarkdown failed: %v", err)
	}
	for _, want := range []string{"# Fix Login", "Fix login bug", "Fixed the login bug", "Modified Files", "/work/app/auth.go", "plan.md", "Context Compaction Checkpoint", "Tool calls"} {
		if !strings.Contains(md, want) {
			t.Fatalf("expected ExportMarkdown to contain %q, got:\n%s", want, md)
		}
	}
	if strings.Contains(md, "secret meta") || strings.Contains(md, "<USER_REQUEST>") {
		t.Fatalf("expected metadata tags stripped from export, got:\n%s", md)
	}
}
