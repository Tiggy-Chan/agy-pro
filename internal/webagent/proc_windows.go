//go:build windows

package webagent

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(syscall.Handle(h), &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

// detachBackgroundCmd starts background processes on Windows cleanly detached with
// CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS | CREATE_NO_WINDOW (zero console window flash).
func detachBackgroundCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS | createNoWindow,
	}
}

// terminateOwnedPID stops a Windows process previously spawned by agy-pro itself.
func terminateOwnedPID(pid int) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}
