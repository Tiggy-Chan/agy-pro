//go:build darwin

package desktop

import (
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

// FindDesktopBinary locates Antigravity.app's executable on macOS.
func FindDesktopBinary() string {
	if ov := strings.TrimSpace(os.Getenv("AGY_PRO_DESKTOP_BIN")); ov != "" {
		if info, err := os.Stat(ov); err == nil && vault.IsExecutableFile(ov, info) {
			return ov
		}
	}
	candidates := []string{
		"/Applications/Antigravity.app/Contents/MacOS/Antigravity",
		filepath.Join(vault.HomeDir(), "Applications", "Antigravity.app", "Contents", "MacOS", "Antigravity"),
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && vault.IsExecutableFile(c, info) {
			return c
		}
	}
	return ""
}

// FindRunningDesktopPIDs returns PIDs of running Antigravity.app main Electron processes owned by current user.
func FindRunningDesktopPIDs() []int {
	myPID := os.Getpid()
	myUID := os.Getuid()
	out, err := exec.Command("ps", "-u", strconv.Itoa(myUID), "-o", "pid=,args=").Output()
	if err != nil {
		return nil
	}
	var pids []int
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		sp := strings.IndexAny(line, " \t")
		if sp <= 0 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(line[:sp]))
		if err != nil || pid <= 0 || pid == myPID {
			continue
		}
		args := strings.TrimSpace(line[sp+1:])
		if !strings.HasPrefix(args, "/Applications/Antigravity.app/Contents/MacOS/Antigravity") &&
			!strings.HasPrefix(args, filepath.Join(vault.HomeDir(), "Applications", "Antigravity.app", "Contents", "MacOS", "Antigravity")) {
			continue
		}
		if strings.Contains(args, "--type=") || strings.Contains(args, "--import=") {
			continue
		}
		pids = append(pids, pid)
	}
	return pids
}

func cancelDesktopProcess(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	return proc.Signal(syscall.SIGTERM)
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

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

func findDarwinAntigravityIcon() string {
	roots := []string{
		"/Applications/Antigravity.app/Contents/Resources",
		filepath.Join(vault.HomeDir(), "Applications", "Antigravity.app", "Contents", "Resources"),
	}
	for _, dir := range roots {
		for _, name := range []string{"AppIcon.icns", "Antigravity.icns", "icon.icns", "electron.icns"} {
			p := filepath.Join(dir, name)
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".icns") {
					return filepath.Join(dir, e.Name())
				}
			}
		}
	}
	return ""
}

func InstallShortcut(agyProBin string) (string, error) {
	if strings.ContainsAny(agyProBin, "\r\n\x00") {
		return "", fmt.Errorf("invalid control character in executable path")
	}
	dir := filepath.Join(vault.HomeDir(), "Applications")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "Antigravity (agy-pro).app")
	if err := BuildDarwinAppBundle(dst, agyProBin, findDarwinAntigravityIcon()); err != nil {
		return "", err
	}
	// Clean up legacy .command wrapper if upgrading from an older agy-pro release
	_ = os.Remove(filepath.Join(dir, "Antigravity (agy-pro).command"))
	return dst, nil
}
