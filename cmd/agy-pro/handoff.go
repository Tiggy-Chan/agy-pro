package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/sessions"
	"github.com/Tiggy-Chan/agy-pro/internal/ui"
)

func cmdHandoff(args []string) int {
	var convID, toSurf, fromSurf string
	force := false
	dryRun := false
	asJSON := false

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help" || a == "help":
			fmt.Println("Usage: agy-pro handoff <conversation-id> --to <desktop|cli> [--from <cli|desktop>] [--force] [--dry-run] [--json]")
			return 0
		case a == "--to" && i+1 < len(args):
			toSurf = args[i+1]
			i++
		case strings.HasPrefix(a, "--to="):
			toSurf = strings.TrimPrefix(a, "--to=")
		case a == "--from" && i+1 < len(args):
			fromSurf = args[i+1]
			i++
		case strings.HasPrefix(a, "--from="):
			fromSurf = strings.TrimPrefix(a, "--from=")
		case a == "--force" || a == "-f":
			force = true
		case a == "--dry-run":
			dryRun = true
		case a == "--json":
			asJSON = true
		case !strings.HasPrefix(a, "-") && convID == "":
			convID = a
		default:
			fmt.Fprintf(os.Stderr, "%s %s\n", ui.SRedB.Render(i18n.T("common.error_prefix")), i18n.T("common.unknown_flag", a))
			return 2
		}
	}

	if strings.TrimSpace(convID) == "" || strings.TrimSpace(toSurf) == "" {
		fmt.Fprintln(os.Stderr, "Usage: agy-pro handoff <conversation-id> --to <desktop|cli> [--force] [--dry-run] [--json]")
		return 2
	}

	res, err := sessions.HandoffSession(sessions.HandoffOptions{
		ConvID:      convID,
		FromSurface: fromSurf,
		ToSurface:   toSurf,
		Force:       force,
		DryRun:      dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.SRedB.Render(i18n.T("common.error_prefix")), err)
		return 1
	}

	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return 0
	}

	shortID := res.ConvID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	verb := "Cloned"
	if res.DryRun {
		verb = "Dry-run preview"
	}
	fmt.Printf("%s %s %s (%s) %s → %s (%s",
		ui.SGoodB.Render("✓"),
		verb,
		ui.SBold.Render(shortID),
		ui.SDim.Render(ui.Truncate(res.Title, 44)),
		ui.SHeadDim.Render(res.FromSurface),
		ui.SAccentB.Render(res.ToSurface),
		sessions.FmtBytes(res.CopiedDBBytes),
	)
	if res.CopiedBrain {
		fmt.Print(" + brain/")
	}
	if res.SummarySynced {
		fmt.Print(" + summary")
	}
	fmt.Println(")")
	if res.SummaryWarning != "" {
		fmt.Fprintf(os.Stderr, "  %s summary sync warning: %s\n", ui.SAmber.Render("!"), res.SummaryWarning)
	}
	if !res.DryRun {
		if res.ToSurface == sessions.SurfaceDesktop {
			fmt.Printf("  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render("Open or restart Antigravity Desktop (`agy-pro app`) to continue this session."))
		} else {
			fmt.Printf("  %s %s\n", ui.SDim.Render("·"), ui.SDim.Render("Run `agy-pro resume "+shortID+"` to continue this session in CLI."))
		}
	}
	return 0
}
