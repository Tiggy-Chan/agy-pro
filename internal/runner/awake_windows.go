//go:build windows

package runner

import (
	"runtime"
	"syscall"
)

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001
)

var procSetThreadExecutionState = syscall.NewLazyDLL("kernel32.dll").NewProc("SetThreadExecutionState")

type windowsAwakeBackend struct {
	stopCh chan struct{}
	doneCh chan struct{}
}

func newPlatformAwakeBackend() awakeBackend {
	return &windowsAwakeBackend{}
}

func (b *windowsAwakeBackend) acquire() error {
	if b.stopCh != nil {
		return nil
	}
	if err := procSetThreadExecutionState.Find(); err != nil {
		return err
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	readyCh := make(chan struct{})
	// SetThreadExecutionState is thread-scoped on Win32; hold a dedicated locked OS thread
	// for the active duration and clear ES_SYSTEM_REQUIRED on the exact same thread on release.
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(doneCh)
		_, _, _ = procSetThreadExecutionState.Call(uintptr(esContinuous | esSystemRequired))
		close(readyCh)
		<-stopCh
		_, _, _ = procSetThreadExecutionState.Call(uintptr(esContinuous))
	}()
	<-readyCh
	b.stopCh = stopCh
	b.doneCh = doneCh
	return nil
}

func (b *windowsAwakeBackend) release() {
	if b.stopCh == nil {
		return
	}
	close(b.stopCh)
	<-b.doneCh
	b.stopCh = nil
	b.doneCh = nil
}
