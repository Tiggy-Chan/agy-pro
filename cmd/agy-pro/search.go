package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/tui"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func cmdSearch(rest []string) int {
	var terms []string
	cwdOnly := false
	asJSON := false
	surfaceMode := sessions.SurfaceAll
	limit := 20

	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Println(i18n.T("search.usage"))
			return 0
		case a == "--cwd" || a == "-c":
			cwdOnly = true
		case a == "--json":
			asJSON = true
		case a == "--desktop" || a == "--app":
			surfaceMode = sessions.SurfaceDesktop
		case a == "--cli":
			surfaceMode = sessions.SurfaceCLI
		case a == "--all-surfaces" || a == "--all":
			surfaceMode = sessions.SurfaceAll
		case (a == "--limit" || a == "-n") && i+1 < len(rest):
			if n, err := strconv.Atoi(rest[i+1]); err == nil && n > 0 && n <= 200 {
				limit = n
			}
			i++
		case strings.HasPrefix(a, "--limit="):
			if n, err := strconv.Atoi(strings.TrimPrefix(a, "--limit=")); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		default:
			terms = append(terms, a)
		}
	}

	query := strings.TrimSpace(strings.Join(terms, " "))
	if query == "" {
		fmt.Fprintln(os.Stderr, i18n.T("search.usage"))
		return 2
	}

	t0 := time.Now()
	hits, err := sessions.SearchFullTextSurfaces(surfaceMode, query, limit)
	elapsedMs := time.Since(t0).Milliseconds()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	if cwdOnly {
		cwd, _ := os.Getwd()
		filtered := hits[:0]
		for _, h := range hits {
			if h.Session.MatchesDir(cwd) {
				filtered = append(filtered, h)
			}
		}
		hits = filtered
	}

	if asJSON {
		type jsonHit struct {
			ID            string `json:"id"`
			Surface       string `json:"surface,omitempty"`
			Title         string `json:"title"`
			Workspace     string `json:"workspace"`
			Steps         int    `json:"steps"`
			Compacts      int    `json:"compacts"`
			ContextTokens int64  `json:"context_tokens"`
			Model         string `json:"model,omitempty"`
			MatchedIn     string `json:"matched_in"`
			Snippet       string `json:"snippet"`
			ModifiedAt    string `json:"modified_at,omitempty"`
		}
		home := vault.HomeDir()
		out := make([]jsonHit, 0, len(hits))
		for _, h := range hits {
			mod := ""
			if !h.Session.ModifiedAt.IsZero() {
				mod = h.Session.ModifiedAt.Format(time.RFC3339)
			}
			out = append(out, jsonHit{
				ID:            h.Session.ID,
				Surface:       h.Session.Surface,
				Title:         h.Session.Title,
				Workspace:     h.Session.PrimaryWorkspace(home),
				Steps:         h.Session.Steps,
				Compacts:      h.Session.Compacts,
				ContextTokens: h.Session.ContextTokens,
				Model:         h.Session.Model,
				MatchedIn:     h.MatchedIn,
				Snippet:       strings.ReplaceAll(strings.ReplaceAll(h.Snippet, sessions.SnippetMarkOpen, ""), sessions.SnippetMarkClose, ""),
				ModifiedAt:    mod,
			})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"query":      query,
			"count":      len(out),
			"elapsed_ms": elapsedMs,
			"hits":       out,
		})
		return 0
	}

	if len(hits) == 0 {
		fmt.Printf("%s %s\n", ui.SAmberB.Render("!"), i18n.T("search.empty", query))
		return 0
	}

	termW := ui.TerminalColumns(104)
	cardW := termW
	if cardW > 112 {
		cardW = 112
	}
	if cardW < 64 {
		cardW = 64
	}
	innerW := cardW - 6
	home := vault.HomeDir()
	now := time.Now()

	var b strings.Builder
	b.WriteString(ui.Brand("agy-pro") + " " + ui.SDim.Render("· "+i18n.T("search.header", query, len(hits), elapsedMs)) + "\n")
	b.WriteString(ui.Hairline(innerW) + "\n")

	for i, h := range hits {
		s := h.Session
		shortID := s.ID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		var meta []string
		if s.Surface == sessions.SurfaceDesktop {
			meta = append(meta, ui.SAccent.Render("app"))
		}
		meta = append(meta, ui.SHeadDim.Render(shortID))
		if ws := s.PrimaryWorkspace(home); ws != "-" {
			meta = append(meta, ui.SDim.Render(ui.Truncate(ws, 26)))
		}
		meta = append(meta, ui.SDim.Render(i18n.T("ui.sessions.steps", s.Steps)))
		if s.Compacts > 0 {
			meta = append(meta, ui.SAmber.Render(i18n.T("ui.sessions.stat_cmp", s.Compacts)))
		}
		if s.ContextTokens > 0 {
			meta = append(meta, ui.SHeadDim.Render(sessions.FmtContextTokens(s.ContextTokens)))
		}
		meta = append(meta, ui.SDim.Render(sessions.FmtRelativeTime(s.ModifiedAt, now)))

		metaStr := strings.Join(meta, ui.SDim.Render(" · "))
		availTitleW := innerW - 6 - ui.DisplayWidth(metaStr)
		if availTitleW < 14 {
			fmt.Fprintf(&b, "%s %s\n    %s\n",
				ui.SAccentB.Render(fmt.Sprintf("%2d.", i+1)),
				ui.SBold.Render(ui.Truncate(s.Title, innerW-5)),
				metaStr)
		} else {
			fmt.Fprintf(&b, "%s %s  %s\n",
				ui.SAccentB.Render(fmt.Sprintf("%2d.", i+1)),
				ui.SBold.Render(ui.Truncate(s.Title, availTitleW)),
				metaStr)
		}
		if h.Snippet != "" {
			tag := ui.SDim.Render("[" + h.MatchedIn + "] ")
			b.WriteString("    " + tag + tui.RenderHighlightedSnippet(h.Snippet, innerW-12) + "\n")
		}
		if i < len(hits)-1 {
			b.WriteByte('\n')
		}
	}

	fmt.Println(ui.RenderCard(strings.TrimRight(b.String(), "\n"), cardW, ui.ColorRule))
	firstID := hits[0].Session.ID
	if len(firstID) > 8 {
		firstID = firstID[:8]
	}
	fmt.Printf("  %s\n", ui.SDim.Render(i18n.T("search.footer_hint", "agy-pro resume "+firstID, "agy-pro resume")))
	return 0
}
