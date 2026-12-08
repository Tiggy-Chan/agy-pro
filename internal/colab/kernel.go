package colab

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// ExecOptions configures streaming execution on a Colab Jupyter kernel.
type ExecOptions struct {
	Timeout    time.Duration
	OnStdout   func(chunk string)
	OnStderr   func(chunk string)
	OnDisplay  func(mime string, data string)
	KeepAlive  func(ctx context.Context) // optional periodic keep-alive callback
	Store      *Store                    // optional store to persist KernelID/SessionID
}

// ExecError captures a Python traceback returned on the iopub/shell channel.
type ExecError struct {
	Name      string   `json:"ename"`
	Value     string   `json:"evalue"`
	Traceback []string `json:"traceback,omitempty"`
}

const (
	maxExecStreamBytes  = 16 << 20 // 16 MiB cap per stdout/stderr stream buffer to prevent OOM
	maxExecOutputsCount = 256      // cap nbformat output items per cell
	maxExecOutputsBytes = 32 << 20 // 32 MiB aggregate cap across all captured nbformat outputs per cell
	maxWSReadBytes      = 64 << 20 // 64 MiB WebSocket frame limit (allows large inline plots safely)
)

// ExecResult summarizes a completed Jupyter kernel execution.
type ExecResult struct {
	Stdout    string
	Stderr    string
	Result    string
	Images    map[string][]byte // mime -> base64 string or raw text
	Outputs   []map[string]any  // ordered rich nbformat v4 cell outputs (streams, display_data, execute_result, error)
	Error     *ExecError
	ExitCode  int
	Elapsed   time.Duration
	KernelID  string
	SessionID string
}

func appendCapped(b *strings.Builder, chunk string, truncated *bool) {
	if *truncated || len(chunk) == 0 {
		return
	}
	rem := maxExecStreamBytes - b.Len()
	if rem <= 0 {
		*truncated = true
		return
	}
	if len(chunk) > rem {
		// Walk back to a valid UTF-8 rune boundary so CJK / multi-byte characters are never split.
		cut := rem
		for cut > 0 && !utf8.RuneStart(chunk[cut]) {
			cut--
		}
		b.WriteString(chunk[:cut])
		b.WriteString("\n...[output truncated at 16 MiB]...\n")
		*truncated = true
		return
	}
	b.WriteString(chunk)
}

// redactTokenErr strips runtime proxy tokens from *url.Error URLs and error strings
// while preserving the underlying error chain for errors.Is / errors.As.
func redactTokenErr(err error, token string) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		cleanURL := redactURLTokens(ue.URL, token)
		inner := redactTokenErr(ue.Err, token)
		return &url.Error{Op: ue.Op, URL: cleanURL, Err: inner}
	}
	if token != "" && strings.Contains(err.Error(), token) {
		return &redactedErr{msg: strings.ReplaceAll(err.Error(), token, "[REDACTED]"), cause: err}
	}
	return err
}

type redactedErr struct {
	msg   string
	cause error
}

func (e *redactedErr) Error() string { return e.msg }
func (e *redactedErr) Unwrap() error { return e.cause }

func redactURLTokens(rawURL, token string) string {
	u, err := url.Parse(rawURL)
	if err == nil && u.RawQuery != "" {
		q := u.Query()
		for _, k := range []string{"token", "colab-runtime-proxy-token"} {
			if q.Has(k) {
				q.Set(k, "REDACTED")
			}
		}
		u.RawQuery = q.Encode()
		rawURL = u.String()
	}
	if token != "" {
		rawURL = strings.ReplaceAll(rawURL, token, "REDACTED")
	}
	return rawURL
}

func (c *Client) runtimeHTTPRequest(
	ctx context.Context,
	sess *SessionRecord,
	method string,
	relPath string,
	extraQuery url.Values,
	jsonBody any,
) (*http.Response, error) {
	base := strings.TrimRight(sess.URL, "/")
	if base == "" {
		return nil, errors.New("session runtime URL is empty")
	}
	q := url.Values{}
	q.Set("authuser", "0")
	q.Set("colab-runtime-proxy-token", sess.Token)
	for k, vals := range extraQuery {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	fullURL := base + relPath + "?" + q.Encode()

	var rawBody []byte
	if jsonBody != nil {
		var err error
		rawBody, err = json.Marshal(jsonBody)
		if err != nil {
			return nil, err
		}
	}
	attempts := 1
	if strings.EqualFold(method, http.MethodGet) {
		attempts = 3
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(i) * 500 * time.Millisecond):
			}
		}
		var bodyReader io.Reader
		if rawBody != nil {
			bodyReader = bytes.NewReader(rawBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Colab-Client-Agent", ClientAgentValue)
		req.Header.Set("X-Colab-Runtime-Proxy-Token", sess.Token)
		if rawBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.HTTPClient.Do(req)
		if err == nil {
			return resp, nil
		}
		lastErr = redactTokenErr(err, sess.Token)
		if !isTransientNetErr(err) || ctx.Err() != nil {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// WaitReady polls GET /api/kernels on the runtime proxy until it responds 200 OK.
func (c *Client) WaitReady(ctx context.Context, sess *SessionRecord, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	deadline := time.Now().Add(timeout)
	notFoundCount := 0
	probeOnce := func() (int, error) {
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodGet, "/api/kernels", nil, nil)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		code, err := probeOnce()
		if err == nil {
			if code == http.StatusOK {
				return nil
			}
			if code == http.StatusNotFound || code == http.StatusGone {
				notFoundCount++
				if notFoundCount >= 3 {
					return fmt.Errorf("Colab runtime returned HTTP %d (runtime may have been terminated)", code)
				}
			}
			if code == http.StatusUnauthorized || code == http.StatusForbidden {
				return fmt.Errorf("Colab runtime proxy rejected token (HTTP %d)", code)
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("timed out waiting for Colab kernel readiness: %w", err)
			}
			return errors.New("timed out waiting for Colab kernel readiness")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// EnsureKernel reuses an existing live python3 kernel or starts a fresh one.
func (c *Client) EnsureKernel(ctx context.Context, sess *SessionRecord) (string, error) {
	if kid := func() string {
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodGet, "/api/kernels", nil, nil)
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if rErr != nil || resp.StatusCode != http.StatusOK {
			return ""
		}
		var list []struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
			if sess.KernelID != "" {
				for _, k := range list {
					if k.ID == sess.KernelID {
						return k.ID
					}
				}
			}
			return list[0].ID
		}
		return ""
	}(); kid != "" {
		return kid, nil
	}

	// Start a new python3 kernel
	startCtx, startCancel := context.WithTimeout(ctx, 30*time.Second)
	defer startCancel()
	sResp, err := c.runtimeHTTPRequest(startCtx, sess, http.MethodPost, "/api/kernels", nil, map[string]string{"name": "python3"})
	if err != nil {
		return "", fmt.Errorf("start Jupyter kernel: %w", err)
	}
	defer sResp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(sResp.Body, 1<<20))
	if sResp.StatusCode < 200 || sResp.StatusCode >= 300 {
		return "", fmt.Errorf("start Jupyter kernel failed (HTTP %d): %s", sResp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.ID == "" {
		return "", fmt.Errorf("unexpected /api/kernels response: %s", strings.TrimSpace(string(raw)))
	}
	return created.ID, nil
}

// InterruptKernel sends SIGINT to the running kernel without destroying the VM or variables.
func (c *Client) InterruptKernel(ctx context.Context, sess *SessionRecord) error {
	if sess.KernelID == "" {
		return nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodPost, fmt.Sprintf("/api/kernels/%s/interrupt", url.PathEscape(sess.KernelID)), nil, map[string]any{})
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("interrupt kernel HTTP %d", resp.StatusCode)
	}
	return nil
}

// RestartKernel restarts the remote Python kernel (freeing GPU VRAM) while keeping the VM alive.
func (c *Client) RestartKernel(ctx context.Context, sess *SessionRecord) error {
	kid := sess.KernelID
	if kid == "" {
		var err error
		kid, err = c.EnsureKernel(ctx, sess)
		if err != nil {
			return err
		}
		sess.KernelID = kid
	}
	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodPost, fmt.Sprintf("/api/kernels/%s/restart", url.PathEscape(kid)), nil, map[string]any{})
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("restart kernel HTTP %d", resp.StatusCode)
	}
	return nil
}

// BuildKernelWSURL builds the Jupyter channels WebSocket URL for a Colab runtime.
func BuildKernelWSURL(sess *SessionRecord, kernelID, sessionID string) (string, error) {
	u, err := url.Parse(strings.TrimRight(sess.URL, "/"))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid runtime URL %q", sess.URL)
	}
	scheme := "wss"
	if u.Scheme == "http" {
		scheme = "ws"
	}
	q := url.Values{}
	q.Set("session_id", sessionID)
	q.Set("token", sess.Token)
	q.Set("colab-runtime-proxy-token", sess.Token)
	q.Set("authuser", "0")
	return fmt.Sprintf("%s://%s/api/kernels/%s/channels?%s", scheme, u.Host, url.PathEscape(kernelID), q.Encode()), nil
}

type jupyterMessage struct {
	Channel      string                 `json:"channel"`
	MsgType      string                 `json:"msg_type"`
	Header       jupyterHeader          `json:"header"`
	ParentHeader jupyterHeader          `json:"parent_header"`
	Metadata     map[string]any         `json:"metadata"`
	Content      map[string]any         `json:"content"`
}

type jupyterHeader struct {
	MsgID    string `json:"msg_id"`
	Username string `json:"username"`
	Session  string `json:"session"`
	Date     string `json:"date"`
	MsgType  string `json:"msg_type"`
	Version  string `json:"version"`
}

// DecodeJupyterWSFrame decodes either a standard text JSON message or Jupyter's
// default binary framing (big-endian uint32 nbufs + offset table + JSON payload).
func DecodeJupyterWSFrame(msgType int, payload []byte) (*jupyterMessage, error) {
	raw := payload
	if msgType == websocket.BinaryMessage && len(payload) > 0 && payload[0] != '{' {
		if len(payload) < 12 {
			return nil, errors.New("short binary jupyter frame")
		}
		nbufs := binary.BigEndian.Uint32(payload[0:4])
		if nbufs < 1 || len(payload) < int(4*(nbufs+1)) {
			return nil, errors.New("invalid binary jupyter nbufs")
		}
		o0 := binary.BigEndian.Uint32(payload[4:8])
		var o1 uint32
		if nbufs >= 2 {
			o1 = binary.BigEndian.Uint32(payload[8:12])
		} else {
			o1 = uint32(len(payload))
		}
		if o0 > o1 || int(o1) > len(payload) {
			return nil, errors.New("invalid binary jupyter offsets")
		}
		raw = payload[o0:o1]
	}
	var jm jupyterMessage
	if err := json.Unmarshal(raw, &jm); err != nil {
		return nil, err
	}
	if jm.MsgType == "" {
		jm.MsgType = jm.Header.MsgType
	}
	return &jm, nil
}

// Execute runs Python/IPython code on the Colab runtime over Jupyter WebSocket channels,
// streaming stdout/stderr in real time and propagating CPython SystemExit semantics.
func (c *Client) Execute(ctx context.Context, sess *SessionRecord, code string, opts ExecOptions) (*ExecResult, error) {
	start := time.Now()
	kid, err := c.EnsureKernel(ctx, sess)
	if err != nil {
		return nil, err
	}
	sid := sess.SessionID
	if sid == "" {
		sid = uuid.New().String()
	}
	sess.KernelID = kid
	sess.SessionID = sid
	if opts.Store != nil && sess.Name != "" {
		_ = opts.Store.PutSession(sess)
	}

	wsURL, err := BuildKernelWSURL(sess, kid, sid)
	if err != nil {
		return nil, err
	}

	execCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	dialer := websocket.Dialer{
		Proxy:            colabProxyFunc,
		HandshakeTimeout: 30 * time.Second,
	}
	hdr := http.Header{}
	hdr.Set("X-Colab-Client-Agent", ClientAgentValue)
	hdr.Set("X-Colab-Runtime-Proxy-Token", sess.Token)

	conn, resp, err := dialer.DialContext(execCtx, wsURL, hdr)
	if err != nil {
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return nil, fmt.Errorf("Jupyter WebSocket connect failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return nil, fmt.Errorf("Jupyter WebSocket connect failed: %w", redactTokenErr(err, sess.Token))
	}
	defer conn.Close()

	// Extend read deadline on every Pong (paired with 25s Ping ticker) so quiet GPU workloads
	// running >90s never trigger a read timeout or poison gorilla/websocket's reader.
	const wsReadIdleTimeout = 90 * time.Second
	_ = conn.SetReadDeadline(time.Now().Add(wsReadIdleTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsReadIdleTimeout))
	})

	var wsMu sync.Mutex
	writeJSON := func(v any) error {
		wsMu.Lock()
		defer wsMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
		return conn.WriteJSON(v)
	}

	// Background ping + optional TFE keep-alive ticker cancelled immediately when Execute returns.
	bgCtx, bgCancel := context.WithCancel(execCtx)
	defer bgCancel()
	go func() {
		pingT := time.NewTicker(25 * time.Second)
		defer pingT.Stop()
		kaT := time.NewTicker(3 * time.Minute)
		defer kaT.Stop()
		for {
			select {
			case <-bgCtx.Done():
				if execCtx.Err() != nil {
					_ = conn.Close()
				}
				return
			case <-pingT.C:
				wsMu.Lock()
				_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second))
				wsMu.Unlock()
			case <-kaT.C:
				if opts.KeepAlive != nil {
					opts.KeepAlive(bgCtx)
				}
			}
		}
	}()

	msgID := uuid.New().String()
	reqMsg := map[string]any{
		"channel": "shell",
		"header": map[string]any{
			"msg_id":   msgID,
			"username": "agy-pro",
			"session":  sid,
			"date":     time.Now().UTC().Format(time.RFC3339Nano),
			"msg_type": "execute_request",
			"version":  "5.3",
		},
		"parent_header": map[string]any{},
		"metadata":      map[string]any{},
		"content": map[string]any{
			"code":             code,
			"silent":           false,
			"store_history":    false,
			"user_expressions": map[string]any{},
			"allow_stdin":      false,
			"stop_on_error":    true,
		},
	}
	if err := writeJSON(reqMsg); err != nil {
		return nil, fmt.Errorf("send execute_request: %w", err)
	}

	conn.SetReadLimit(maxWSReadBytes)
	res := &ExecResult{
		Images:    map[string][]byte{},
		KernelID:  kid,
		SessionID: sid,
	}
	var outBuf, errBuf, resBuf strings.Builder
	var outTrunc, errTrunc bool
	var curStreamName string
	var curStreamBuf strings.Builder
	var curStreamTrunc bool
	var outputsBytes int
	appendNBOutput := func(item map[string]any, estBytes int) {
		if len(res.Outputs) >= maxExecOutputsCount || outputsBytes+estBytes > maxExecOutputsBytes {
			return
		}
		res.Outputs = append(res.Outputs, item)
		outputsBytes += estBytes
	}
	flushStreamOutput := func() {
		if curStreamName == "" || curStreamBuf.Len() == 0 {
			curStreamName = ""
			curStreamBuf.Reset()
			curStreamTrunc = false
			return
		}
		txt := curStreamBuf.String()
		appendNBOutput(map[string]any{
			"output_type": "stream",
			"name":        curStreamName,
			"text":        splitNotebookLines(txt),
		}, len(txt))
		curStreamName = ""
		curStreamBuf.Reset()
		curStreamTrunc = false
	}
	gotReply := false
	gotIdle := false

	for !(gotReply && gotIdle) {
		if err := execCtx.Err(); err != nil {
			flushStreamOutput()
			res.Stdout = outBuf.String()
			res.Stderr = errBuf.String()
			res.Result = resBuf.String()
			res.Elapsed = time.Since(start)
			return res, err
		}
		mt, payload, rErr := conn.ReadMessage()
		if rErr != nil {
			flushStreamOutput()
			res.Stdout = outBuf.String()
			res.Stderr = errBuf.String()
			res.Result = resBuf.String()
			res.Elapsed = time.Since(start)
			if execCtx.Err() != nil {
				return res, execCtx.Err()
			}
			return res, fmt.Errorf("Jupyter WebSocket read: %w", redactTokenErr(rErr, sess.Token))
		}
		_ = conn.SetReadDeadline(time.Now().Add(wsReadIdleTimeout))

		jm, dErr := DecodeJupyterWSFrame(mt, payload)
		if dErr != nil {
			continue
		}
		if jm.ParentHeader.MsgID != msgID {
			// Still watch for kernel death notifications
			if jm.MsgType == "status" {
				if state, _ := jm.Content["execution_state"].(string); state == "dead" || state == "restarting" {
					res.ExitCode = 1
					res.Error = &ExecError{Name: "KernelError", Value: "remote kernel " + state}
					break
				}
			}
			continue
		}

		switch jm.MsgType {
		case "stream":
			name, _ := jm.Content["name"].(string)
			text, _ := jm.Content["text"].(string)
			if name != "stderr" {
				name = "stdout"
			}
			if curStreamName != "" && curStreamName != name {
				flushStreamOutput()
			}
			curStreamName = name
			appendCapped(&curStreamBuf, text, &curStreamTrunc)
			if name == "stderr" {
				appendCapped(&errBuf, text, &errTrunc)
				if opts.OnStderr != nil {
					opts.OnStderr(text)
				}
			} else {
				appendCapped(&outBuf, text, &outTrunc)
				if opts.OnStdout != nil {
					opts.OnStdout(text)
				}
			}

		case "execute_result", "display_data":
			flushStreamOutput()
			if data, ok := jm.Content["data"].(map[string]any); ok {
				if tp, ok := data["text/plain"].(string); ok && tp != "" {
					if jm.MsgType == "execute_result" {
						if resBuf.Len() > 0 {
							resBuf.WriteByte('\n')
						}
						resBuf.WriteString(tp)
					}
					if opts.OnDisplay != nil {
						opts.OnDisplay("text/plain", tp)
					}
				}
				for _, mime := range []string{"image/png", "image/jpeg"} {
					if b64, ok := data[mime].(string); ok && b64 != "" {
						res.Images[mime] = []byte(b64)
						if opts.OnDisplay != nil {
							opts.OnDisplay(mime, b64)
						}
					}
				}
				outData := make(map[string]any, len(data))
				dataBytes := 0
				for mime, val := range data {
					if sv, ok := val.(string); ok {
						dataBytes += len(sv)
						if strings.HasPrefix(mime, "text/") || mime == "image/svg+xml" {
							outData[mime] = splitNotebookLines(sv)
						} else {
							outData[mime] = sv
						}
					} else {
						outData[mime] = val
					}
				}
				meta, _ := jm.Content["metadata"].(map[string]any)
				if meta == nil {
					meta = map[string]any{}
				}
				nbOut := map[string]any{
					"output_type": jm.MsgType,
					"data":        outData,
					"metadata":    meta,
				}
				if jm.MsgType == "execute_result" {
					nbOut["execution_count"] = nil
				}
				appendNBOutput(nbOut, dataBytes)
			}

		case "error":
			flushStreamOutput()
			ename, _ := jm.Content["ename"].(string)
			evalue, _ := jm.Content["evalue"].(string)
			var tb []string
			if rawTB, ok := jm.Content["traceback"].([]any); ok {
				for _, line := range rawTB {
					if s, ok := line.(string); ok {
						tb = append(tb, s)
					}
				}
			}
			exitCode, handled := parseSystemExit(ename, evalue)
			if handled {
				res.ExitCode = exitCode
				if exitCode != 0 && evalue != "" {
					if _, nErr := strconv.Atoi(strings.TrimSpace(evalue)); nErr != nil {
						appendCapped(&errBuf, evalue+"\n", &errTrunc)
						res.Outputs = append(res.Outputs, map[string]any{
							"output_type": "stream",
							"name":        "stderr",
							"text":        splitNotebookLines(evalue + "\n"),
						})
						if opts.OnStderr != nil {
							opts.OnStderr(evalue + "\n")
						}
					}
				}
			} else {
				res.ExitCode = 1
				res.Error = &ExecError{Name: ename, Value: evalue, Traceback: tb}
				errMsg := formatExecError(res.Error)
				appendCapped(&errBuf, errMsg, &errTrunc)
				if tb == nil {
					tb = []string{}
				}
				res.Outputs = append(res.Outputs, map[string]any{
					"output_type": "error",
					"ename":       ename,
					"evalue":      evalue,
					"traceback":   tb,
				})
				if opts.OnStderr != nil {
					opts.OnStderr(errMsg)
				}
			}

		case "execute_reply":
			gotReply = true
			if status, _ := jm.Content["status"].(string); status == "error" && res.ExitCode == 0 && res.Error == nil {
				ename, _ := jm.Content["ename"].(string)
				evalue, _ := jm.Content["evalue"].(string)
				if code, ok := parseSystemExit(ename, evalue); ok {
					res.ExitCode = code
				} else {
					res.ExitCode = 1
					res.Error = &ExecError{Name: ename, Value: evalue}
				}
			}

		case "status":
			if state, _ := jm.Content["execution_state"].(string); state == "idle" {
				gotIdle = true
			} else if state == "dead" || state == "restarting" {
				res.ExitCode = 1
				res.Error = &ExecError{Name: "KernelError", Value: "remote kernel " + state}
				gotIdle = true
				gotReply = true
			}
		}
	}
	flushStreamOutput()

	res.Stdout = outBuf.String()
	res.Stderr = errBuf.String()
	res.Result = resBuf.String()
	res.Elapsed = time.Since(start)
	return res, nil
}

// parseSystemExit mirrors google-colab-cli's CPython exit semantics:
// SystemExit() / SystemExit(0) -> (0, true), SystemExit(N) -> (N, true), SystemExit("msg") -> (1, true).
func parseSystemExit(ename, evalue string) (int, bool) {
	if ename != "SystemExit" {
		return 0, false
	}
	v := strings.TrimSpace(evalue)
	if v == "" || v == "None" || v == "0" {
		return 0, true
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n, true
	}
	return 1, true
}

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

func formatExecError(e *ExecError) string {
	if e == nil {
		return ""
	}
	if len(e.Traceback) > 0 {
		var b strings.Builder
		for _, line := range e.Traceback {
			b.WriteString(ansiEscapeRe.ReplaceAllString(line, ""))
			b.WriteByte('\n')
		}
		return b.String()
	}
	return fmt.Sprintf("%s: %s\n", e.Name, e.Value)
}

const probeSpecsPython = `
import json, os, shutil, subprocess, sys
out = {"python_ver": sys.version.split()[0], "cpu_count": os.cpu_count() or 0}
try:
    with open("/proc/meminfo") as f:
        mi = {}
        for line in f:
            parts = line.split()
            if len(parts) >= 2:
                mi[parts[0].rstrip(":")] = int(parts[1])
        tot = mi.get("MemTotal", 0) / 1048576.0
        avail = mi.get("MemAvailable", 0) / 1048576.0
        out["ram_total_gb"] = round(tot, 1)
        out["ram_used_gb"] = round(max(0.0, tot - avail), 1)
except Exception:
    pass
try:
    du = shutil.disk_usage("/content")
    out["disk_total_gb"] = round(du.total / (1024**3), 1)
    out["disk_free_gb"] = round(du.free / (1024**3), 1)
except Exception:
    pass
try:
    r = subprocess.run(
        ["nvidia-smi", "--query-gpu=name,memory.used,memory.total,utilization.gpu,temperature.gpu", "--format=csv,noheader,nounits"],
        capture_output=True, text=True, timeout=5
    )
    if r.returncode == 0 and r.stdout.strip():
        p = [x.strip() for x in r.stdout.strip().splitlines()[0].split(",")]
        if len(p) >= 5:
            out["gpu_name"] = p[0]
            out["vram_used_mb"] = float(p[1])
            out["vram_total_mb"] = float(p[2])
            out["gpu_util_pct"] = float(p[3])
            out["gpu_temp_c"] = float(p[4])
except Exception:
    pass
try:
    import torch
    out["torch_ver"] = torch.__version__
    out["cuda_ver"] = torch.version.cuda or ""
except Exception:
    pass
print("__AGY_COLAB_PROBE__" + json.dumps(out))
`

// ProbeHardware inspects live GPU, VRAM, RAM, CPU, disk, and PyTorch/CUDA info on a running VM.
func (c *Client) ProbeHardware(ctx context.Context, sess *SessionRecord) (*HardwareProbe, error) {
	res, err := c.Execute(ctx, sess, probeSpecsPython, ExecOptions{Timeout: 30 * time.Second})
	if err != nil {
		return nil, err
	}
	const marker = "__AGY_COLAB_PROBE__"
	for _, line := range strings.Split(res.Stdout, "\n") {
		if idx := strings.Index(line, marker); idx >= 0 {
			var probe HardwareProbe
			if uErr := json.Unmarshal([]byte(strings.TrimSpace(line[idx+len(marker):])), &probe); uErr != nil {
				return nil, uErr
			}
			return &probe, nil
		}
	}
	return nil, errors.New("hardware probe returned no telemetry")
}
