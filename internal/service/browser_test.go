package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/swombat/souls-house-companion/internal/browser"
	"github.com/swombat/souls-house-companion/internal/client"
	"github.com/swombat/souls-house-companion/internal/policy"
)

func TestBrowserAuthorizationAndErrorCodes(t *testing.T) {
	dir := t.TempDir()
	bridge := &browser.Bridge{StateDir: dir}
	h := &Handler{Browser: bridge}

	granted := policy.Policy{Residents: []policy.Resident{{ID: "mira", Browser: true}}}
	req := client.Request{
		ID:            "op_1",
		ResidentID:    "mira",
		ResidentName:  "Mira",
		Operation:     "browser",
		Arguments:     []byte(`{"command":"tabs","input_size":18}`),
		Policy:        granted,
		InputRequired: true,
		Input:         []byte(`{"command":"tabs"}`),
	}

	// Local switch off -> denied.
	if err := h.AuthorizeInput(req, policy.Policy{}); err == nil || h.ErrorCode(err) != "denied" {
		t.Fatalf("expected denied when switch off, got %v (%q)", err, h.ErrorCode(err))
	}

	// Turn local switch on -> authorized.
	if _, err := browser.SetEnabled(dir, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.AuthorizeInput(req, policy.Policy{}); err != nil {
		t.Fatalf("expected authorized when switch on + grant present, got %v", err)
	}

	// Ungranted resident -> denied.
	ungrantedReq := req
	ungrantedReq.ResidentID = "lume"
	if err := h.AuthorizeInput(ungrantedReq, policy.Policy{}); err == nil || h.ErrorCode(err) != "denied" {
		t.Fatalf("expected denied for ungranted resident, got %v", err)
	}

	// Invalid payload -> invalid error code.
	badReq := req
	badReq.Input = []byte(`{"command":"bogus"}`)
	if _, _, err := h.Handle(context.Background(), badReq, policy.Policy{}); err == nil || h.ErrorCode(err) != "invalid" {
		t.Fatalf("expected invalid error code, got %v (%q)", err, h.ErrorCode(err))
	}

	// Valid payload when Chrome isn't connected -> structured JSON with err == nil.
	data, format, err := h.Handle(context.Background(), req, policy.Policy{})
	if err != nil || format != "json" || !bytes.Contains(data, []byte("chrome_not_connected")) {
		t.Fatalf("expected chrome_not_connected JSON, got err=%v format=%s data=%s", err, format, data)
	}
}

// socketDir is a temp folder with a path short enough to hold a Unix socket.
// On a Mac, t.TempDir() is already longer than the 104 bytes a socket allows.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "shc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestBrowserTimeoutDeliveredThroughClient(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("browser unix socket bridge is Mac/Linux only")
	}
	dir := socketDir(t)
	if _, err := browser.SetEnabled(dir, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	bridge := &browser.Bridge{StateDir: dir, ExpectedVersion: "0.1.0"}
	if err := bridge.Start(ctx); err != nil {
		t.Fatal(err)
	}

	// Connect a fake Chrome extension where step 1 (open) succeeds and step 2 (click) hangs.
	conn, err := net.Dial("unix", filepath.Join(dir, browser.SocketFile))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hello, _ := json.Marshal(map[string]any{"type": "hello", "protocol_version": 1, "extension_version": "0.1.0", "profile_id": "p_1"})
	if err := browser.WriteFrame(conn, hello, browser.MaxFromExtensionBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := browser.ReadFrame(conn, browser.MaxToExtensionBytes); err != nil {
		t.Fatal(err)
	}
	go func() {
		// Step 1: open -> succeeds immediately.
		f1, err := browser.ReadFrame(conn, browser.MaxToExtensionBytes)
		if err != nil {
			return
		}
		var m1 map[string]any
		_ = json.Unmarshal(f1, &m1)
		r1, _ := json.Marshal(map[string]any{"type": "result", "op_id": m1["op_id"], "step_id": m1["step_id"], "ok": true, "data": map[string]any{"profile_id": "p_1", "tab_id": 42}})
		_ = browser.WriteFrame(conn, r1, browser.MaxFromExtensionBytes)
		// Step 2: click -> hang until cancel arrives.
		_, _ = browser.ReadFrame(conn, browser.MaxToExtensionBytes)
		_, _ = browser.ReadFrame(conn, browser.MaxToExtensionBytes) // cancel
	}()

	batchInput := []byte(`{"command":"batch","timeout_seconds":2,"steps":[{"command":"open","url":"https://example.com"},{"command":"click","ref":"e1"}]}`)
	granted := policy.Policy{Residents: []policy.Resident{{ID: "mira", Browser: true}}}

	type postedResult struct {
		format string
		errHdr string
		body   []byte
	}
	gotResult := make(chan postedResult, 1)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/companion/session" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_id": "dev_1", "device_credential": "shcd_next",
				"cable_ticket": "ticket", "revision": 1, "policy": granted,
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/input") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(batchInput)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/result") {
			body, _ := io.ReadAll(r.Body)
			gotResult <- postedResult{
				format: r.Header.Get("X-Companion-Format"),
				errHdr: r.Header.Get("X-Companion-Error"),
				body:   body,
			}
			w.WriteHeader(http.StatusCreated)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		if _, _, err := ws.Read(r.Context()); err != nil {
			return
		}
		send := func(req client.Request) {
			raw, _ := json.Marshal(map[string]any{"message": req})
			_ = ws.Write(r.Context(), websocket.MessageText, raw)
		}
		send(client.Request{Type: "ready", DeviceID: "dev_1", Epoch: "ep_1", Policy: granted})
		send(client.Request{
			Type:          "request",
			ID:            "op_timeout",
			DeviceID:      "dev_1",
			ResidentID:    "mira",
			ResidentName:  "Mira",
			Epoch:         "ep_1",
			Revision:      1,
			Deadline:      time.Now().Add(2 * time.Second),
			Operation:     "browser",
			Arguments:     []byte(fmt.Sprintf(`{"command":"batch","timeout_seconds":2,"input_size":%d}`, len(batchInput))),
			InputRequired: true,
			Policy:        granted,
		})
		for {
			if _, _, err := ws.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	h := &Handler{Browser: bridge}
	c := client.New(h)
	c.HTTP = server.Client()
	c.Save = func(client.State) error { return nil }
	state := client.State{URL: server.URL, DeviceID: "dev_1", Credential: "shcd_old"}

	clientCtx, stopClient := context.WithCancel(ctx)
	defer stopClient()
	go func() { _ = c.RunOnce(clientCtx, &state) }()

	select {
	case res := <-gotResult:
		if res.format != "json" || res.errHdr != "" {
			t.Fatalf("expected normal json result with no error header, got format=%q errHdr=%q body=%s", res.format, res.errHdr, res.body)
		}
		if !bytes.Contains(res.body, []byte(`"outcome_unknown"`)) || !bytes.Contains(res.body, []byte(`"failed_step":2`)) || !bytes.Contains(res.body, []byte(`"command":"open"`)) {
			t.Fatalf("expected partial batch with open + outcome_unknown at step 2, got %s", res.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client never delivered timed-out browser batch result to house")
	}
}
