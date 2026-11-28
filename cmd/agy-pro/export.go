package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func cmdExport(rest []string) int {
	var targetID, outPath string
	includeTools := false
	filesOnly := false
	asJSON := false

	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("export.usage"))
			return 0
		case (a == "-o" || a == "--output") && i+1 < len(rest):
			outPath = rest[i+1]
			i++
		case strings.HasPrefix(a, "--output="):
			outPath = strings.TrimPrefix(a, "--output=")
		case a == "--tools" || a == "--full":
			includeTools = true
		case a == "--files" || a == "-f":
			filesOnly = true
		case a == "--json":
			asJSON = true
		case !strings.HasPrefix(a, "-") && targetID == "":
			targetID = a
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	list, _ := sessions.List("", 500)
	if targetID == "" {
		// Default to most recent conversation in current directory (or globally)
		cwd, _ := os.Getwd()
		for _, s := range list {
			if s.MatchesDir(cwd) {
				targetID = s.ID
				break
			}
		}
		if targetID == "" && len(list) > 0 {
			targetID = list[0].ID
		}
	}
	if targetID == "" {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("export.no_session"))
		return 1
	}

	// Resolve short ID prefix cleanly
	var matched sessions.Session
	var hits []sessions.Session
	low := strings.ToLower(strings.TrimSpace(targetID))
	for _, s := range list {
		if strings.ToLower(s.ID) == low {
			hits = []sessions.Session{s}
			break
		}
		if strings.HasPrefix(strings.ToLower(s.ID), low) {
			hits = append(hits, s)
		}
	}
	if len(hits) == 1 {
		matched = hits[0]
	} else if len(hits) > 1 {
		fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("export.ambiguous_id", targetID, len(hits)))
		return 2
	} else {
		matched = sessions.Session{ID: targetID, Title: targetID}
	}

	if filesOnly {
		art, err := sessions.InspectSessionFiles("", matched.ID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{
				"conversation_id": matched.ID,
				"title":           matched.Title,
				"summary":         art,
			})
			return 0
		}
		home := vault.HomeDir()
		termW := ui.TerminalColumns(96)
		cardW := termW
		if cardW > 106 {
			cardW = 106
		}
		if cardW < 62 {
			cardW = 62
		}
		innerW := cardW - 6
		var b strings.Builder
		shortID := matched.ID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		b.WriteString(ui.Brand("agy-pro") + " " + ui.SDim.Render("· "+i18n.T("export.files_title", ui.Truncate(matched.Title, innerW-30), shortID)) + "\n")
		b.WriteString(ui.Hairline(innerW) + "\n")

		modCount := 0
		for _, tf := range art.TouchedFiles {
			if tf.Modified() {
				modCount++
			}
		}
		if modCount == 0 && len(art.Artifacts) == 0 {
			b.WriteString(ui.SDim.Render("  " + i18n.T("export.files_empty")))
		} else {
			if modCount > 0 {
				b.WriteString(ui.SHead.Render(i18n.T("export.modified_files", modCount)) + "\n")
				for _, tf := range art.TouchedFiles {
					if !tf.Modified() {
						continue
					}
					disp := tf.Path
					if strings.HasPrefix(disp, home+string(os.PathSeparator)) {
						disp = "~" + disp[len(home):]
					}
					b.WriteString(fmt.Sprintf("  %s %s  %s\n",
						ui.SGood.Render("M"),
						ui.Truncate(disp, innerW-24),
						ui.SDim.Render(fmt.Sprintf("edit:%d write:%d", tf.Edits, tf.Writes))))
				}
			}
			if len(art.Artifacts) > 0 {
				if modCount > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(ui.SHead.Render(i18n.T("export.artifacts_head", len(art.Artifacts))) + "\n")
				for _, a := range art.Artifacts {
					b.WriteString("  " + ui.SAccent.Render("✦ ") + filepath.Base(a) + "\n")
				}
			}
		}
		fmt.Println(ui.RenderCard(strings.TrimRight(b.String(), "\n"), cardW, ui.ColorRule))
		return 0
	}

	md, err := sessions.ExportMarkdown("", matched.ID, matched, includeTools)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	if outPath == "-" {
		_, _ = os.Stdout.WriteString(md)
		return 0
	}
	if outPath == "" {
		shortID := matched.ID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		outPath = fmt.Sprintf("agy-session-%s.md", shortID)
	}
	if err := os.WriteFile(outPath, []byte(md), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}
	fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("export.ok", ui.SBold.Render(outPath), sessions.FmtBytes(int64(len(md)))))
	return 0
}
