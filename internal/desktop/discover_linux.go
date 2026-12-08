//go:build linux

package desktop

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

// FindDesktopBinary locates the installed Antigravity Desktop App executable on Linux.
func FindDesktopBinary() string {
	if ov := strings.TrimSpace(os.Getenv("AGY_PRO_DESKTOP_BIN")); ov != "" {
		if info, err := os.Stat(ov); err == nil && vault.IsExecutableFile(ov, info) {
			return ov
		}
	}
	candidates := []string{
		"/opt/Antigravity/antigravity",
		"/usr/bin/antigravity",
		filepath.Join(vault.HomeDir(), ".local", "bin", "antigravity"),
		"/snap/bin/antigravity",
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && vault.IsExecutableFile(c, info) {
			return c
		}
	}
	if p, err := exec.LookPath("antigravity"); err == nil {
		return p
	}
	return ""
}

// FindRunningDesktopPIDs scans /proc for running Antigravity Desktop Electron main processes
// (excluding renderer/gpu/utility/zygote child processes that carry --type=).
func FindRunningDesktopPIDs() []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	myPID := os.Getpid()
	myUID := uint32(os.Getuid())
	var pids []int
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 || pid == myPID {
			continue
		}
		if fi, fErr := ent.Info(); fErr == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != myUID {
				continue
			}
		}
		raw, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		parts := bytes.Split(raw, []byte{0})
		if len(parts) == 0 {
			continue
		}
		exe := string(parts[0])
		base := strings.ToLower(filepath.Base(exe))
		if base != "antigravity" {
			continue
		}
		isChild := false
		for _, p := range parts[1:] {
			arg := string(p)
			if strings.HasPrefix(arg, "--type=") || strings.HasPrefix(arg, "--import=") {
				isChild = true
				break
			}
		}
		if !isChild {
			pids = append(pids, pid)
		}
	}
	return pids
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// StopDesktopProcesses sends SIGTERM to running Desktop App main PIDs and waits up to timeout.
func StopDesktopProcesses(pids []int, timeout time.Duration) error {
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		anyAlive := false
		for _, pid := range pids {
			if isPIDAlive(pid) {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("Antigravity Desktop did not exit within %s", timeout)
}

func cancelDesktopProcess(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	return proc.Signal(syscall.SIGTERM)
}

// InstallShortcut creates a dedicated user-level desktop entry without modifying the system entry.
func InstallShortcut(agyProBin string) (string, error) {
	if strings.ContainsAny(agyProBin, "\r\n\x00") {
		return "", fmt.Errorf("invalid control character in executable path")
	}
	dir := filepath.Join(vault.HomeDir(), ".local", "share", "applications")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Two-level escape per Freedesktop Desktop Entry Spec: key-file string unescaping runs BEFORE
	// Exec quote unescaping, so \ -> \\\\, " -> \\", ` -> \\`, $ -> \\$, and % -> %%.
	esc := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", "$", `\\$`, "%", "%%").Replace(agyProBin)
	dst := filepath.Join(dir, "agy-pro-antigravity.desktop")
	content := fmt.Sprintf(`[Desktop Entry]
Name=Antigravity (agy-pro)
Comment=Antigravity Desktop with agy-pro seamless multi-account hot-swap
GenericName=Agentic Desktop Application
Exec="%s" app %%U
Icon=antigravity
Type=Application
Terminal=false
StartupNotify=true
StartupWMClass=Antigravity
Categories=Development;Utility;
`, esc)
	if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
		return "", err
	}
	return dst, nil
}
