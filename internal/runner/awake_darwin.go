//go:build darwin

package runner

import (
	"os"
	"os/exec"
	"strconv"
)

type darwinAwakeBackend struct {
	cmd *exec.Cmd
}

func newPlatformAwakeBackend() awakeBackend {
	return &darwinAwakeBackend{}
}

func (b *darwinAwakeBackend) acquire() error {
	if b.cmd != nil {
		return nil
	}
	bin, err := exec.LookPath("caffeinate")
	if err != nil {
		return err
	}
	// -i prevents idle system sleep (display may still sleep); -w <pid> guarantees
	// macOS exits caffeinate automatically even if agy-pro receives SIGKILL.
	cmd := exec.Command(bin, "-i", "-w", strconv.Itoa(os.Getpid()))
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return err
	}
	b.cmd = cmd
	return nil
}

func (b *darwinAwakeBackend) release() {
	if b.cmd == nil {
		return
	}
	if b.cmd.Process != nil {
		_ = b.cmd.Process.Kill()
	}
	_ = b.cmd.Wait()
	b.cmd = nil
}
