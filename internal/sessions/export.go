package sessions

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

type TouchedFile struct {
	Path   string `json:"path"`
	Edits  int    `json:"edits"`
	Writes int    `json:"writes"`
	Reads  int    `json:"reads"`
}

func (f TouchedFile) Modified() bool {
	return f.Edits > 0 || f.Writes > 0
}

type SessionArtifacts struct {
	TouchedFiles     []TouchedFile `json:"touched_files"`
	Artifacts        []string      `json:"artifacts"`
	UserTurns        int           `json:"user_turns"`
	AssistantReplies int           `json:"assistant_replies"`
	Commands         int           `json:"commands"`
}

type exportTranscriptRow struct {
	StepIndex int    `json:"step_index"`
	Type      string `json:"type"`
	Source    string `json:"source"`
	CreatedAt string `json:"created_at"`
	Model     string `json:"model"`
	Content   string `json:"content"`
	ToolCalls []struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"tool_calls"`
}

var (
	userReqBlockRe = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	addMetaRe      = regexp.MustCompile(`(?s)<ADDITIONAL_METADATA>.*?</ADDITIONAL_METADATA>`)
	settingsChgRe  = regexp.MustCompile(`(?s)<USER_SETTINGS_CHANGE>.*?</USER_SETTINGS_CHANGE>`)
)

func unquoteToolArg(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var unq string
		if json.Unmarshal([]byte(s), &unq) == nil {
			return strings.TrimSpace(unq)
		}
		return strings.Trim(s, `"`)
	}
	return s
}

func cleanUserPromptContent(raw string) string {
	if m := userReqBlockRe.FindAllStringSubmatch(raw, -1); len(m) > 0 {
		var parts []string
		for _, sub := range m {
			if txt := strings.TrimSpace(sub[1]); txt != "" {
				parts = append(parts, txt)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n\n")
		}
	}
	s := addMetaRe.ReplaceAllString(raw, "")
	s = settingsChgRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func transcriptPathFor(agyDir, convID string) string {
	if strings.TrimSpace(agyDir) == "" {
		agyDir = vault.AgyDir()
	}
	return filepath.Join(agyDir, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
}

// InspectSessionFiles scans a conversation's read-only transcript.jsonl and brain/<id>/ directory
// to list modified/read files, command count, and generated user-facing artifacts.
func InspectSessionFiles(agyDir, convID string) (SessionArtifacts, error) {
	if strings.TrimSpace(agyDir) == "" {
		agyDir = vault.AgyDir()
	}
	var out SessionArtifacts

	// 1. Scan top-level artifacts inside brain/<id>/ (skip internal hidden dirs & scratch)
	brainDir := filepath.Join(agyDir, "brain", convID)
	if entries, err := os.ReadDir(brainDir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || name == "scratch" {
				continue
			}
			out.Artifacts = append(out.Artifacts, filepath.Join(brainDir, name))
		}
		sort.Strings(out.Artifacts)
	}

	// 2. Scan transcript.jsonl for tool calls
	tp := transcriptPathFor(agyDir, convID)
	f, err := os.Open(tp)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	defer f.Close()

	byPath := map[string]*TouchedFile{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row exportTranscriptRow
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		switch row.Type {
		case "USER_INPUT":
			out.UserTurns++
		case "PLANNER_RESPONSE":
			if strings.TrimSpace(row.Content) != "" {
				out.AssistantReplies++
			}
			for _, tc := range row.ToolCalls {
				name := strings.ToLower(strings.TrimSpace(tc.Name))
				if name == "run_command" {
					out.Commands++
					continue
				}
				pathVal := unquoteToolArg(tc.Args["Path"])
				if pathVal == "" {
					pathVal = unquoteToolArg(tc.Args["path"])
				}
				if pathVal == "" {
					continue
				}
				tf, ok := byPath[pathVal]
				if !ok {
					tf = &TouchedFile{Path: pathVal}
					byPath[pathVal] = tf
				}
				switch name {
				case "edit_file", "replace_file_content", "multi_replace_file_content":
					tf.Edits++
				case "write_file", "write_to_file":
					tf.Writes++
				case "read_file", "view_file":
					tf.Reads++
				}
			}
		}
	}

	list := make([]TouchedFile, 0, len(byPath))
	for _, tf := range byPath {
		list = append(list, *tf)
	}
	sort.Slice(list, func(i, j int) bool {
		mi, mj := list[i].Modified(), list[j].Modified()
		if mi != mj {
			return mi
		}
		ci := list[i].Edits + list[i].Writes
		cj := list[j].Edits + list[j].Writes
		if ci != cj {
			return ci > cj
		}
		if list[i].Reads != list[j].Reads {
			return list[i].Reads > list[j].Reads
		}
		return list[i].Path < list[j].Path
	})
	out.TouchedFiles = list
	return out, sc.Err()
}

// ExportMarkdown converts a conversation's transcript.jsonl into a clean, readable Markdown document.
func ExportMarkdown(agyDir, convID string, meta Session, includeTools bool) (string, error) {
	if strings.TrimSpace(agyDir) == "" {
		agyDir = vault.AgyDir()
	}
	tp := transcriptPathFor(agyDir, convID)
	f, err := os.Open(tp)
	if err != nil {
		return "", fmt.Errorf("transcript not found for %s: %w", convID, err)
	}
	defer f.Close()

	inspected, _ := InspectSessionFiles(agyDir, convID)
	home := vault.HomeDir()

	var b strings.Builder
	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = convID
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- **Conversation ID**: `%s`\n", convID)
	if ws := meta.PrimaryWorkspace(home); ws != "-" {
		fmt.Fprintf(&b, "- **Workspace**: `%s`\n", ws)
	}
	if meta.Model != "" {
		fmt.Fprintf(&b, "- **Model**: `%s`\n", meta.Model)
	}
	fmt.Fprintf(&b, "- **Stats**: %d turns · %d steps · %d compacts · %d commands\n",
		inspected.UserTurns, meta.Steps, meta.Compacts, inspected.Commands)
	fmt.Fprintf(&b, "- **Exported**: %s\n", time.Now().Format("2006-01-02 15:04:05"))

	var modFiles []TouchedFile
	for _, tf := range inspected.TouchedFiles {
		if tf.Modified() {
			modFiles = append(modFiles, tf)
		}
	}
	if len(modFiles) > 0 {
		b.WriteString("\n## Modified Files\n\n")
		for _, tf := range modFiles {
			fmt.Fprintf(&b, "- `%s` (edits: %d, writes: %d)\n", shortenHomePath(tf.Path, home), tf.Edits, tf.Writes)
		}
	}
	if len(inspected.Artifacts) > 0 {
		b.WriteString("\n## Artifacts\n\n")
		for _, a := range inspected.Artifacts {
			fmt.Fprintf(&b, "- `%s`\n", shortenHomePath(a, home))
		}
	}

	b.WriteString("\n---\n\n")

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row exportTranscriptRow
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		ts := formatExportTime(row.CreatedAt)
		switch row.Type {
		case "USER_INPUT":
			cleaned := cleanUserPromptContent(row.Content)
			if cleaned == "" {
				continue
			}
			if ts != "" {
				fmt.Fprintf(&b, "## User (%s)\n\n%s\n\n", ts, cleaned)
			} else {
				fmt.Fprintf(&b, "## User\n\n%s\n\n", cleaned)
			}
		case "CHECKPOINT":
			if ts != "" {
				fmt.Fprintf(&b, "---\n\n> **Context Compaction Checkpoint** (%s · step %d)\n\n---\n\n", ts, row.StepIndex)
			} else {
				fmt.Fprintf(&b, "---\n\n> **Context Compaction Checkpoint** (step %d)\n\n---\n\n", row.StepIndex)
			}
		case "PLANNER_RESPONSE":
			content := strings.TrimSpace(row.Content)
			if content == "" && (!includeTools || len(row.ToolCalls) == 0) {
				continue
			}
			if content != "" {
				if ts != "" {
					fmt.Fprintf(&b, "## Assistant (%s)\n\n%s\n\n", ts, content)
				} else {
					fmt.Fprintf(&b, "## Assistant\n\n%s\n\n", content)
				}
			}
			if includeTools && len(row.ToolCalls) > 0 {
				b.WriteString("<details><summary>Tool calls</summary>\n\n")
				for _, tc := range row.ToolCalls {
					detail := unquoteToolArg(tc.Args["Path"])
					if detail == "" {
						detail = unquoteToolArg(tc.Args["toolSummary"])
					}
					if detail == "" {
						detail = unquoteToolArg(tc.Args["CommandLine"])
					}
					if len(detail) > 100 {
						detail = detail[:97] + "..."
					}
					if detail != "" {
						fmt.Fprintf(&b, "- `%s`: `%s`\n", tc.Name, detail)
					} else {
						fmt.Fprintf(&b, "- `%s`\n", tc.Name)
					}
				}
				b.WriteString("\n</details>\n\n")
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return b.String(), nil
}

func formatExportTime(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Local().Format("2006-01-02 15:04")
	}
	return ""
}

func shortenHomePath(p, home string) string {
	if home == "" {
		return p
	}
	ch := filepath.Clean(home)
	cp := filepath.Clean(p)
	if pathsEqual(cp, ch) {
		return "~"
	}
	if pathHasPrefix(cp, ch+string(os.PathSeparator)) {
		return "~" + cp[len(ch):]
	}
	return cp
}
