//go:build !windows

package runner

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

type platformTitleBackend struct{}

func newPlatformTitleBackend(_ io.Writer) *platformTitleBackend {
	return nil
}

func (*platformTitleBackend) Save() bool        { return false }
func (*platformTitleBackend) Set(_ string) bool { return false }
func (*platformTitleBackend) Restore() bool     { return false }

// ttyOutputQueued returns queued output bytes on BSD/macOS PTYs via TIOCOUTQ
// (Linux PTY slaves report 0 and serialize single write(2) calls via tty->atomic_write_lock).
func ttyOutputQueued(w io.Writer) int {
	f, ok := w.(*os.File)
	if !ok || f == nil {
		return 0
	}
	n, err := unix.IoctlGetInt(int(f.Fd()), unix.TIOCOUTQ)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
