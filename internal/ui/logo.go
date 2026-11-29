package ui

import (
	_ "embed"
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

//go:embed logo.png
var logoPNG []byte

func pxColor(hex, s string) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)).Render(s)
}

// InlineImageProtocol detects whether stdout is a live TTY supporting pixel-exact inline PNGs:
//   - "kitty" : Kitty Graphics Protocol (Ghostty, Kitty, WezTerm, Konsole)
//   - "iterm" : iTerm2 OSC 1337 inline images (iTerm2, Warp, VS Code, Tabby, Hyper)
//   - ""      : standard text mode (macOS Terminal.app, Windows Terminal, SSH, pipes, tests)
func InlineImageProtocol() string {
	if v := strings.TrimSpace(os.Getenv("AGY_PRO_NO_IMAGE")); v == "1" || strings.EqualFold(v, "true") {
		return ""
	}
	if !term.IsTerminal(int(os.Stdout.Fd())) {
		return ""
	}
	if os.Getenv("TMUX") != "" || os.Getenv("STY") != "" {
		return ""
	}
	tp := strings.ToLower(strings.TrimSpace(os.Getenv("TERM_PROGRAM")))
	termEnv := strings.ToLower(strings.TrimSpace(os.Getenv("TERM")))

	if os.Getenv("KITTY_WINDOW_ID") != "" || strings.Contains(termEnv, "kitty") ||
		tp == "ghostty" || strings.Contains(termEnv, "ghostty") ||
		tp == "wezterm" || os.Getenv("KONSOLE_VERSION") != "" {
		return "kitty"
	}
	if os.Getenv("ITERM_SESSION_ID") != "" ||
		tp == "iterm.app" || tp == "warpterminal" || tp == "vscode" ||
		tp == "tabby" || tp == "hyper" {
		return "iterm"
	}
	return ""
}

func encodeKittyPNG(pngData []byte, cols, rows int) string {
	b64 := base64.StdEncoding.EncodeToString(pngData)
	const chunkSize = 4096
	var b strings.Builder
	for i := 0; i < len(b64); i += chunkSize {
		end := i + chunkSize
		more := 1
		if end >= len(b64) {
			end = len(b64)
			more = 0
		}
		if i == 0 {
			fmt.Fprintf(&b, "\x1b_Ga=T,f=100,c=%d,r=%d,C=1,q=2,m=%d;%s\x1b\\", cols, rows, more, b64[i:end])
		} else {
			fmt.Fprintf(&b, "\x1b_Gm=%d;%s\x1b\\", more, b64[i:end])
		}
	}
	return b.String()
}

func encodeITermPNG(pngData []byte, cols, rows int) string {
	b64 := base64.StdEncoding.EncodeToString(pngData)
	return fmt.Sprintf("\x1b]1337;File=name=bG9nby5wbmc=;inline=1;width=%d;height=%d;preserveAspectRatio=1:%s\x07", cols, rows, b64)
}

// PixelLogoLines returns agy-pro's 5-row x 15-col stylized pixel terminal emblem:
// the Antigravity pixel arch framing a 4-color Gemini four-pointed sparkle (pure foreground,
// adapting cleanly to both dark and light terminals with zero stray background blocks).
func PixelLogoLines() []string {
	return []string{
		"     " + pxColor("#F8B62D", "██") + pxColor("#F48231", "█") + pxColor("#F25D36", "██") + "     ",
		"   " + pxColor("#9EC944", "██") + pxColor("#ECA730", "██") + pxColor("#F46B33", "███") + pxColor("#E7453A", "██") + "   ",
		"  " + pxColor("#65BF54", "██") + pxColor("#4FA785", "██") + "   " + pxColor("#647CE0", "██") + pxColor("#9454AE", "██") + "  ",
		"  " + pxColor("#46B36D", "██") + "  " + pxColor("#FBBC04", "▄") + pxColor("#FC413D", "█") + pxColor("#3186FF", "▄") + "  " + pxColor("#3B7AF5", "██") + "  ",
		pxColor("#63ACFA", "██") + pxColor("#4D96F7", "██") + "  " + pxColor("#FBBC04", "▀") + pxColor("#00B95C", "█") + pxColor("#3186FF", "▀") + "  " + pxColor("#387BF5", "██") + pxColor("#4285F4", "██"),
	}
}

// centerRightLines vertically aligns non-empty right-hand lines against totalRows (5).
func centerRightLines(rightLines []string, totalRows int) []string {
	trimmed := make([]string, len(rightLines))
	copy(trimmed, rightLines)
	for len(trimmed) > 0 && trimmed[len(trimmed)-1] == "" {
		trimmed = trimmed[:len(trimmed)-1]
	}
	out := make([]string, totalRows)
	offset := 0
	if len(trimmed) < totalRows {
		offset = (totalRows - len(trimmed)) / 2
	}
	for i, ln := range trimmed {
		if offset+i < totalRows {
			out[offset+i] = ln
		}
	}
	return out
}

// RenderLogoBanner renders the logo on the left beside up to 5 lines of text on the right.
// On modern inline-image terminals (Ghostty/Kitty/iTerm2/WezTerm/Warp/VS Code) it emits the
// full-resolution 256x256 Retina PNG directly; elsewhere (macOS Terminal.app, Windows Terminal,
// SSH, pipes) it renders the crisp 5-row stylized pixel emblem matching official agy's aesthetic.
func RenderLogoBanner(rightLines []string) string {
	if proto := InlineImageProtocol(); proto != "" && len(logoPNG) > 0 {
		const imgCols = 11
		const imgRows = 5
		aligned := centerRightLines(rightLines, imgRows)
		pad := strings.Repeat(" ", imgCols)
		var b strings.Builder
		b.WriteString(strings.Repeat("\n", imgRows-1))
		fmt.Fprintf(&b, "\x1b[%dA", imgRows-1)
		b.WriteString("\x1b7  ")
		if proto == "kitty" {
			b.WriteString(encodeKittyPNG(logoPNG, imgCols, imgRows))
		} else {
			b.WriteString(encodeITermPNG(logoPNG, imgCols, imgRows))
		}
		b.WriteString("\x1b8")
		for i := 0; i < imgRows; i++ {
			b.WriteString("  " + pad)
			if aligned[i] != "" {
				b.WriteString("   " + aligned[i])
			}
			if i < imgRows-1 {
				b.WriteByte('\n')
			}
		}
		return b.String()
	}
	return RenderLogoBannerWidth(rightLines, 0)
}

// RenderLogoBannerWidth renders the text-safe 5-row pixel logo banner constrained to maxWidth
// (when > 0), truncating only the right-hand text column so bordered cards never wrap and split the logo.
func RenderLogoBannerWidth(rightLines []string, maxWidth int) string {
	logo := PixelLogoLines()
	aligned := centerRightLines(rightLines, len(logo))
	const leftCols = 2 + 15 + 3 // "  " + 15 logo cols + "   "
	maxRight := 0
	if maxWidth > leftCols+8 {
		maxRight = maxWidth - leftCols
	}
	var b strings.Builder
	for i, l := range logo {
		b.WriteString("  " + l)
		if aligned[i] != "" {
			rt := aligned[i]
			if maxRight > 0 && lipgloss.Width(rt) > maxRight {
				rt = lipgloss.NewStyle().MaxWidth(maxRight).Render(rt)
			}
			b.WriteString("   " + rt)
		}
		if i < len(logo)-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}
