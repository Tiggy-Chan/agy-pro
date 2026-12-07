package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/i18n"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const (
	DefaultNotifyMinDuration  = 30 * time.Second
	DefaultWaitingNotifyDelay = 12 * time.Second
)

// Notifier dispatches lightweight, non-blocking desktop notifications when long-running
// agent turns finish (RUNNING -> IDLE after >= MinDuration), when a session blocks waiting
// for user confirmation/approval (>= WaitingDelay), or when 429 failover triggers.
// Completely silent on headless SSH terminals or when disabled via config / AGY_PRO_NO_NOTIFY=1.
type Notifier struct {
	enabled         bool
	minDuration     time.Duration
	waitingDelay    time.Duration
	wasRunning      bool
	runningSince    time.Time
	waitingSince    time.Time
	waitingNotified bool
	sendFn          func(title, body string)
}

func NewNotifier(enabled bool, minDuration time.Duration) *Notifier {
	if os.Getenv("AGY_PRO_NO_NOTIFY") == "1" {
		enabled = false
	}
	if minDuration <= 0 {
		minDuration = DefaultNotifyMinDuration
	}
	return &Notifier{
		enabled:      enabled,
		minDuration:  minDuration,
		waitingDelay: DefaultWaitingNotifyDelay,
		sendFn:       dispatchDesktopNotify,
	}
}

// ObserveWaiting tracks whether the active session is blocked waiting on user input
// (e.g. ask_question or tool permission approval) and fires a single desktop notification
// if the user hasn't responded within waitingDelay (default 12s).
func (n *Notifier) ObserveWaiting(title string, waiting bool, now time.Time) {
	if n == nil || !n.enabled {
		return
	}
	if !waiting {
		n.waitingSince = time.Time{}
		n.waitingNotified = false
		return
	}
	if n.waitingSince.IsZero() {
		n.waitingSince = now
		return
	}
	if !n.waitingNotified && now.Sub(n.waitingSince) >= n.waitingDelay {
		n.waitingNotified = true
		label := sanitizeTabTitle(title)
		if label == "" {
			label = i18n.T("notify.default_session")
		}
		n.send(i18n.T("notify.waiting_title"), i18n.T("notify.waiting_body", label))
	}
}

func (n *Notifier) Observe(title string, running bool, now time.Time) {
	if n == nil || !n.enabled {
		return
	}
	if running {
		if !n.wasRunning {
			n.wasRunning = true
			n.runningSince = now
		}
		return
	}
	if n.wasRunning {
		elapsed := now.Sub(n.runningSince)
		n.wasRunning = false
		n.runningSince = time.Time{}
		if elapsed >= n.minDuration {
			label := sanitizeTabTitle(title)
			if label == "" {
				label = i18n.T("notify.default_session")
			}
			n.send(i18n.T("notify.done_title"), i18n.T("notify.done_body", label, fmtNotifyDuration(elapsed)))
		}
	}
}

func (n *Notifier) NotifyFailover(oldEmail, newEmail, title string) {
	if n == nil || !n.enabled {
		return
	}
	label := sanitizeTabTitle(title)
	body := fmt.Sprintf("%s → %s", oldEmail, newEmail)
	if label != "" {
		body += " · " + label
	}
	n.send(i18n.T("notify.failover_title"), body)
}

// NotifyInfo dispatches a general non-blocking desktop notification (used by Desktop launcher & Colab watchdog).
func (n *Notifier) NotifyInfo(title, body string) {
	if n == nil || !n.enabled {
		return
	}
	n.send(title, body)
}

// NotifyInfoSync dispatches a desktop notification synchronously (up to 4s) for short-lived commands like `--once`.
func (n *Notifier) NotifyInfoSync(title, body string) {
	if n == nil || !n.enabled {
		return
	}
	dispatchDesktopNotifySync(title, body)
}

func (n *Notifier) send(title, body string) {
	if n == nil || !n.enabled || n.sendFn == nil {
		return
	}
	n.sendFn(title, body)
}

func fmtNotifyDuration(d time.Duration) string {
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	m := sec / 60
	s := sec % 60
	if m < 60 {
		return fmt.Sprintf("%dm%ds", m, s)
	}
	return fmt.Sprintf("%dh%dm", m/60, m%60)
}

func dispatchDesktopNotify(title, body string) {
	go dispatchDesktopNotifySync(title, body)
}

func dispatchDesktopNotifySync(title, body string) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("osascript"); err != nil {
			return
		}
		// Pass title & body via argv to avoid any AppleScript string injection.
		script := `on run argv
display notification (item 2 of argv) with title (item 1 of argv)
end run`
		cmd = exec.CommandContext(ctx, "osascript", "-e", script, title, body)
	case "linux":
		if strings.TrimSpace(os.Getenv("DISPLAY")) == "" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
			return
		}
		bin, err := exec.LookPath("notify-send")
		if err != nil {
			return
		}
		cmd = exec.CommandContext(ctx, bin, "-a", "agy-pro", "-u", "normal", "--", title, body)
	case "windows":
		ps, err := exec.LookPath("powershell.exe")
		if err != nil {
			ps, err = exec.LookPath("pwsh.exe")
			if err != nil {
				return
			}
		}
		// Pass title & body via env vars + XML escape to prevent command/XML injection.
		script := `$t=[System.Security.SecurityElement]::Escape($env:AGY_PRO_TOAST_TITLE);` +
			`$b=[System.Security.SecurityElement]::Escape($env:AGY_PRO_TOAST_BODY);` +
			`[Windows.UI.Notifications.ToastNotificationManager,Windows.UI.Notifications,ContentType=WindowsRuntime]|Out-Null;` +
			`[Windows.Data.Xml.Dom.XmlDocument,Windows.Data.Xml.Dom.XmlDocument,ContentType=WindowsRuntime]|Out-Null;` +
			`$x=New-Object Windows.Data.Xml.Dom.XmlDocument;` +
			`$x.LoadXml("<toast><visual><binding template='ToastText02'><text id='1'>$t</text><text id='2'>$b</text></binding></visual></toast>");` +
			`[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('Windows PowerShell').Show([Windows.UI.Notifications.ToastNotification]::new($x))`
		cmd = exec.CommandContext(ctx, ps, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
		cmd.Env = append(os.Environ(), "AGY_PRO_TOAST_TITLE="+title, "AGY_PRO_TOAST_BODY="+body)
	default:
		return
	}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	vault.DetachCmd(cmd)
	_ = cmd.Run()
}
