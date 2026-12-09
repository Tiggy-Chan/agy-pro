//go:build !windows

package webagent

import (
	"os"
	"os/exec"
	"syscall"
)

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || err == syscall.EPERM
}

// detachBackgroundCmd detaches a child process from the controlling TTY/session
// so background headless browsers and `-d` daemons survive CLI exit cleanly on macOS & Linux.
func detachBackgroundCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
}

// terminateOwnedPID sends SIGTERM to a process previously spawned by agy-pro itself.
func terminateOwnedPID(pid int) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Signal(syscall.SIGTERM)
	}
}
