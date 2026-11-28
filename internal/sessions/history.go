package sessions

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// PromptEntry represents a single prompt or slash command recorded in agy's global history.jsonl.
type PromptEntry struct {
	Text           string
	Timestamp      time.Time
	Workspace      string
	ConversationID string
	Kind           string // e.g. "prompt", "slash_command"
}

type rawHistoryLine struct {
	Display        string `json:"display"`
	Timestamp      int64  `json:"timestamp"`
	Workspace      string `json:"workspace"`
	ConversationID string `json:"conversationId"`
	Type           string `json:"type"`
}

func DefaultHistoryPath() string {
	return filepath.Join(vault.AgyDir(), "history.jsonl")
}

// LoadHistory reads ~/.gemini/antigravity-cli/history.jsonl strictly read-only,
// returning newest-first prompt entries with consecutive duplicates collapsed.
func LoadHistory(path string, limit int) ([]PromptEntry, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultHistoryPath()
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 2<<20)

	var all []PromptEntry
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var raw rawHistoryLine
		if json.Unmarshal([]byte(line), &raw) != nil {
			continue
		}
		txt := strings.TrimSpace(raw.Display)
		if txt == "" {
			continue
		}
		var ts time.Time
		if raw.Timestamp > 1_000_000_000_000 {
			ts = time.UnixMilli(raw.Timestamp)
		} else if raw.Timestamp > 0 {
			ts = time.Unix(raw.Timestamp, 0)
		}
		ws := strings.TrimSpace(raw.Workspace)
		if ws != "" {
			ws = filepath.Clean(ws)
		}
		kind := strings.TrimSpace(raw.Type)
		if kind == "" {
			if strings.HasPrefix(txt, "/") {
				kind = "slash_command"
			} else {
				kind = "prompt"
			}
		}
		all = append(all, PromptEntry{
			Text:           txt,
			Timestamp:      ts,
			Workspace:      ws,
			ConversationID: strings.TrimSpace(raw.ConversationID),
			Kind:           kind,
		})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	// Reverse to newest-first while collapsing exact consecutive duplicates
	out := make([]PromptEntry, 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		e := all[i]
		if len(out) > 0 && out[len(out)-1].Text == e.Text && out[len(out)-1].Workspace == e.Workspace {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (p PromptEntry) IsSlash() bool {
	return p.Kind == "slash_command" || strings.HasPrefix(p.Text, "/")
}

func (p PromptEntry) MatchesDir(cwd string) bool {
	if cwd == "" || p.Workspace == "" {
		return false
	}
	cleanCwd := filepath.Clean(cwd)
	cleanWs := filepath.Clean(p.Workspace)
	if pathsEqual(cleanWs, cleanCwd) {
		return true
	}
	if ec, err := filepath.EvalSymlinks(cleanCwd); err == nil {
		if ew, err2 := filepath.EvalSymlinks(cleanWs); err2 == nil && pathsEqual(ew, ec) {
			return true
		}
	}
	return false
}

func (p PromptEntry) MatchesQuery(query string) bool {
	q := strings.TrimSpace(strings.ToLower(query))
	if q == "" {
		return true
	}
	hay := strings.ToLower(p.Text + " " + p.Workspace + " " + p.ConversationID)
	for _, term := range strings.Fields(q) {
		if !strings.Contains(hay, term) {
			return false
		}
	}
	return true
}

func (p PromptEntry) ShortWorkspace(homeDir string) string {
	if p.Workspace == "" {
		return "-"
	}
	if homeDir != "" {
		ch := filepath.Clean(homeDir)
		if pathsEqual(p.Workspace, ch) {
			return "~"
		}
		if pathHasPrefix(p.Workspace, ch+string(os.PathSeparator)) {
			return "~" + p.Workspace[len(ch):]
		}
	}
	return p.Workspace
}

func (p PromptEntry) OneLine() string {
	return singleLine(p.Text)
}
