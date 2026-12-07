package colab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/term"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const (
	sshWSPath    = "/colab/ssh"
	sshPubkeyHdr = "X-Colab-Ssh-Pubkey"
	sshHostUser  = "root@colab-runtime"
)

// BuildSSHWSURL constructs the official Google Colab SSH-over-WebSocket URL.
// mode must be one of "interactive", "cmd", or "proxy".
func BuildSSHWSURL(sess *SessionRecord, mode string) (string, error) {
	switch mode {
	case "interactive", "cmd", "proxy":
	default:
		mode = "proxy"
	}
	u, err := url.Parse(strings.TrimRight(sess.URL, "/"))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid runtime URL %q", sess.URL)
	}
	scheme := "wss"
	if u.Scheme == "http" {
		scheme = "ws"
	}
	// Repeat colab-client-agent query param matching google-colab-cli's exact wire contract.
	return fmt.Sprintf(
		"%s://%s%s?colab-runtime-proxy-token=%s&colab-client-agent=%s&colab-client-agent=ssh-mode-%s",
		scheme,
		u.Host,
		sshWSPath,
		url.QueryEscape(sess.Token),
		url.QueryEscape(ClientAgentValue),
		url.QueryEscape(mode),
	), nil
}

// ResolveSSHIdentity locates an Ed25519/ECDSA SSH public key (and sibling private key path).
// Colab's /colab/ssh endpoint rejects ssh-rsa keys, so id_rsa is intentionally skipped.
func ResolveSSHIdentity(identity string) (pubkey string, privPath string, err error) {
	if strings.TrimSpace(identity) != "" {
		exp := expandTilde(strings.TrimSpace(identity))
		pubCandidate := exp
		privCandidate := exp
		if strings.HasSuffix(exp, ".pub") {
			privCandidate = strings.TrimSuffix(exp, ".pub")
		} else {
			pubCandidate = exp + ".pub"
		}
		if raw, rErr := os.ReadFile(pubCandidate); rErr == nil {
			pk := strings.TrimSpace(string(raw))
			if pk != "" {
				if _, sErr := os.Stat(privCandidate); sErr == nil {
					return pk, privCandidate, nil
				}
				return pk, exp, nil
			}
		}
		// Fall back to deriving pubkey via `ssh-keygen -y -f`
		pk, kErr := derivePubKey(exp)
		if kErr != nil {
			return "", "", kErr
		}
		return pk, exp, nil
	}

	sshDir := filepath.Join(vault.HomeDir(), ".ssh")
	for _, name := range []string{"id_ed25519.pub", "id_ecdsa.pub"} {
		pubFile := filepath.Join(sshDir, name)
		raw, rErr := os.ReadFile(pubFile)
		if rErr != nil {
			continue
		}
		pk := strings.TrimSpace(string(raw))
		if pk == "" {
			continue
		}
		priv := strings.TrimSuffix(pubFile, ".pub")
		if _, sErr := os.Stat(priv); sErr == nil {
			return pk, priv, nil
		}
		return pk, "", nil
	}
	return "", "", errors.New("no Ed25519/ECDSA SSH public key found in ~/.ssh/ (Colab rejects RSA); run `ssh-keygen -t ed25519` or pass -i <key>")
}

func expandTilde(p string) string {
	if p == "~" {
		return vault.HomeDir()
	}
	if strings.HasPrefix(p, "~/") || (runtime.GOOS == "windows" && strings.HasPrefix(p, `~\`)) {
		return filepath.Join(vault.HomeDir(), p[2:])
	}
	return p
}

func derivePubKey(privPath string) (string, error) {
	out, err := exec.Command("ssh-keygen", "-y", "-f", privPath).Output()
	if err != nil {
		return "", fmt.Errorf("derive SSH public key from %s via ssh-keygen: %w", privPath, err)
	}
	pk := strings.TrimSpace(string(out))
	if pk == "" {
		return "", fmt.Errorf("ssh-keygen produced empty public key for %s", privPath)
	}
	return pk, nil
}

// ExplainSSHHandshakeError maps HTTP status codes from /colab/ssh upgrade to actionable guidance.
func ExplainSSHHandshakeError(status int, body []byte) string {
	snippet := strings.TrimSpace(string(body))
	if len(snippet) > 200 {
		snippet = snippet[:200]
	}
	switch status {
	case 400:
		if strings.Contains(snippet, "unsupported key type") {
			return "Colab rejected SSH key (HTTP 400): only ssh-ed25519 and ecdsa keys are accepted (ssh-rsa is rejected). Generate one with `ssh-keygen -t ed25519`"
		}
		return fmt.Sprintf("Colab rejected SSH key (HTTP 400): %s", snippet)
	case 401:
		return "Colab SSH auth failed (HTTP 401): runtime proxy token expired; refresh sessions or create a new runtime"
	case 403:
		return "Colab SSH forbidden (HTTP 403): runtime token lacks SSH permission"
	case 404:
		return "Colab SSH endpoint not exposed on this runtime (HTTP 404); allocate a fresh runtime with `agy-pro colab new`"
	case 429:
		var lim struct {
			Error string `json:"error"`
			Limit int    `json:"limit"`
		}
		if json.Unmarshal(body, &lim) == nil && lim.Error == "already-active-session" && lim.Limit > 0 {
			return fmt.Sprintf("Colab SSH session limit reached (HTTP 429: %d/%d active); close another SSH session first", lim.Limit, lim.Limit)
		}
		return "Colab SSH session already active (HTTP 429); disconnect the other client first"
	case 502:
		return "Colab runtime sshd unreachable (HTTP 502); runtime may be unhealthy"
	default:
		return fmt.Sprintf("Colab SSH WebSocket rejected (HTTP %d): %s", status, snippet)
	}
}

// DialSSHWS opens the /colab/ssh WebSocket without sending an Origin header (required by Colab).
func DialSSHWS(ctx context.Context, wsURL, pubkey string) (*websocket.Conn, error) {
	dialer := websocket.Dialer{
		Proxy:            colabProxyFunc,
		HandshakeTimeout: 30 * time.Second,
	}
	hdr := http.Header{}
	hdr.Set(sshPubkeyHdr, pubkey)
	hdr.Set("X-Colab-Client-Agent", ClientAgentValue)
	// gorilla/websocket omits Origin unless explicitly added to hdr, matching suppress_origin=True.
	conn, resp, err := dialer.DialContext(ctx, wsURL, hdr)
	if err != nil {
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return nil, errors.New(ExplainSSHHandshakeError(resp.StatusCode, body))
		}
		tok := ""
		if pu, pErr := url.Parse(wsURL); pErr == nil {
			tok = pu.Query().Get("colab-runtime-proxy-token")
		}
		return nil, fmt.Errorf("Colab SSH WebSocket connect failed: %w", redactTokenErr(err, tok))
	}
	return conn, nil
}

// BridgeSSHStdio relays raw SSH frames between WebSocket and stdin/stdout for OpenSSH ProxyCommand.
func BridgeSSHStdio(ctx context.Context, conn *websocket.Conn, in io.Reader, out io.Writer) error {
	var closeOnce sync.Once
	closeConn := func() {
		closeOnce.Do(func() { _ = conn.Close() })
	}
	defer closeConn()

	done := make(chan struct{})
	defer close(done)

	go func() {
		select {
		case <-ctx.Done():
			closeConn()
		case <-done:
		}
	}()

	// stdin -> WebSocket binary frames
	go func() {
		buf := make([]byte, 8192)
		for {
			n, err := in.Read(buf)
			if n > 0 {
				if wErr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); wErr != nil {
					closeConn()
					return
				}
			}
			if err != nil {
				// Half-close gracefully: give in-flight server frames a brief drain window before closing.
				_ = conn.WriteControl(
					websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
					time.Now().Add(2*time.Second),
				)
				_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
				return
			}
		}
	}()

	// WebSocket -> stdout
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return nil
		}
		if mt != websocket.BinaryMessage && mt != websocket.TextMessage {
			continue
		}
		if len(data) == 0 {
			continue
		}
		if _, wErr := out.Write(data); wErr != nil {
			return wErr
		}
	}
}

// SSHRunOptions configures launching OpenSSH over agy-pro's built-in ProxyCommand bridge.
type SSHRunOptions struct {
	Session   *SessionRecord
	Identity  string
	StateDir  string
	RemoteCmd []string
}

// RunOpenSSH spawns the system `ssh` client using `agy-pro colab ssh --proxy-mode` as ProxyCommand.
func RunOpenSSH(ctx context.Context, opts SSHRunOptions) (int, error) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		return 1, errors.New("OpenSSH client (`ssh`) not found in PATH")
	}
	_, privPath, err := ResolveSSHIdentity(opts.Identity)
	if err != nil {
		return 2, err
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return 1, fmt.Errorf("locate agy-pro executable for ProxyCommand: %w", err)
	}

	mode := "interactive"
	if len(opts.RemoteCmd) > 0 {
		mode = "cmd"
	}

	proxyArgs := []string{
		proxyPathArg(exe),
		"colab", "ssh",
		"--proxy-mode",
		"--ssh-mode", mode,
		"--session", opts.Session.Name,
		"--account", opts.Session.Email,
	}
	if opts.Identity != "" {
		proxyArgs = append(proxyArgs, "-i", proxyPathArg(opts.Identity))
	}
	proxyCmd, err := formatProxyCommand(proxyArgs, sshBin)
	if err != nil {
		return 2, err
	}

	sshArgs := []string{
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=" + sshNullDevice(sshBin),
		"-o", "LogLevel=ERROR",
		"-o", "ProxyCommand=" + proxyCmd,
	}
	if privPath != "" {
		sshArgs = append(sshArgs, "-i", privPath, "-o", "IdentitiesOnly=yes")
	}

	stdinFD := int(os.Stdin.Fd())
	isTTY := term.IsTerminal(stdinFD) && term.IsTerminal(int(os.Stdout.Fd()))
	var savedTerm *term.State
	if isTTY {
		if st, sErr := term.GetState(stdinFD); sErr == nil {
			savedTerm = st
			defer func() { _ = term.Restore(stdinFD, savedTerm) }()
		}
	}
	if len(opts.RemoteCmd) == 0 {
		sshArgs = append(sshArgs, "-t", sshHostUser, "cd /content 2>/dev/null; exec ${SHELL:-/bin/bash} -l")
	} else {
		if isTTY {
			sshArgs = append(sshArgs, "-t")
		}
		var remoteLine string
		if len(opts.RemoteCmd) == 1 {
			remoteLine = "cd /content 2>/dev/null; " + opts.RemoteCmd[0]
		} else {
			quoted := make([]string, len(opts.RemoteCmd))
			for i, a := range opts.RemoteCmd {
				quoted[i] = posixShellQuote(a)
			}
			remoteLine = "cd /content 2>/dev/null; " + strings.Join(quoted, " ")
		}
		sshArgs = append(sshArgs, sshHostUser, remoteLine)
	}

	cmd := exec.CommandContext(ctx, sshBin, sshArgs...)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return cmd.Process.Signal(os.Interrupt)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if opts.StateDir != "" {
		cmd.Env = append(os.Environ(), "AGY_PRO_STATE_DIR="+opts.StateDir)
	}
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), nil
		}
		return 1, err
	}
	return 0, nil
}

func proxyPathArg(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ReplaceAll(p, `\`, `/`)
	}
	return p
}

func posixShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// escapeWin32Arg quotes a single argument using Windows CommandLineToArgvW / CreateProcess rules.
func escapeWin32Arg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\n\v\"&|<>^%") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			slashes++
		case '"':
			for j := 0; j < slashes*2+1; j++ {
				b.WriteByte('\\')
			}
			b.WriteByte('"')
			slashes = 0
		default:
			for j := 0; j < slashes; j++ {
				b.WriteByte('\\')
			}
			slashes = 0
			b.WriteByte(s[i])
		}
	}
	for j := 0; j < slashes*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String()
}

// formatProxyCommand quotes argv safely for OpenSSH ProxyCommand across Unix,
// MSYS/Cygwin ssh.exe (which invokes /bin/sh -c), and native Win32 OpenSSH,
// while escaping OpenSSH's '%' token expansion on all platforms.
func formatProxyCommand(argv []string, sshBin string) (string, error) {
	usePOSIX := runtime.GOOS != "windows" || isMSYSSSH(sshBin)
	parts := make([]string, len(argv))
	for i, a := range argv {
		if strings.ContainsAny(a, "\r\n\x00") {
			return "", fmt.Errorf("invalid control character in SSH ProxyCommand argument")
		}
		var q string
		if usePOSIX {
			q = posixShellQuote(a)
		} else {
			q = escapeWin32Arg(a)
		}
		// OpenSSH expands %h, %p, %r, %n inside ProxyCommand before spawning the command.
		parts[i] = strings.ReplaceAll(q, "%", "%%")
	}
	return strings.Join(parts, " "), nil
}
