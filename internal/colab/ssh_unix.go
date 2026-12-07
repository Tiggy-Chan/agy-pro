//go:build !windows

package colab

import (
	"os"
	"syscall"
)

func sshNullDevice(_ string) string {
	return "/dev/null"
}

func isMSYSSSH(_ string) bool {
	return false
}

// CleanupSignals returns OS signals that should trigger --rm runtime teardown on Unix
// (including SIGHUP sent by OpenSSH when closing a ProxyCommand).
func CleanupSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
}
