//go:build windows

package runner

import (
	"io"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32Title        = windows.NewLazySystemDLL("kernel32.dll")
	procGetConsoleTitleW = kernel32Title.NewProc("GetConsoleTitleW")
	procSetConsoleTitleW = kernel32Title.NewProc("SetConsoleTitleW")
)

// platformTitleBackend uses Win32 SetConsoleTitleW/GetConsoleTitleW on real Windows
// consoles (Windows Terminal, PowerShell, CMD) to update the tab title completely
// out-of-band with ZERO bytes written to stdout/ConPTY.
type platformTitleBackend struct {
	savedTitle string
	hasSaved   bool
}

func newPlatformTitleBackend(w io.Writer) *platformTitleBackend {
	f, ok := w.(*os.File)
	if !ok || f == nil {
		return nil
	}
	// Only activate Win32 Console Title API when stdout is a genuine Windows console handle.
	var mode uint32
	if err := windows.GetConsoleMode(windows.Handle(f.Fd()), &mode); err != nil {
		return nil
	}
	return &platformTitleBackend{}
}

func (b *platformTitleBackend) Save() bool {
	if b == nil {
		return false
	}
	var buf [512]uint16
	r, _, _ := procGetConsoleTitleW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if r > 0 {
		n := int(r)
		if n > len(buf) {
			n = len(buf)
		}
		b.savedTitle = syscall.UTF16ToString(buf[:n])
		b.hasSaved = true
	}
	return true
}

func (b *platformTitleBackend) Set(title string) bool {
	if b == nil {
		return false
	}
	ptr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	r, _, _ := procSetConsoleTitleW.Call(uintptr(unsafe.Pointer(ptr)))
	return r != 0
}

func (b *platformTitleBackend) Restore() bool {
	if b == nil {
		return false
	}
	if b.hasSaved {
		b.Set(b.savedTitle)
	}
	return true
}

func ttyOutputQueued(_ io.Writer) int {
	return 0
}
