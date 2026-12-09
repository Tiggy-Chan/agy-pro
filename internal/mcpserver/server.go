package mcpserver

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/colab"
	"github.com/Tiggy-Chan/agy-pro/internal/vault"
	"github.com/Tiggy-Chan/agy-pro/internal/webagent"
)

//go:embed ui/dashboard.html
var dashboardHTML string

const (
	AppResourceURI      = "ui://agy-pro/dashboard.html"
	AppResourceMimeType = "text/html;profile=mcp-app"
	DefaultProtoVersion = "2025-06-18"
)

// Server implements a lightweight, pure-Go Model Context Protocol (MCP) + MCP Apps
// stdio JSON-RPC 2.0 server exposing agy-pro's multi-account pool, Desktop hot-swap,
// Google Colab GPU workbench, and unified Desktop+CLI token usage analytics.
type Server struct {
	vault       *vault.Vault
	agyBin      string
	colabClient *colab.Client
	colabStore  *colab.Store
	colabTokens *colab.VaultTokenProvider
	webStore    *webagent.Store
	webOrch     *webagent.Orchestrator

	writeMu   sync.Mutex
	cancelMu  sync.Mutex
	inFlight  map[string]context.CancelFunc
}

func New(v *vault.Vault, agyBin string) *Server {
	if v == nil {
		v = vault.New("")
	}
	if agyBin == "" {
		agyBin = vault.FindAgyBinary()
	}
	webStore := webagent.NewStore(v.StateDir)
	return &Server{
		vault:       v,
		agyBin:      agyBin,
		colabClient: colab.NewClient(),
		colabStore:  colab.NewStore(v.StateDir),
		colabTokens: colab.NewVaultTokenProvider(v, agyBin),
		webStore:    webStore,
		webOrch:     webagent.NewOrchestrator(webStore),
		inFlight:    map[string]context.CancelFunc{},
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callToolResult struct {
	Content           []textContent `json:"content"`
	StructuredContent any           `json:"structuredContent,omitempty"`
	IsError           bool          `json:"isError,omitempty"`
}

// ServeStdio reads newline-delimited JSON-RPC 2.0 requests from in and writes responses to out.
// Decouples stdin scanning so ctx cancellation exits promptly, honors notifications/cancelled,
// rejects JSON-RPC id:null with -32600, and serializes stdout writes safely.
func (s *Server) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	// Periodically auto-sleep idle agy-pro-owned headless Chrome (default 15m) to reclaim RAM.
	if idle := webagent.BrowserIdleTimeout(); idle > 0 && s.webStore != nil {
		sweepCtx, stopSweep := context.WithCancel(ctx)
		defer stopSweep()
		go func() {
			tk := time.NewTicker(3 * time.Minute)
			defer tk.Stop()
			for {
				select {
				case <-sweepCtx.Done():
					return
				case <-tk.C:
					s.webStore.SweepIdleBrowser(idle)
				}
			}
		}()
	}

	lines := make(chan string, 16)
	scanErrCh := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		scanErrCh <- scanner.Err()
		close(lines)
	}()

	writeResp := func(resp rpcResponse) {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		b, err := json.Marshal(resp)
		if err != nil {
			return
		}
		_, _ = out.Write(append(b, '\n'))
	}

	var wg sync.WaitGroup
	var scanErr error
	ctxCancelled := false
loop:
	for {
		select {
		case <-ctx.Done():
			ctxCancelled = true
			break loop
		case rawLine, ok := <-lines:
			if !ok {
				scanErr = <-scanErrCh
				break loop
			}
			line := strings.TrimSpace(rawLine)
			if line == "" {
				continue
			}
			var req rpcRequest
			if err := json.Unmarshal([]byte(line), &req); err != nil {
				writeResp(rpcResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
				})
				continue
			}
			// MCP prohibits explicit id: null on requests (notifications omit id completely).
			if string(req.ID) == "null" {
				writeResp(rpcResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage("null"),
					Error:   &rpcError{Code: -32600, Message: "invalid request: id must not be null"},
				})
				continue
			}
			// Notifications (omitted id)
			if len(req.ID) == 0 {
				if req.Method == "notifications/cancelled" {
					var cp struct {
						RequestID json.RawMessage `json:"requestId"`
					}
					if json.Unmarshal(req.Params, &cp) == nil && len(cp.RequestID) > 0 {
						s.cancelInFlight(string(cp.RequestID))
					}
				}
				continue
			}

			if req.Method == "tools/call" {
				reqKey := string(req.ID)
				reqCtx, reqCancel := context.WithCancel(ctx)
				s.registerInFlight(reqKey, reqCancel)
				wg.Add(1)
				go func(r rpcRequest, key string, rCtx context.Context, rCancel context.CancelFunc) {
					defer wg.Done()
					defer func() {
						s.unregisterInFlight(key)
						rCancel()
					}()
					resp := s.HandleRequest(rCtx, r)
					// Suppress late replies if client explicitly cancelled this request.
					if rCtx.Err() != nil {
						return
					}
					writeResp(resp)
				}(req, reqKey, reqCtx, reqCancel)
			} else {
				writeResp(s.HandleRequest(ctx, req))
			}
		}
	}
	if ctxCancelled {
		s.cancelAllInFlight()
	}
	wg.Wait()
	return scanErr
}

func (s *Server) registerInFlight(id string, cancel context.CancelFunc) {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	if s.inFlight == nil {
		s.inFlight = map[string]context.CancelFunc{}
	}
	s.inFlight[id] = cancel
}

func (s *Server) unregisterInFlight(id string) {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	delete(s.inFlight, id)
}

func (s *Server) cancelInFlight(id string) {
	s.cancelMu.Lock()
	c := s.inFlight[id]
	delete(s.inFlight, id)
	s.cancelMu.Unlock()
	if c != nil {
		c()
	}
}

func (s *Server) cancelAllInFlight() {
	s.cancelMu.Lock()
	all := make([]context.CancelFunc, 0, len(s.inFlight))
	for id, c := range s.inFlight {
		all = append(all, c)
		delete(s.inFlight, id)
	}
	s.cancelMu.Unlock()
	for _, c := range all {
		c()
	}
}

// HandleRequest processes a single JSON-RPC 2.0 request and returns its response.
func (s *Server) HandleRequest(ctx context.Context, req rpcRequest) rpcResponse {
	okResp := func(res any) rpcResponse {
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res}
	}
	errResp := func(code int, msg string) rpcResponse {
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: code, Message: msg}}
	}

	switch req.Method {
	case "initialize":
		proto := DefaultProtoVersion
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
			proto = p.ProtocolVersion
		}
		return okResp(map[string]any{
			"protocolVersion": proto,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"subscribe": false, "listChanged": false},
				"extensions": map[string]any{
					"io.modelcontextprotocol/ui": map[string]any{},
				},
			},
			"serverInfo": map[string]any{
				"name":    "agy-pro",
				"version": vault.Version,
			},
		})

	case "ping":
		return okResp(map[string]any{})

	case "resources/list":
		return okResp(map[string]any{
			"resources": []map[string]any{
				{
					"uri":         AppResourceURI,
					"name":        "agy-pro Workbench",
					"description": "Interactive dashboard for multi-account pool, Desktop 429 hot-swap, Google Colab GPUs, and unified Desktop+CLI token usage.",
					"mimeType":    AppResourceMimeType,
					"_meta": map[string]any{
						"ui": map[string]any{
							"prefersBorder": false,
						},
					},
				},
			},
		})

	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(-32602, "invalid params")
		}
		if p.URI != AppResourceURI {
			return errResp(-32002, fmt.Sprintf("unknown resource URI: %s", p.URI))
		}
		return okResp(map[string]any{
			"contents": []map[string]any{
				{
					"uri":      AppResourceURI,
					"mimeType": AppResourceMimeType,
					"text":     dashboardHTML,
					"_meta": map[string]any{
						"ui": map[string]any{
							"prefersBorder": false,
						},
					},
				},
			},
		})

	case "tools/list":
		return okResp(map[string]any{
			"tools": toolDefinitions(),
		})

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(-32602, "invalid tools/call params")
		}
		res, unknown := s.callTool(ctx, p.Name, p.Arguments)
		if unknown {
			return errResp(-32602, "unknown tool: "+p.Name)
		}
		return okResp(res)

	default:
		return errResp(-32601, "method not found: "+req.Method)
	}
}
