package colab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestResolveHardwareAndCatalog(t *testing.T) {
	v, acc, shape, err := ResolveHardware("L4", "", true)
	if err != nil || v != VariantGPU || acc != "L4" || shape != ShapeStandard {
		t.Fatalf("expected L4 to force ShapeStandard, got v=%q acc=%q shape=%v err=%v", v, acc, shape, err)
	}
	v, acc, shape, err = ResolveHardware("a100", "", true)
	if err != nil || v != VariantGPU || acc != "A100" || shape != ShapeHighRAM {
		t.Fatalf("expected A100 high-mem -> ShapeHighRAM, got v=%q acc=%q shape=%v err=%v", v, acc, shape, err)
	}
	v, acc, shape, err = ResolveHardware("", "v6e1", true)
	if err != nil || v != VariantTPU || acc != "V6E1" || shape != ShapeStandard {
		t.Fatalf("expected V6E1 TPU standard, got v=%q acc=%q shape=%v err=%v", v, acc, shape, err)
	}
	if _, _, _, err := ResolveHardware("T4", "V5E1", false); err == nil {
		t.Fatalf("expected error when specifying both GPU and TPU")
	}
	if _, _, _, err := ResolveHardware("RTX9999", "", false); err == nil {
		t.Fatalf("expected error for unknown accelerator")
	}
	if _, _, _, err := ResolveHardware("V5E1", "", false); err == nil {
		t.Fatalf("expected error when passing TPU under --gpu")
	}
}

func TestRenewalAnd90DayFIFOExpiry(t *testing.T) {
	today := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	cfg := &AccountBilling{
		BillingDay:        15,
		MonthlyGrantUnits: 200,
	}
	ren := ComputeRenewalInfo(cfg, today)
	if ren.NextRenewalDate != "2026-12-15" || ren.DaysUntilRenewal != 8 {
		t.Fatalf("unexpected renewal: %+v", ren)
	}

	// Balance 320 CU spans Nov 15 (200 CU) + Oct 15 (120 CU left) -> Oct 15 expires soonest (Jan 13, 2027)
	exp := ComputeExpiryInfo(cfg, 320, today)
	if exp == nil || exp.Units != 120 || exp.GrantedAt != "2026-10-15" || exp.ExpiresAt != "2027-01-13" {
		t.Fatalf("unexpected 90d FIFO expiry: %+v", exp)
	}

	// Balance jump detection records automatic grant batch
	cfg2 := &AccountBilling{}
	ObserveBalance(cfg2, 10.0, today.AddDate(0, 0, -1))
	delta, expISO := ObserveBalance(cfg2, 210.0, today)
	if delta != 200.0 || expISO != today.AddDate(0, 0, 90).Format("2006-01-02") || cfg2.BillingDay != 7 {
		t.Fatalf("expected auto grant +200 CU, got delta=%.2f exp=%q day=%d", delta, expISO, cfg2.BillingDay)
	}
}

func TestClientTunnelAPIAndRetryReconcile(t *testing.T) {
	var postAttempts atomic.Int32
	var gotUnassignXSRF string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Colab-Client-Agent") != ClientAgentValue {
			t.Errorf("missing X-Colab-Client-Agent header")
		}
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/tun/m/ccu-info":
			_, _ = w.Write([]byte(")]}'\n{\"currentBalance\":24.5,\"consumptionRateHourly\":5.3,\"assignmentsCount\":1,\"eligibleGpus\":[\"G4\",\"A100\",\"L4\",\"T4\"],\"eligibleTpus\":[\"V6E1\",\"V5E1\"]}"))
		case r.URL.Path == "/tun/m/assignments":
			_, _ = w.Write([]byte(")]}'\n{\"assignments\":[{\"accelerator\":\"A100\",\"endpoint\":\"m-s-abc123\",\"variant\":1,\"machineShape\":1,\"runtimeProxyInfo\":{\"token\":\"ptok\",\"tokenExpiresInSeconds\":3600,\"url\":\"https://vm.example.com\"}}]}"))
		case r.URL.Path == "/tun/m/assign" && r.Method == http.MethodGet:
			if postAttempts.Load() == 0 {
				_, _ = w.Write([]byte(")]}'\n{\"acc\":\"L4\",\"nbh\":\"nbh\",\"token\":\"xsrf-1\",\"variant\":\"GPU\"}"))
			} else {
				// Simulate reconciliation succeeding after ambiguous 503
				_, _ = w.Write([]byte(")]}'\n{\"endpoint\":\"m-s-newvm\",\"accelerator\":\"L4\",\"variant\":1,\"runtimeProxyInfo\":{\"token\":\"ptok2\",\"tokenExpiresInSeconds\":3600,\"url\":\"https://vm2.example.com\"}}"))
			}
		case r.URL.Path == "/tun/m/assign" && r.Method == http.MethodPost:
			n := postAttempts.Add(1)
			if r.Header.Get("X-Goog-Colab-Token") != "xsrf-1" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("transient 503"))
				return
			}
		case r.URL.Path == "/tun/m/unassign/m-s-newvm" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(")]}'\n{\"token\":\"un-xsrf\"}"))
		case r.URL.Path == "/tun/m/unassign/m-s-newvm" && r.Method == http.MethodPost:
			gotUnassignXSRF = r.Header.Get("X-Goog-Colab-Token")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/tun/m/m-s-newvm/keep-alive/":
			if r.Header.Get("X-Colab-Tunnel") != "Google" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient()
	client.BaseURL = srv.URL
	ctx := context.Background()

	ccu, err := client.GetCCUInfo(ctx, "test-tok")
	if err != nil || ccu.CurrentBalance != 24.5 || !ccu.HasPremiumGPU() {
		t.Fatalf("GetCCUInfo failed: ccu=%+v err=%v", ccu, err)
	}
	assigns, err := client.ListAssignments(ctx, "test-tok")
	if err != nil || len(assigns) != 1 || assigns[0].Endpoint != "m-s-abc123" || assigns[0].MachineShape != ShapeHighRAM {
		t.Fatalf("ListAssignments failed: %+v err=%v", assigns, err)
	}
	assigned, err := client.Assign(ctx, "test-tok", VariantGPU, "L4", ShapeStandard)
	if err != nil || assigned.Endpoint != "m-s-newvm" || assigned.Proxy.Token != "ptok2" {
		t.Fatalf("Assign reconcile failed: %+v err=%v", assigned, err)
	}
	if err := client.KeepAlive(ctx, "test-tok", "m-s-newvm"); err != nil {
		t.Fatalf("KeepAlive failed: %v", err)
	}
	if err := client.Unassign(ctx, "test-tok", "m-s-newvm"); err != nil || gotUnassignXSRF != "un-xsrf" {
		t.Fatalf("Unassign failed: xsrf=%q err=%v", gotUnassignXSRF, err)
	}
	web := client.WebURL("m-s-newvm")
	if !strings.Contains(web, "dbu=%2Ftun%2Fm%2Fm-s-newvm") || !strings.Contains(web, "#datalabBackendUrl=") {
		t.Fatalf("unexpected WebURL: %s", web)
	}
}

func TestClientAssign412Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(")]}'\n{\"token\":\"x\"}"))
			return
		}
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = w.Write([]byte("too many assignments"))
	}))
	defer srv.Close()

	c := NewClient()
	c.BaseURL = srv.URL
	_, err := c.Assign(context.Background(), "tok", VariantGPU, "A100", ShapeStandard)
	if !errors.Is(err, ErrTooManyAssignments) {
		t.Fatalf("expected ErrTooManyAssignments, got %v", err)
	}
}

func TestStoreReconcileAndPickAccount(t *testing.T) {
	store := NewStore(t.TempDir())
	_ = store.PutSession(&SessionRecord{Name: "dead-vm", Email: "a@example.com", Endpoint: "m-s-dead"})
	_ = store.PutSession(&SessionRecord{Name: "live-a100", Email: "a@example.com", Endpoint: "m-s-live", Token: "old"})

	active := store.ReconcileAccount("a@example.com", []Assignment{
		{Endpoint: "m-s-live", Accelerator: "A100", Variant: 1, MachineShape: ShapeStandard, Proxy: RuntimeProxyInfo{Token: "fresh", URL: "https://vm"}},
		{Endpoint: "m-s-web999", Accelerator: "L4", Variant: 1, MachineShape: ShapeStandard, Proxy: RuntimeProxyInfo{Token: "webtok", URL: "https://vm2"}},
	})
	if len(active) != 2 {
		t.Fatalf("expected 2 reconciled sessions, got %d", len(active))
	}
	if store.GetSession("dead-vm") != nil {
		t.Fatalf("expected dead-vm pruned")
	}
	if s := store.GetSession("live-a100"); s == nil || s.Token != "fresh" {
		t.Fatalf("expected live-a100 proxy token refreshed, got %+v", s)
	}

	// PickAccountForWork prefers active paid account, else highest paid CU with eligible GPU, never rotates 0-CU accounts for premium GPU
	statuses := map[string]*AccountStatus{
		"free@example.com": {Email: "free@example.com", CCU: &CCUInfo{CurrentBalance: 0, EligibleGPUs: []string{"T4"}}},
		"low@example.com":  {Email: "low@example.com", CCU: &CCUInfo{CurrentBalance: 0.2, EligibleGPUs: []string{"A100", "L4", "T4"}}},
		"rich@example.com": {Email: "rich@example.com", CCU: &CCUInfo{CurrentBalance: 24.0, EligibleGPUs: []string{"G4", "A100", "L4", "T4"}}},
	}
	order := []string{"free@example.com", "low@example.com", "rich@example.com"}
	got, _ := PickAccountForWork(order, "free@example.com", statuses, "A100")
	if got != "rich@example.com" {
		t.Fatalf("expected rich@example.com for A100, got %q", got)
	}
	got2, _ := PickAccountForWork(order, "free@example.com", statuses, "H100")
	if got2 != "" {
		t.Fatalf("expected no match for ineligible H100, got %q", got2)
	}
}

func TestKernelExecuteContentsAndSSHBridge(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var storedFile []byte
	var storedMu sync.Mutex
	var sshGotOrigin string
	var sshGotPubkey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/kernels" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/api/kernels" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"k-1"}`))
		case r.URL.Path == "/api/kernels/k-1/channels":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req jupyterMessage
			_ = json.Unmarshal(raw, &req)
			code, _ := req.Content["code"].(string)
			pid := req.Header.MsgID

			send := func(msgType string, content map[string]any, asBinary bool) {
				msg := map[string]any{
					"msg_type":      msgType,
					"header":        map[string]any{"msg_id": "m", "msg_type": msgType},
					"parent_header": map[string]any{"msg_id": pid},
					"content":       content,
				}
				jb, _ := json.Marshal(msg)
				if !asBinary {
					_ = conn.WriteMessage(websocket.TextMessage, jb)
					return
				}
				// Jupyter binary framing: nbufs=1, offset0=8, followed by JSON bytes
				frame := make([]byte, 8+len(jb))
				binary.BigEndian.PutUint32(frame[0:4], 1)
				binary.BigEndian.PutUint32(frame[4:8], 8)
				copy(frame[8:], jb)
				_ = conn.WriteMessage(websocket.BinaryMessage, frame)
			}

			if strings.Contains(code, "sys.exit(0)") {
				send("error", map[string]any{"ename": "SystemExit", "evalue": "0"}, false)
				send("execute_reply", map[string]any{"status": "error", "ename": "SystemExit", "evalue": "0"}, false)
				send("status", map[string]any{"execution_state": "idle"}, false)
				return
			}
			if strings.Contains(code, "sys.exit(7)") {
				send("error", map[string]any{"ename": "SystemExit", "evalue": "7"}, false)
				send("execute_reply", map[string]any{"status": "error", "ename": "SystemExit", "evalue": "7"}, false)
				send("status", map[string]any{"execution_state": "idle"}, false)
				return
			}
			send("stream", map[string]any{"name": "stdout", "text": "hello gpu\n"}, true)
			send("execute_reply", map[string]any{"status": "ok"}, false)
			send("status", map[string]any{"execution_state": "idle"}, false)

		case r.URL.Path == "/api/contents/content/out.bin" && r.Method == http.MethodPut:
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			dec, _ := base64.StdEncoding.DecodeString(body.Content)
			storedMu.Lock()
			storedFile = dec
			storedMu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"out.bin","type":"file"}`))

		case r.URL.Path == "/api/contents/content/out.bin" && r.Method == http.MethodGet:
			storedMu.Lock()
			b64 := base64.StdEncoding.EncodeToString(storedFile)
			storedMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":    "file",
				"format":  "base64",
				"content": b64,
			})

		case r.URL.Path == "/api/contents/content" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"type":"directory","content":[{"name":"out.bin","path":"content/out.bin","type":"file","size":5}]}`))

		case r.URL.Path == "/colab/ssh":
			sshGotOrigin = r.Header.Get("Origin")
			sshGotPubkey = r.Header.Get("X-Colab-Ssh-Pubkey")
			if sshGotOrigin != "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			mt, data, err := conn.ReadMessage()
			if err == nil {
				_ = conn.WriteMessage(mt, append([]byte("ECHO:"), data...))
			}

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient()
	sess := &SessionRecord{Name: "test-s", Email: "u@example.com", Endpoint: "m-s-1", URL: srv.URL, Token: "rtok"}
	ctx := context.Background()

	// 1. Streaming execution + binary Jupyter frame decode
	var streamed strings.Builder
	res, err := client.Execute(ctx, sess, "print('hi')", ExecOptions{
		Timeout:  10 * time.Second,
		OnStdout: func(c string) { streamed.WriteString(c) },
	})
	if err != nil || res.ExitCode != 0 || streamed.String() != "hello gpu\n" {
		t.Fatalf("Execute failed: res=%+v streamed=%q err=%v", res, streamed.String(), err)
	}

	// 2. CPython SystemExit(0) -> exit 0, SystemExit(7) -> exit 7
	res0, err := client.Execute(ctx, sess, "import sys; sys.exit(0)", ExecOptions{Timeout: 5 * time.Second})
	if err != nil || res0.ExitCode != 0 {
		t.Fatalf("expected SystemExit(0) -> 0, got code=%d err=%v", res0.ExitCode, err)
	}
	res7, err := client.Execute(ctx, sess, "import sys; sys.exit(7)", ExecOptions{Timeout: 5 * time.Second})
	if err != nil || res7.ExitCode != 7 {
		t.Fatalf("expected SystemExit(7) -> 7, got code=%d err=%v", res7.ExitCode, err)
	}

	// 3. Contents API upload / list / download
	tmp := t.TempDir()
	src := filepath.Join(tmp, "in.bin")
	dst := filepath.Join(tmp, "dl.bin")
	wantBytes := []byte{0x89, 'P', 'N', 'G', 0x00, 0x42}
	_ = os.WriteFile(src, wantBytes, 0o600)
	if err := client.UploadFile(ctx, sess, src, "/content/out.bin"); err != nil {
		t.Fatalf("UploadFile failed: %v", err)
	}
	entries, err := client.ListDir(ctx, sess, "/content")
	if err != nil || len(entries) != 1 || entries[0].Name != "out.bin" {
		t.Fatalf("ListDir failed: %+v err=%v", entries, err)
	}
	if _, err := client.DownloadFile(ctx, sess, "/content/out.bin", dst); err != nil {
		t.Fatalf("DownloadFile failed: %v", err)
	}
	gotBytes, _ := os.ReadFile(dst)
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("DownloadFile content mismatch: got %x want %x", gotBytes, wantBytes)
	}

	// 4. /colab/ssh WebSocket bridge (no Origin header + pubkey + binary echo)
	wsURL, err := BuildSSHWSURL(sess, "proxy")
	if err != nil || !strings.Contains(wsURL, "colab-client-agent=ssh-mode-proxy") {
		t.Fatalf("BuildSSHWSURL failed: %q err=%v", wsURL, err)
	}
	conn, err := DialSSHWS(ctx, wsURL, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest user@host")
	if err != nil {
		t.Fatalf("DialSSHWS failed: %v", err)
	}
	if sshGotOrigin != "" || !strings.HasPrefix(sshGotPubkey, "ssh-ed25519 ") {
		t.Fatalf("unexpected ssh handshake headers: origin=%q pubkey=%q", sshGotOrigin, sshGotPubkey)
	}
	var outBuf bytes.Buffer
	_ = BridgeSSHStdio(ctx, conn, bytes.NewReader([]byte("SSH-2.0")), &outBuf)
	if outBuf.String() != "ECHO:SSH-2.0" {
		t.Fatalf("expected ECHO:SSH-2.0 from SSH bridge, got %q", outBuf.String())
	}
	_ = io.EOF
}

func TestExplainSSHHandshakeError(t *testing.T) {
	if msg := ExplainSSHHandshakeError(400, []byte("unsupported key type")); !strings.Contains(msg, "ssh-ed25519") {
		t.Fatalf("expected ed25519 hint, got %q", msg)
	}
	if msg := ExplainSSHHandshakeError(429, []byte(`{"error":"already-active-session","limit":2}`)); !strings.Contains(msg, "2/2") {
		t.Fatalf("expected 2/2 limit message, got %q", msg)
	}
}

func TestResolveHardwareListAndFallback(t *testing.T) {
	list, err := ResolveHardwareList("g4, A100, l4, G4", "", true)
	if err != nil || len(list) != 3 {
		t.Fatalf("expected 3 deduplicated candidates, got %+v err=%v", list, err)
	}
	if list[0].Accelerator != "G4" || list[0].Shape != ShapeStandard ||
		list[1].Accelerator != "A100" || list[1].Shape != ShapeHighRAM ||
		list[2].Accelerator != "L4" || list[2].Shape != ShapeStandard {
		t.Fatalf("unexpected candidate shapes: %+v", list)
	}
	if _, err := ResolveHardwareList("G4,INVALID", "", false); err == nil {
		t.Fatalf("expected error on invalid item in fallback list")
	}

	// Simulate G4 returning 503 -> seamless fallback to L4, plus fast-fail on 412
	var tried []string
	var triedMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acc := r.URL.Query().Get("accelerator")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`)]}'` + "\n" + `{"token":"xsrf-tok","variant":"GPU"}`))
			return
		}
		triedMu.Lock()
		tried = append(tried, acc)
		triedMu.Unlock()
		switch acc {
		case "G4":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("busy"))
		case "L4":
			_, _ = w.Write([]byte(`)]}'` + "\n" + `{"endpoint":"gpu-l4-ok","accelerator":"L4","variant":1,"runtimeProxyInfo":{"token":"pt","tokenExpiresInSeconds":3600,"url":"https://l4.example"}}`))
		case "A100":
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte("too many"))
		}
	}))
	defer srv.Close()

	client := NewClient()
	client.BaseURL = srv.URL
	tokFn := func(context.Context, string, bool) (string, error) { return "tok", nil }

	var statusLogs []string
	cands, _ := ResolveHardwareList("G4,L4", "", false)
	assign, chosen, err := client.AssignFallbackWithRetry(context.Background(), "u@example.com", cands, tokFn, AssignOptions{
		MaxAttempts:    1,
		AttemptTimeout: 5 * time.Second,
		RetryBackoff:   10 * time.Millisecond,
		OnStatus:       func(msg string) { statusLogs = append(statusLogs, msg) },
	})
	if err != nil || assign.Endpoint != "gpu-l4-ok" || chosen.Accelerator != "L4" {
		t.Fatalf("expected fallback to L4, got assign=%+v chosen=%+v err=%v", assign, chosen, err)
	}
	if len(statusLogs) == 0 || !strings.Contains(statusLogs[0], "G4 busy") {
		t.Fatalf("expected fallback status message, got %v", statusLogs)
	}

	// HTTP 412 on first candidate must stop immediately without falling back to L4
	tried = nil
	cands412, _ := ResolveHardwareList("A100,L4", "", false)
	_, _, err = client.AssignFallbackWithRetry(context.Background(), "u@example.com", cands412, tokFn, AssignOptions{
		MaxAttempts:    2,
		AttemptTimeout: 5 * time.Second,
		RetryBackoff:   10 * time.Millisecond,
	})
	if !errors.Is(err, ErrTooManyAssignments) || len(tried) != 1 || tried[0] != "A100" {
		t.Fatalf("expected immediate 412 abort on A100 only, got err=%v tried=%v", err, tried)
	}
}

func TestAssignTimeoutFinalReconcileAdoptsLateVM(t *testing.T) {
	var postCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if postCount.Load() == 0 {
				_, _ = w.Write([]byte(`)]}'` + "\n" + `{"token":"xsrf-1","variant":"GPU"}`))
				return
			}
			// Final reconcile sees the VM finished allocating right after POST timed out
			_, _ = w.Write([]byte(`)]}'` + "\n" + `{"endpoint":"gpu-late-adopted","accelerator":"A100","variant":1,"runtimeProxyInfo":{"token":"late-tok","tokenExpiresInSeconds":3600,"url":"https://late.example"}}`))
			return
		}
		postCount.Add(1)
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewClient()
	client.BaseURL = srv.URL
	assign, err := client.AssignWithOptions(context.Background(), "tok", VariantGPU, "A100", ShapeStandard, AssignOptions{
		MaxAttempts:    1,
		AttemptTimeout: 50 * time.Millisecond,
		RetryBackoff:   10 * time.Millisecond,
	})
	if err != nil || assign == nil || assign.Endpoint != "gpu-late-adopted" {
		t.Fatalf("expected final reconcile to adopt late VM, got assign=%+v err=%v", assign, err)
	}
}

func TestReviewFixesSecurityConcurrencyAndEdgeCases(t *testing.T) {
	// 1. Concurrent Store writes must not lose accounts or sessions
	store := NewStore(t.TempDir())
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			em := "user" + string(rune('a'+idx)) + "@example.com"
			store.ReconcileAccount(em, []Assignment{{
				Endpoint:    "ep-" + string(rune('a'+idx)),
				Accelerator: "L4",
				Variant:     1,
				Proxy:       RuntimeProxyInfo{URL: "https://vm", Token: "t"},
			}})
			_ = store.UpdateState(func(ps *PersistedState) {
				ps.Billing[em] = &AccountBilling{BillingDay: idx + 1, MonthlyGrantUnits: 200}
			})
		}(i)
	}
	wg.Wait()
	if got := len(store.ListSessionsSorted("")); got != 12 {
		t.Fatalf("expected all 12 concurrent sessions preserved, got %d", got)
	}
	if got := len(store.LoadState().Billing); got != 12 {
		t.Fatalf("expected all 12 concurrent billing entries preserved, got %d", got)
	}

	// 2. redactTokenErr removes runtime proxy tokens from *url.Error
	rawErr := &url.Error{Op: "Get", URL: "https://vm.example/api/kernels?colab-runtime-proxy-token=SECRET_TOK_123&authuser=0", Err: errors.New("dial failed SECRET_TOK_123")}
	cleanErr := redactTokenErr(rawErr, "SECRET_TOK_123")
	if strings.Contains(cleanErr.Error(), "SECRET_TOK_123") {
		t.Fatalf("token leaked in redacted error: %v", cleanErr)
	}

	// 3. CleanRemotePath / DeletePath reject path traversal
	for _, bad := range []string{"../kernels/abc", "content/../../etc/passwd", "content/.."} {
		if _, err := CleanRemotePath(bad); err == nil {
			t.Fatalf("expected CleanRemotePath(%q) to fail", bad)
		}
	}
	client := NewClient()
	if err := client.DeletePath(context.Background(), &SessionRecord{URL: "http://127.0.0.1:1"}, "/content"); err == nil {
		t.Fatalf("expected DeletePath(/content) to be refused")
	}

	// 4. formatProxyCommand escapes '%' and rejects control chars
	cmd, err := formatProxyCommand([]string{"/usr/bin/agy-pro", "-s", "foo%h$(id)"}, "/usr/bin/ssh")
	if err != nil {
		t.Fatalf("formatProxyCommand failed: %v", err)
	}
	if !strings.Contains(cmd, "%%h") {
		t.Fatalf("expected %% escaped for OpenSSH, got %q", cmd)
	}
	if _, err := formatProxyCommand([]string{"bad\narg"}, "/usr/bin/ssh"); err == nil {
		t.Fatalf("expected newline rejected in ProxyCommand")
	}

	// 5. POST /tun/m/assign HTTP 200 with empty endpoint & non-zero outcome returns error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tun/m/ccu-info" {
			_, _ = w.Write([]byte(`)]}'` + "\n" + `{"currentBalance":10,"consumptionRateHourly":0,"assignmentsCount":1}`))
			return
		}
		if r.URL.Path == "/tun/m/assignments" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`)]}'` + "\n" + `{"token":"x","variant":"GPU"}`))
			return
		}
		_, _ = w.Write([]byte(`)]}'` + "\n" + `{"outcome":5}`))
	}))
	defer srv.Close()
	c2 := NewClient()
	c2.BaseURL = srv.URL
	if _, err := c2.AssignWithOptions(context.Background(), "tok", VariantGPU, "G4", ShapeStandard, AssignOptions{MaxAttempts: 1, RetryBackoff: time.Millisecond}); err == nil || !strings.Contains(err.Error(), "outcome=5") {
		t.Fatalf("expected outcome=5 error on empty endpoint HTTP 200, got %v", err)
	}

	// 6. ProbeAccount with transient ListAssignments 500 must NOT prune local sessions
	st2 := NewStore(t.TempDir())
	_ = st2.PutSession(&SessionRecord{Name: "keep-me", Email: "u@example.com", Endpoint: "ep-1"})
	tokFn := func(context.Context, string, bool) (string, error) { return "tok", nil }
	_ = c2.ProbeAccount(context.Background(), "u@example.com", tokFn, st2)
	if st2.GetSession("keep-me") == nil {
		t.Fatalf("transient ListAssignments failure must not prune local sessions")
	}

	// 7. ObserveBalance preserves manual BillingDay
	prev := 10.0
	bManual := &AccountBilling{BillingDay: 22, BillingDaySource: "manual", LastSeenBalance: &prev}
	ObserveBalance(bManual, 210.0, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC))
	if bManual.BillingDay != 22 || bManual.BillingDaySource != "manual" {
		t.Fatalf("ObserveBalance clobbered manual billing day: %+v", bManual)
	}
}

func TestActiveWatchEmailsZeroWhenIdleAndScopedWhenActive(t *testing.T) {
	store := NewStore(t.TempDir())
	order := []string{"a@gmail.com", "b@gmail.com", "c@gmail.com"}

	// Idle state (no local sessions, no burning snapshots) MUST return empty -> zero network calls!
	if got := ActiveWatchEmails(store, order); len(got) != 0 {
		t.Fatalf("expected 0 watch targets when idle, got %v", got)
	}

	// Track one active session on b@gmail.com -> only b@gmail.com should be polled
	if err := store.PutSession(&SessionRecord{Name: "l4-1", Email: "b@gmail.com", Endpoint: "ep-1"}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	got := ActiveWatchEmails(store, order)
	if len(got) != 1 || got[0] != "b@gmail.com" {
		t.Fatalf("expected only [b@gmail.com], got %v", got)
	}

	// Cached burning snapshot on c@gmail.com adds c@gmail.com while still skipping idle a@gmail.com
	_ = store.UpdateState(func(ps *PersistedState) {
		ps.Snapshots["a@gmail.com"] = &AccountStatus{Email: "a@gmail.com", CCU: &CCUInfo{CurrentBalance: 100, ConsumptionRateHourly: 0}}
		ps.Snapshots["c@gmail.com"] = &AccountStatus{Email: "c@gmail.com", CCU: &CCUInfo{CurrentBalance: 100, ConsumptionRateHourly: 1.54}}
	})
	got2 := ActiveWatchEmails(store, order)
	if len(got2) != 2 || got2[0] != "b@gmail.com" || got2[1] != "c@gmail.com" {
		t.Fatalf("expected [b@gmail.com c@gmail.com], got %v", got2)
	}
}
