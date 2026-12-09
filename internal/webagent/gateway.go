package webagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

var ErrNoLiveGateway = errors.New("no running `agy-pro web serve` gateway found")

var localControlClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
	},
}

// GatewayConfig configures the pure-Go Streamable HTTP MCP gateway.
type GatewayConfig struct {
	ListenAddr  string // default "127.0.0.1:0"
	Secret      string // optional 256-bit hex secret; auto-generated when empty
	ReadOnly    bool
	EnableShell bool
	Daemon      bool
	Store       *Store
	Workspace   *Workspace
}

// Gateway serves MCP Streamable HTTP on /mcp/<secret> for Gemini Web Developer Mode
// and exposes an authenticated loopback control API on /_control/* for zero-restart
// workspace switching, rollback, status inspection, and delegated task callbacks.
type Gateway struct {
	store        *Store
	ws           *Workspace
	toolkit      *Toolkit
	secret       string
	controlToken string
	readOnly     bool
	enableShell  bool
	daemon       bool

	ln       net.Listener
	httpSrv  *http.Server
	started  float64
	shutdown func()

	mu           sync.Mutex
	publicURL    string
	tunnelKind   string
	sessions     map[string]time.Time
	taskWaiters  map[string]chan TaskReport
	taskReports  map[string]TaskReport
	activeTaskID string
}

type jsonRPCReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonRPCResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCErr     `json:"error,omitempty"`
}

// StartGateway binds a loopback Streamable HTTP MCP server and starts accepting requests.
func StartGateway(cfg GatewayConfig) (*Gateway, error) {
	if cfg.Store == nil {
		cfg.Store = NewStore("")
	}
	if cfg.Workspace == nil {
		ws, err := NewWorkspace("")
		if err != nil {
			return nil, err
		}
		cfg.Workspace = ws
	}
	listenAddr := strings.TrimSpace(cfg.ListenAddr)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	secret := strings.TrimSpace(cfg.Secret)
	if secret == "" {
		secret = randomHex(32) // 256-bit unguessable endpoint secret
	}
	ctrlToken := randomHex(24)

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", listenAddr, err)
	}

	g := &Gateway{
		store:        cfg.Store,
		ws:           cfg.Workspace,
		secret:       secret,
		controlToken: ctrlToken,
		readOnly:     cfg.ReadOnly,
		enableShell:  cfg.EnableShell,
		daemon:       cfg.Daemon,
		ln:           ln,
		started:      nowUnix(),
		sessions:     map[string]time.Time{},
		taskWaiters:  map[string]chan TaskReport{},
		taskReports:  map[string]TaskReport{},
	}
	g.toolkit = NewToolkit(cfg.Workspace, cfg.Store, ToolExecOptions{
		ReadOnly:       cfg.ReadOnly,
		EnableShell:    cfg.EnableShell,
		EnableCallback: true,
		SourceLabel:    "devmode",
		OnTaskReport:   g.deliverTaskReport,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/health", g.handleHealth)
	mux.HandleFunc("/mcp/", g.handleMCP)
	mux.HandleFunc("/mcp", g.handleMCP)
	mux.HandleFunc("/_control/", g.handleControl)

	g.httpSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		_ = g.httpSrv.Serve(ln)
	}()

	_ = g.persistInfo()
	return g, nil
}

// SetShutdownHook registers a callback triggered when POST /_control/shutdown is called.
func (g *Gateway) SetShutdownHook(fn func()) {
	g.mu.Lock()
	g.shutdown = fn
	g.mu.Unlock()
}

// SetPublicEndpoint updates the public HTTPS base URL (e.g. from cloudflared) and refreshes web-gateway.json.
func (g *Gateway) SetPublicEndpoint(baseURL, tunnelKind string) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	g.mu.Lock()
	if base != "" {
		if strings.Contains(base, "/mcp/") {
			g.publicURL = base
		} else {
			g.publicURL = base + "/mcp/" + g.secret
		}
	} else {
		g.publicURL = ""
	}
	g.tunnelKind = tunnelKind
	g.mu.Unlock()
	_ = g.persistInfo()
}

// Toolkit exposes the underlying sandboxed toolkit.
func (g *Gateway) Toolkit() *Toolkit { return g.toolkit }

// Info returns the current GatewayInfo snapshot.
func (g *Gateway) Info() *GatewayInfo {
	g.mu.Lock()
	pub := g.publicURL
	tk := g.tunnelKind
	g.mu.Unlock()
	addr := g.ln.Addr().String()
	return &GatewayInfo{
		PID:          os.Getpid(),
		ListenAddr:   addr,
		LocalMCPURL:  fmt.Sprintf("http://%s/mcp/%s", addr, g.secret),
		PublicMCPURL: pub,
		TunnelKind:   tk,
		ControlURL:   fmt.Sprintf("http://%s/_control", addr),
		ControlToken: g.controlToken,
		Secret:       g.secret,
		Workspace:    g.ws.Root(),
		ReadOnly:     g.readOnly,
		EnableShell:  g.enableShell,
		Daemon:       g.daemon,
		StartedAt:    g.started,
		Version:      vault.Version,
	}
}

func (g *Gateway) persistInfo() error {
	return g.store.WriteGatewayInfo(g.Info())
}

// Close gracefully shuts down the HTTP server and clears web-gateway.json.
func (g *Gateway) Close(ctx context.Context) error {
	g.store.ClearGatewayInfo(os.Getpid())
	return g.httpSrv.Shutdown(ctx)
}

// RegisterTask prepares a callback channel for a delegated task ID.
func (g *Gateway) RegisterTask(taskID string) <-chan TaskReport {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.activeTaskID = taskID
	ch := make(chan TaskReport, 1)
	if existing, ok := g.taskReports[taskID]; ok {
		ch <- existing
		delete(g.taskReports, taskID)
		return ch
	}
	g.taskWaiters[taskID] = ch
	return ch
}

// UnregisterTask cleans up a task callback waiter.
func (g *Gateway) UnregisterTask(taskID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.taskWaiters, taskID)
	delete(g.taskReports, taskID)
	if g.activeTaskID == taskID {
		g.activeTaskID = ""
	}
}

func (g *Gateway) deliverTaskReport(rep TaskReport) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := strings.TrimSpace(rep.TaskID)
	if id == "" {
		id = g.activeTaskID
		rep.TaskID = id
	}
	if id == "" {
		return
	}
	if ch, ok := g.taskWaiters[id]; ok {
		select {
		case ch <- rep:
		default:
		}
		delete(g.taskWaiters, id)
	} else {
		g.taskReports[id] = rep
	}
	if g.activeTaskID == id {
		g.activeTaskID = ""
	}
}

func (g *Gateway) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":        true,
		"service":   "agy-pro-web-gateway",
		"version":   vault.Version,
		"workspace": g.ws.Root(),
		"read_only": g.readOnly,
	})
}

func (g *Gateway) authorizeMCP(r *http.Request) bool {
	// Accept either /mcp/<256-bit-secret> OR /mcp with Authorization: Bearer <secret>.
	if strings.HasPrefix(r.URL.Path, "/mcp/") {
		pathSecret := strings.TrimPrefix(r.URL.Path, "/mcp/")
		pathSecret = strings.TrimSuffix(pathSecret, "/")
		if subtle.ConstantTimeCompare([]byte(pathSecret), []byte(g.secret)) == 1 {
			return true
		}
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(auth, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if subtle.ConstantTimeCompare([]byte(tok), []byte(g.secret)) == 1 {
			return true
		}
	}
	return false
}

func (g *Gateway) handleMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Mcp-Session-Id, MCP-Protocol-Version, Accept")
	w.Header().Set("Access-Control-Allow-Methods", "POST, GET, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !g.authorizeMCP(r) {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodDelete:
		if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
			g.mu.Lock()
			delete(g.sessions, sid)
			g.mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
		return

	case http.MethodGet:
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol": "mcp-streamable-http",
				"server":   "agy-pro-web-gateway",
				"version":  vault.Version,
			})
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, ": agy-pro streamable-http ready\n\n")
		flusher.Flush()
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				_, _ = io.WriteString(w, ": ping\n\n")
				flusher.Flush()
			}
		}

	case http.MethodPost:
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			writeRPCError(w, http.StatusBadRequest, -32700, "failed to read body")
			return
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 {
			writeRPCError(w, http.StatusBadRequest, -32700, "empty body")
			return
		}

		// Handle JSON-RPC batch or single message.
		var reqs []jsonRPCReq
		isBatch := trimmed[0] == '['
		if isBatch {
			if err := json.Unmarshal(trimmed, &reqs); err != nil {
				writeRPCError(w, http.StatusBadRequest, -32700, "parse error: "+err.Error())
				return
			}
		} else {
			var single jsonRPCReq
			if err := json.Unmarshal(trimmed, &single); err != nil {
				writeRPCError(w, http.StatusBadRequest, -32700, "parse error: "+err.Error())
				return
			}
			reqs = []jsonRPCReq{single}
		}

		var responses []jsonRPCResp
		var assignedSID string
		for _, req := range reqs {
			if string(req.ID) == "null" {
				responses = append(responses, jsonRPCResp{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &jsonRPCErr{Code: -32600, Message: "invalid request: id must not be null"},
				})
				continue
			}
			// Notification (no id): accept silently.
			if len(req.ID) == 0 {
				continue
			}
			resp, newSID := g.handleRPC(r.Context(), req)
			if newSID != "" {
				assignedSID = newSID
			}
			responses = append(responses, resp)
		}

		if assignedSID != "" {
			w.Header().Set("Mcp-Session-Id", assignedSID)
		} else if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
			w.Header().Set("Mcp-Session-Id", sid)
		}

		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		var payload []byte
		if isBatch {
			payload, _ = json.Marshal(responses)
		} else {
			payload, _ = json.Marshal(responses[0])
		}

		accept := r.Header.Get("Accept")
		if strings.Contains(accept, "text/event-stream") && !strings.Contains(accept, "application/json") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
		return

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (g *Gateway) handleRPC(ctx context.Context, req jsonRPCReq) (jsonRPCResp, string) {
	okResp := func(res any) jsonRPCResp {
		return jsonRPCResp{JSONRPC: "2.0", ID: req.ID, Result: res}
	}
	errResp := func(code int, msg string) jsonRPCResp {
		return jsonRPCResp{JSONRPC: "2.0", ID: req.ID, Error: &jsonRPCErr{Code: code, Message: msg}}
	}

	switch req.Method {
	case "initialize":
		proto := DefaultGatewayProto
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
			proto = p.ProtocolVersion
		}
		sid := uuid.NewString()
		g.mu.Lock()
		g.sessions[sid] = time.Now()
		g.mu.Unlock()
		return okResp(map[string]any{
			"protocolVersion": proto,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "agy-pro-web-gateway",
				"version": vault.Version,
			},
			"instructions": "Local sandboxed workspace gateway powered by agy-pro. Prefer workspace_snapshot, code_outline, code_search, and batch_read before editing with safe_patch. Use rollback_last if an edit needs reversal.",
		}), sid

	case "ping":
		return okResp(map[string]any{}), ""

	case "tools/list":
		return okResp(map[string]any{
			"tools": g.toolkit.Definitions(),
		}), ""

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(-32602, "invalid tools/call params"), ""
		}
		res, unknown := g.toolkit.Call(ctx, p.Name, p.Arguments)
		if unknown {
			return errResp(-32602, "unknown tool: "+p.Name), ""
		}
		return okResp(res), ""

	default:
		return errResp(-32601, "method not found: "+req.Method), ""
	}
}

func (g *Gateway) handleControl(w http.ResponseWriter, r *http.Request) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") ||
		subtle.ConstantTimeCompare([]byte(strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))), []byte(g.controlToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	sub := strings.TrimPrefix(r.URL.Path, "/_control/")
	w.Header().Set("Content-Type", "application/json")

	switch {
	case sub == "status" && r.Method == http.MethodGet:
		g.mu.Lock()
		activeID := g.activeTaskID
		g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(ControlStatusPayload{
			Gateway:      g.Info().PublicCopy(false),
			ToolCount:    len(g.toolkit.Definitions()),
			SnapshotCnt:  g.toolkit.PatchEngine().SnapshotCount(),
			RecentAudit:  g.toolkit.RecentAudit(25),
			ActiveTaskID: activeID,
		})

	case sub == "workspace" && r.Method == http.MethodPost:
		var body struct {
			Workspace string `json:"workspace"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil || strings.TrimSpace(body.Workspace) == "" {
			http.Error(w, "workspace is required", http.StatusBadRequest)
			return
		}
		if err := g.ws.SetRoot(body.Workspace); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = g.persistInfo()
		_ = json.NewEncoder(w).Encode(g.Info().PublicCopy(false))

	case sub == "rollback" && r.Method == http.MethodPost:
		res, err := g.toolkit.PatchEngine().RollbackLast(g.ws.Root())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(res)

	case sub == "task/register" && r.Method == http.MethodPost:
		var body struct {
			TaskID string `json:"task_id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil || strings.TrimSpace(body.TaskID) == "" {
			http.Error(w, "task_id is required", http.StatusBadRequest)
			return
		}
		g.mu.Lock()
		g.activeTaskID = body.TaskID
		delete(g.taskReports, body.TaskID)
		g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"registered": body.TaskID})

	case strings.HasPrefix(sub, "task/") && r.Method == http.MethodGet:
		taskID := strings.TrimPrefix(sub, "task/")
		g.mu.Lock()
		rep, ok := g.taskReports[taskID]
		g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ready":  ok,
			"report": rep,
		})

	case sub == "shutdown" && r.Method == http.MethodPost:
		_ = json.NewEncoder(w).Encode(map[string]any{"stopping": true})
		g.mu.Lock()
		fn := g.shutdown
		g.mu.Unlock()
		if fn != nil {
			go fn()
		}

	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func writeRPCError(w http.ResponseWriter, status, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(jsonRPCResp{
		JSONRPC: "2.0",
		ID:      json.RawMessage("null"),
		Error:   &jsonRPCErr{Code: code, Message: msg},
	})
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// QueryLiveGatewayStatus queries a running `agy-pro web serve` process via its loopback control server.
func QueryLiveGatewayStatus(ctx context.Context, store *Store) (*ControlStatusPayload, error) {
	info, err := store.LoadLiveGateway()
	if err != nil || info == nil {
		return nil, err
	}
	if info.ControlURL == "" || info.ControlToken == "" {
		return &ControlStatusPayload{Gateway: info.PublicCopy(false)}, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(info.ControlURL, "/")+"/status", nil)
	if err != nil {
		return &ControlStatusPayload{Gateway: info.PublicCopy(false)}, nil
	}
	req.Header.Set("Authorization", "Bearer "+info.ControlToken)
	resp, err := localControlClient.Do(req)
	if err != nil {
		return &ControlStatusPayload{Gateway: info.PublicCopy(false)}, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &ControlStatusPayload{Gateway: info.PublicCopy(false)}, nil
	}
	var payload ControlStatusPayload
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload) == nil && payload.Gateway != nil {
		return &payload, nil
	}
	return &ControlStatusPayload{Gateway: info.PublicCopy(false)}, nil
}

// RequestWorkspaceSwitch asks a running gateway to switch its locked workspace root without restarting.
func RequestWorkspaceSwitch(ctx context.Context, store *Store, newRoot string) (*GatewayInfo, error) {
	info, err := store.LoadLiveGateway()
	if err != nil {
		return nil, err
	}
	if info == nil || info.ControlURL == "" || info.ControlToken == "" {
		return nil, ErrNoLiveGateway
	}
	body, _ := json.Marshal(map[string]string{"workspace": newRoot})
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(info.ControlURL, "/")+"/workspace", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+info.ControlToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := localControlClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("contact web gateway control server: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<18))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("workspace switch failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var updated GatewayInfo
	if err := json.Unmarshal(raw, &updated); err != nil {
		return nil, err
	}
	return updated.PublicCopy(false), nil
}

// RequestGatewayRollback triggers rollback_last against a live gateway (or locally via PatchEngine if no gateway is running).
func RequestGatewayRollback(ctx context.Context, store *Store, workspace string) (*RollbackResult, error) {
	info, _ := store.LoadLiveGateway()
	if info != nil && info.ControlURL != "" && info.ControlToken != "" {
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(info.ControlURL, "/")+"/rollback", nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+info.ControlToken)
			resp, dErr := localControlClient.Do(req)
			if dErr == nil {
				defer resp.Body.Close()
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<18))
				if resp.StatusCode == http.StatusOK {
					var res RollbackResult
					if json.Unmarshal(raw, &res) == nil {
						return &res, nil
					}
				}
				return nil, fmt.Errorf("rollback failed: %s", strings.TrimSpace(string(raw)))
			}
		}
	}
	return NewPatchEngine(store).RollbackLast(workspace)
}

// RegisterRemoteGatewayTask registers a task ID on an externally running `agy-pro web serve` gateway.
func RegisterRemoteGatewayTask(ctx context.Context, info *GatewayInfo, taskID string) error {
	if info == nil || info.ControlURL == "" || info.ControlToken == "" {
		return ErrNoLiveGateway
	}
	body, _ := json.Marshal(map[string]string{"task_id": taskID})
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(info.ControlURL, "/")+"/task/register", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+info.ControlToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := localControlClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("register task failed: HTTP %d", resp.StatusCode)
	}
	return nil
}

// PollRemoteGatewayTask checks if a live gateway has received a report_task_result callback for taskID.
func PollRemoteGatewayTask(ctx context.Context, info *GatewayInfo, taskID string) (*TaskReport, bool) {
	if info == nil || info.ControlURL == "" || info.ControlToken == "" {
		return nil, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(info.ControlURL, "/")+"/task/"+taskID, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+info.ControlToken)
	resp, err := localControlClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var out struct {
		Ready  bool       `json:"ready"`
		Report TaskReport `json:"report"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<18)).Decode(&out) == nil && out.Ready {
		return &out.Report, true
	}
	return nil, false
}

// RequestGatewayShutdown gracefully stops a live foreground or background `-d` web gateway
// over its authenticated loopback control channel (works identically on macOS, Linux, and Windows).
func RequestGatewayShutdown(ctx context.Context, store *Store) error {
	info, err := store.LoadLiveGateway()
	if err != nil {
		return err
	}
	if info == nil {
		return ErrNoLiveGateway
	}
	if info.ControlURL != "" && info.ControlToken != "" {
		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, rErr := http.NewRequestWithContext(reqCtx, http.MethodPost, strings.TrimRight(info.ControlURL, "/")+"/shutdown", nil)
		if rErr == nil {
			req.Header.Set("Authorization", "Bearer "+info.ControlToken)
			if resp, dErr := localControlClient.Do(req); dErr == nil {
				resp.Body.Close()
			}
		}
	}
	// Wait briefly for graceful exit; fall back to terminating our owned PID if stuck.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if !isPIDAlive(info.PID) {
			store.ClearGatewayInfo(info.PID)
			return nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	terminateOwnedPID(info.PID)
	store.ClearGatewayInfo(info.PID)
	return nil
}

// DaemonServeOptions configures spawning `agy-pro web serve` as a detached cross-platform background daemon.
type DaemonServeOptions struct {
	BinaryPath  string
	Workspace   string
	Port        int
	TunnelMode  string
	PublicURL   string
	ReadOnly    bool
	EnableShell bool
	WaitTimeout time.Duration
}

// SpawnGatewayDaemon launches `agy-pro web serve` detached from the current terminal across
// macOS, Linux, and Windows, waits until the live gateway registers its control & tunnel URL,
// and returns the live GatewayInfo snapshot.
func SpawnGatewayDaemon(store *Store, opts DaemonServeOptions) (*GatewayInfo, error) {
	if store == nil {
		store = NewStore("")
	}
	if live, _ := store.LoadLiveGateway(); live != nil {
		return live.PublicCopy(false), nil
	}
	bin := strings.TrimSpace(opts.BinaryPath)
	if bin == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate agy-pro executable: %w", err)
		}
		bin = exe
	}
	wsDir := strings.TrimSpace(opts.Workspace)
	if wsDir == "" {
		wsDir, _ = os.Getwd()
	}
	args := []string{"web", "serve", "--_daemon-child", "--root", wsDir}
	if opts.Port > 0 {
		args = append(args, "--port", fmt.Sprintf("%d", opts.Port))
	}
	if strings.TrimSpace(opts.TunnelMode) != "" {
		args = append(args, "--tunnel", opts.TunnelMode)
	}
	if strings.TrimSpace(opts.PublicURL) != "" {
		args = append(args, "--public-url", opts.PublicURL)
	}
	if opts.ReadOnly {
		args = append(args, "--read-only")
	}
	if opts.EnableShell {
		args = append(args, "--enable-shell")
	}

	if err := os.MkdirAll(store.LogsDir(), 0o700); err != nil {
		return nil, err
	}
	logPath := filepath.Join(store.LogsDir(), "web-gateway.log")
	logF, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "AGY_PRO_STATE_DIR="+store.StateDir)
	cmd.Stdin = nil
	cmd.Stdout = logF
	cmd.Stderr = logF
	detachBackgroundCmd(cmd)
	if err := cmd.Start(); err != nil {
		_ = logF.Close()
		return nil, fmt.Errorf("spawn background web gateway: %w", err)
	}
	childPID := cmd.Process.Pid
	_ = cmd.Process.Release()
	_ = logF.Close()

	waitDur := opts.WaitTimeout
	if waitDur <= 0 {
		waitDur = 20 * time.Second
	}
	deadline := time.Now().Add(waitDur)
	var fallbackLive *GatewayInfo
	wantPublic := opts.PublicURL != "" || opts.TunnelMode == "cloudflared" || (opts.TunnelMode == "auto" && FindCloudflaredForStore(store) != "")
	for time.Now().Before(deadline) {
		if live, _ := store.LoadLiveGateway(); live != nil && live.PID == childPID {
			fallbackLive = live
			if !wantPublic || live.PublicMCPURL != "" {
				return live.PublicCopy(false), nil
			}
		}
		if !isPIDAlive(childPID) {
			return nil, fmt.Errorf("background gateway exited early (see %s)", logPath)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if fallbackLive != nil {
		return fallbackLive.PublicCopy(false), nil
	}
	return nil, fmt.Errorf("timed out waiting for background gateway startup (see %s)", logPath)
}
