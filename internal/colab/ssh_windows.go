//go:build windows

package colab

import (
	"os"
	"path/filepath"
	"syscall"
)

func isMSYSSSH(sshBin string) bool {
	dir := filepath.Dir(sshBin)
	for _, dll := range []string{"msys-2.0.dll", "cygwin1.dll"} {
		if _, err := os.Stat(filepath.Join(dir, dll)); err == nil {
			return true
		}
	}
	return false
}

// sshNullDevice returns /dev/null for MSYS/Git-Bash ssh.exe builds and nul for native Windows OpenSSH.
func sshNullDevice(sshBin string) string {
	if isMSYSSSH(sshBin) {
		return "/dev/null"
	}
	return "nul"
}

// CleanupSignals returns OS signals that should trigger --rm runtime teardown on Windows.
func CleanupSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
