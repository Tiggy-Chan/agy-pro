//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// FindDesktopBinary locates Antigravity.exe on Windows.
func FindDesktopBinary() string {
	if ov := strings.TrimSpace(os.Getenv("AGY_PRO_DESKTOP_BIN")); ov != "" {
		if info, err := os.Stat(ov); err == nil && vault.IsExecutableFile(ov, info) {
			return ov
		}
	}
	localApp := os.Getenv("LOCALAPPDATA")
	if localApp == "" {
		localApp = filepath.Join(vault.HomeDir(), "AppData", "Local")
	}
	progFiles := os.Getenv("ProgramFiles")
	candidates := []string{
		filepath.Join(localApp, "Programs", "Antigravity", "Antigravity.exe"),
		filepath.Join(localApp, "Antigravity", "Antigravity.exe"),
	}
	if progFiles != "" {
		candidates = append(candidates, filepath.Join(progFiles, "Antigravity", "Antigravity.exe"))
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && vault.IsExecutableFile(c, info) {
			return c
		}
	}
	if p, err := exec.LookPath("Antigravity.exe"); err == nil {
		return p
	}
	return ""
}

// FindRunningDesktopPIDs lists running Antigravity.exe processes on Windows.
func FindRunningDesktopPIDs() []int {
	out, err := exec.Command("tasklist", "/FI", "IMAGENAME eq Antigravity.exe", "/FO", "CSV", "/NH").Output()
	if err != nil {
		return nil
	}
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(strings.ToLower(line), `"antigravity.exe"`) {
			continue
		}
		fields := strings.Split(line, `","`)
		if len(fields) < 2 {
			continue
		}
		pidStr := strings.Trim(fields[1], `" `)
		if pid, pErr := strconv.Atoi(pidStr); pErr == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

func cancelDesktopProcess(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	if err := exec.Command("taskkill", "/PID", strconv.Itoa(proc.Pid), "/T").Run(); err == nil {
		return nil
	}
	return proc.Kill()
}

func StopDesktopProcesses(pids []int, timeout time.Duration) error {
	_ = exec.Command("taskkill", "/IM", "Antigravity.exe", "/T").Run()
	half := time.Now().Add(timeout / 2)
	for time.Now().Before(half) {
		if len(FindRunningDesktopPIDs()) == 0 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Escalate to forced tree kill for tray/background Electron processes that ignore WM_CLOSE.
	_ = exec.Command("taskkill", "/IM", "Antigravity.exe", "/T", "/F").Run()
	deadline := time.Now().Add(timeout / 2)
	for time.Now().Before(deadline) {
		if len(FindRunningDesktopPIDs()) == 0 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("Antigravity.exe did not exit within %s", timeout)
}

func InstallShortcut(agyProBin string) (string, error) {
	if strings.ContainsAny(agyProBin, "\r\n\x00\"") {
		return "", fmt.Errorf("invalid character in executable path")
	}
	var dir string
	if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
		dir = filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs")
	} else {
		dir = filepath.Join(vault.HomeDir(), "Desktop")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	lnkDst := filepath.Join(dir, "Antigravity (agy-pro).lnk")
	iconPath := FindDesktopBinary()
	if script, sErr := BuildWindowsShortcutScript(lnkDst, agyProBin, iconPath); sErr == nil {
		encoded := EncodePowerShellUTF16LE(script)
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-EncodedCommand", encoded)
		if err := cmd.Run(); err == nil {
			if _, statErr := os.Stat(lnkDst); statErr == nil {
				return lnkDst, nil
			}
		}
	}

	// Fallback to .cmd launcher on Desktop if PowerShell WScript.Shell is unavailable.
	// Switch cmd.exe to UTF-8 (chcp 65001) so non-ASCII / CJK user profile paths never mojibake.
	deskDir := filepath.Join(vault.HomeDir(), "Desktop")
	if err := os.MkdirAll(deskDir, 0o755); err != nil {
		return "", err
	}
	esc := strings.ReplaceAll(agyProBin, "%", "%%")
	dst := filepath.Join(deskDir, "Antigravity (agy-pro).cmd")
	content := fmt.Sprintf("@echo off\r\nchcp 65001 >nul\r\nstart \"\" /B \"%s\" app %%*\r\n", esc)
	if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
		return "", err
	}
	return dst, nil
}
