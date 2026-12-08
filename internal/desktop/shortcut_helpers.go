package desktop

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// BuildDarwinAppBundle creates a native macOS .app bundle (Spotlight & Dock friendly,
// no stray Terminal window) launching `agy-pro app`.
func BuildDarwinAppBundle(destAppDir, agyProBin, iconSrc string) error {
	if strings.ContainsAny(agyProBin, "\r\n\x00") || strings.TrimSpace(agyProBin) == "" {
		return fmt.Errorf("invalid executable path for macOS app bundle")
	}
	contentsDir := filepath.Join(destAppDir, "Contents")
	macosDir := filepath.Join(contentsDir, "MacOS")
	resDir := filepath.Join(contentsDir, "Resources")
	if err := os.MkdirAll(macosDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(resDir, 0o755); err != nil {
		return err
	}

	hasIcon := false
	if strings.TrimSpace(iconSrc) != "" {
		if in, err := os.Open(iconSrc); err == nil {
			outPath := filepath.Join(resDir, "AppIcon.icns")
			if out, wErr := os.OpenFile(outPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644); wErr == nil {
				if _, cpErr := io.Copy(out, in); cpErr == nil {
					hasIcon = true
				}
				_ = out.Close()
			}
			_ = in.Close()
		}
	}

	iconEntry := ""
	if hasIcon {
		iconEntry = "\t<key>CFBundleIconFile</key>\n\t<string>AppIcon</string>\n"
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>Antigravity (agy-pro)</string>
	<key>CFBundleDisplayName</key>
	<string>Antigravity (agy-pro)</string>
	<key>CFBundleIdentifier</key>
	<string>com.agypro.antigravity.launcher</string>
	<key>CFBundleVersion</key>
	<string>%s</string>
	<key>CFBundleShortVersionString</key>
	<string>%s</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleExecutable</key>
	<string>launcher</string>
%s	<key>LSUIElement</key>
	<true/>
	<key>NSHighResolutionCapable</key>
	<true/>
</dict>
</plist>
`, vault.Version, vault.Version, iconEntry)
	if err := os.WriteFile(filepath.Join(contentsDir, "Info.plist"), []byte(plist), 0o644); err != nil {
		return err
	}

	escaped := strings.ReplaceAll(agyProBin, "'", `'\''`)
	launcher := fmt.Sprintf("#!/bin/sh\nexport PATH=\"/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH\"\nexec '%s' app \"$@\"\n", escaped)
	if err := os.WriteFile(filepath.Join(macosDir, "launcher"), []byte(launcher), 0o755); err != nil {
		return err
	}
	return nil
}

// psSingleQuote escapes ASCII and Unicode smart single-quote delimiters recognized by
// Windows PowerShell 5.1 (', U+2018, U+2019, U+201A, U+201B) inside single-quoted literals.
func psSingleQuote(s string) string {
	esc := strings.NewReplacer(
		"'", "''",
		"\u2018", "\u2018\u2018",
		"\u2019", "\u2019\u2019",
		"\u201a", "\u201a\u201a",
		"\u201b", "\u201b\u201b",
	).Replace(s)
	return "'" + esc + "'"
}

// EncodePowerShellUTF16LE encodes a PowerShell script for `-EncodedCommand` (UTF-16LE Base64),
// completely avoiding Win32 argv quote stripping and OEM codepage corruption on non-ASCII paths.
func EncodePowerShellUTF16LE(script string) string {
	u16 := utf16.Encode([]rune(script))
	raw := make([]byte, len(u16)*2)
	for i, c := range u16 {
		raw[i*2] = byte(c)
		raw[i*2+1] = byte(c >> 8)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// BuildWindowsShortcutScript constructs an injection-safe PowerShell WScript.Shell
// command that creates a native Windows Start Menu / Desktop .lnk shortcut.
func BuildWindowsShortcutScript(lnkPath, agyProBin, iconPath string) (string, error) {
	for _, s := range []string{lnkPath, agyProBin, iconPath} {
		if strings.ContainsAny(s, "\r\n\x00") {
			return "", fmt.Errorf("invalid control character in shortcut path")
		}
	}
	if strings.TrimSpace(lnkPath) == "" || strings.TrimSpace(agyProBin) == "" {
		return "", fmt.Errorf("shortcut path and executable path are required")
	}
	var b strings.Builder
	b.WriteString("$ws = New-Object -ComObject WScript.Shell; ")
	fmt.Fprintf(&b, "$sc = $ws.CreateShortcut(%s); ", psSingleQuote(lnkPath))
	fmt.Fprintf(&b, "$sc.TargetPath = %s; ", psSingleQuote(agyProBin))
	b.WriteString("$sc.Arguments = 'app'; ")
	b.WriteString("$sc.WindowStyle = 7; ")
	b.WriteString("$sc.Description = 'Antigravity Desktop (agy-pro 429 hot-swap)'; ")
	if strings.TrimSpace(iconPath) != "" {
		fmt.Fprintf(&b, "$sc.IconLocation = %s; ", psSingleQuote(iconPath+",0"))
	}
	b.WriteString("$sc.Save()")
	return b.String(), nil
}
