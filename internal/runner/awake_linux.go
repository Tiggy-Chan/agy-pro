//go:build !darwin && !windows

package runner

import (
	"os/exec"
)

type linuxAwakeBackend struct {
	cmd *exec.Cmd
}

func newPlatformAwakeBackend() awakeBackend {
	return &linuxAwakeBackend{}
}

func (b *linuxAwakeBackend) acquire() error {
	if b.cmd != nil {
		return nil
	}
	bin, err := exec.LookPath("systemd-inhibit")
	if err != nil {
		return err
	}
	cmd := exec.Command(bin,
		"--what=idle",
		"--who=agy-pro",
		"--why=Antigravity CLI session active",
		"--mode=block",
		"sleep", "86400",
	)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return err
	}
	b.cmd = cmd
	return nil
}

func (b *linuxAwakeBackend) release() {
	if b.cmd == nil {
		return
	}
	if b.cmd.Process != nil {
		_ = b.cmd.Process.Kill()
	}
	_ = b.cmd.Wait()
	b.cmd = nil
}
