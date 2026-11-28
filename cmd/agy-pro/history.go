package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/tui"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func copyToClipboard(text string) error {
	var candidates [][]string
	switch runtime.GOOS {
	case "darwin":
		candidates = [][]string{{"pbcopy"}}
	case "windows":
		candidates = [][]string{{"cmd", "/c", "clip"}}
	default:
		candidates = [][]string{
			{"wl-copy"},
			{"xclip", "-selection", "clipboard"},
			{"xsel", "--clipboard", "--input"},
		}
	}
	for _, argv := range candidates {
		bin, err := exec.LookPath(argv[0])
		if err != nil {
			continue
		}
		cmd := exec.Command(bin, argv[1:]...)
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err == nil {
			return nil
		}
	}
	return errors.New("no clipboard utility found")
}

func cmdHistory(v *vault.Vault, rest []string) int {
	var terms []string
	cwdOnly := false
	asJSON := false
	plain := false
	includeSlash := false
	limit := 300

	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("history.usage"))
			return 0
		case a == "--cwd" || a == "-c":
			cwdOnly = true
		case a == "--json":
			asJSON = true
		case a == "--plain" || a == "-p":
			plain = true
		case a == "--all" || a == "--slash":
			includeSlash = true
		case (a == "--limit" || a == "-n") && i+1 < len(rest):
			if n, err := strconv.Atoi(rest[i+1]); err == nil && n > 0 && n <= 2000 {
				limit = n
			}
			i++
		case strings.HasPrefix(a, "--limit="):
			if n, err := strconv.Atoi(strings.TrimPrefix(a, "--limit=")); err == nil && n > 0 && n <= 2000 {
				limit = n
			}
		default:
			terms = append(terms, a)
		}
	}

	query := strings.TrimSpace(strings.Join(terms, " "))
	entries, err := sessions.LoadHistory("", limit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	if len(entries) == 0 {
		fmt.Printf("%s %s\n", ui.SAmberB.Render("!"), i18n.T("history.empty"))
		return 0
	}

	cwd, _ := os.Getwd()
	isTTY := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))

	if !asJSON && !plain && isTTY {
		picked, pickErr := tui.RunHistoryPicker(entries, cwd, query)
		if pickErr != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), pickErr)
			return 1
		}
		switch picked.Action {
		case tui.HistoryPickCopy:
			if err := copyToClipboard(picked.Entry.Text); err != nil {
				fmt.Println(picked.Entry.Text)
			} else {
				fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("history.copied", ui.Truncate(picked.Entry.OneLine(), 60)))
			}
			return 0
		case tui.HistoryPickResume:
			if picked.Entry.ConversationID != "" {
				return cmdRun(v, []string{"--resume", picked.Entry.ConversationID}, runOptions{autoSwitch: true})
			}
			return 0
		default:
			return 0
		}
	}

	// Filter for non-interactive / --plain / --json output
	filtered := make([]sessions.PromptEntry, 0, len(entries))
	for _, e := range entries {
		if cwdOnly && !e.MatchesDir(cwd) {
			continue
		}
		if !includeSlash && e.IsSlash() && query == "" {
			continue
		}
		if !e.MatchesQuery(query) {
			continue
		}
		filtered = append(filtered, e)
		if len(filtered) >= 50 && !asJSON {
			break
		}
	}

	home := vault.HomeDir()
	if asJSON {
		type jsonEntry struct {
			Text           string `json:"text"`
			Timestamp      string `json:"timestamp,omitempty"`
			Workspace      string `json:"workspace"`
			ConversationID string `json:"conversation_id,omitempty"`
			Kind           string `json:"kind"`
		}
		out := make([]jsonEntry, 0, len(filtered))
		for _, e := range filtered {
			ts := ""
			if !e.Timestamp.IsZero() {
				ts = e.Timestamp.Format(time.RFC3339)
			}
			out = append(out, jsonEntry{
				Text:           e.Text,
				Timestamp:      ts,
				Workspace:      e.ShortWorkspace(home),
				ConversationID: e.ConversationID,
				Kind:           e.Kind,
			})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"count": len(out), "entries": out})
		return 0
	}

	if len(filtered) == 0 {
		fmt.Printf("%s %s\n", ui.SAmberB.Render("!"), i18n.T("history.empty_match"))
		return 0
	}

	now := time.Now()
	for i, e := range filtered {
		shortID := e.ConversationID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		fmt.Printf("%s %s  %s\n",
			ui.SAccentB.Render(fmt.Sprintf("%2d.", i+1)),
			e.OneLine(),
			ui.SDim.Render(fmt.Sprintf("[%s · %s · %s]", e.ShortWorkspace(home), shortID, sessions.FmtRelativeTime(e.Timestamp, now))))
	}
	return 0
}
