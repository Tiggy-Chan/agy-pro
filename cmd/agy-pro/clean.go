package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

func cmdClean(rest []string) int {
	apply := false
	asJSON := false
	surfaceMode := sessions.SurfaceCLI
	for _, a := range rest {
		switch a {
		case "-h", "--help":
			fmt.Println(i18n.T("clean.usage"))
			return 0
		case "--apply", "--yes", "-y":
			apply = true
		case "--json":
			asJSON = true
		case "--desktop", "--app":
			surfaceMode = sessions.SurfaceDesktop
		case "--cli":
			surfaceMode = sessions.SurfaceCLI
		case "--all-surfaces", "--all":
			surfaceMode = sessions.SurfaceAll
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	rep := sessions.AuditDiskSurfaces(surfaceMode)

	if apply {
		freed, removed := sessions.CleanSafe(rep)
		tmpRemoved, tmpFreed := vault.CleanupStaleTempDirs(vault.DefaultStateDir(), 2*time.Hour)
		removed += tmpRemoved
		freed += tmpFreed
		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(map[string]any{
				"applied":       true,
				"removed_items": removed,
				"freed_bytes":   freed,
				"report":        rep,
			})
			return 0
		}
		if removed == 0 {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("clean.nothing"))
		} else {
			fmt.Printf("%s %s\n", ui.SGoodB.Render("✓"), i18n.T("clean.done", removed, sessions.FmtBytes(freed)))
		}
		return 0
	}

	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return 0
	}

	termW := ui.TerminalColumns(96)
	cardW := termW
	if cardW > 104 {
		cardW = 104
	}
	if cardW < 62 {
		cardW = 62
	}
	innerW := cardW - 6

	var b strings.Builder
	b.WriteString(ui.Brand("agy-pro") + " " + ui.SDim.Render(fmt.Sprintf("· %s (%dms)", i18n.T("clean.title"), rep.ElapsedMs)) + "\n")
	b.WriteString(ui.Hairline(innerW) + "\n")
	b.WriteString(ui.SBold.Render(i18n.T("clean.total", sessions.FmtBytes(rep.TotalBytes))) + "  " +
		ui.SDim.Render(fmt.Sprintf("conversations %s · brain %s · log %s",
			sessions.FmtBytes(rep.ConversationsBytes),
			sessions.FmtBytes(rep.BrainBytes),
			sessions.FmtBytes(rep.LogsBytes))) + "\n\n")

	if len(rep.TopSessions) > 0 {
		b.WriteString(ui.SHead.Render(i18n.T("clean.top_sessions")) + "\n")
		maxRows := 8
		if len(rep.TopSessions) < maxRows {
			maxRows = len(rep.TopSessions)
		}
		rows := make([][]string, 0, maxRows)
		for i := 0; i < maxRows; i++ {
			r := rep.TopSessions[i]
			shortID := r.ID
			if len(shortID) > 8 {
				shortID = shortID[:8]
			}
			title := ui.Truncate(r.Title, innerW-48)
			if r.Surface == sessions.SurfaceDesktop {
				title = ui.SAccent.Render("[app] ") + title
			}
			if r.Open {
				title = ui.SGood.Render("● ") + title
			}
			rows = append(rows, []string{
				ui.SHeadDim.Render(shortID),
				title,
				ui.SDim.Render(sessions.FmtBytes(r.DBBytes)),
				ui.SDim.Render(sessions.FmtBytes(r.BrainBytes)),
				ui.SBold.Render(sessions.FmtBytes(r.TotalBytes)),
			})
		}
		headers := []string{"ID", "SESSION", "DB", "BRAIN", "TOTAL"}
		aligns := []ui.Align{ui.AlignLeft, ui.AlignLeft, ui.AlignRight, ui.AlignRight, ui.AlignRight}
		b.WriteString(ui.RenderTable(headers, rows, aligns, innerW, 1) + "\n\n")
	}

	b.WriteString(ui.Hairline(innerW) + "\n")
	if rep.ReclaimableBytes() > 0 {
		b.WriteString(ui.SAmber.Render("! ") + i18n.T("clean.reclaimable",
			sessions.FmtBytes(rep.ReclaimableBytes()),
			len(rep.OldLogFiles), sessions.FmtBytes(rep.OldLogBytes),
			len(rep.OrphanBrainDirs), sessions.FmtBytes(rep.OrphanBrainBytes)) + "\n")
		b.WriteString(ui.SDim.Render("  " + i18n.T("clean.apply_hint")))
	} else {
		b.WriteString(ui.SGood.Render("✓ ") + ui.SDim.Render(i18n.T("clean.already_clean")))
	}

	fmt.Println(ui.RenderCard(b.String(), cardW, ui.ColorRule))
	return 0
}
