//go:build windows

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/swombat/souls-house-companion/internal/client"
	"github.com/swombat/souls-house-companion/internal/policy"
	"github.com/swombat/souls-house-companion/internal/volumes"
)

func TestServiceConnectingUntilReadyAndDisconnectRecovery(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "companion")
	folderDir := filepath.Join(t.TempDir(), "Shared")
	if err := os.MkdirAll(folderDir, 0700); err != nil {
		t.Fatal(err)
	}
	volumes.SetWindowsStateDir(stateDir)

	var allowSession atomic.Bool
	var allowRevoke atomic.Bool
	var sessionHits atomic.Int32
	var revokeHits atomic.Int32
	readyGate := make(chan struct{})

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/companion/session":
			sessionHits.Add(1)
			if !allowSession.Load() {
				http.Error(w, "offline", http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_id":         "dev-win",
				"device_credential": "shcd_rotated_credential_12345678901234567890123",
				"cable_ticket":      "ticket-1",
				"revision":          1,
				"policy":            policy.Policy{},
			})
		case "/cable":
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
			if err != nil {
				return
			}
			defer ws.CloseNow()
			_, _, _ = ws.Read(r.Context())
			<-readyGate
			b, _ := json.Marshal(map[string]any{
				"message": client.Request{Type: "ready", DeviceID: "dev-win", Epoch: "ep1"},
			})
			_ = ws.Write(r.Context(), websocket.MessageText, b)
			<-r.Context().Done()
		case "/api/v1/companion/revoke":
			revokeHits.Add(1)
			if !allowRevoke.Load() {
				http.Error(w, "unreachable", http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()

	initial := client.State{
		URL:        server.URL,
		DeviceID:   "dev-win",
		Credential: "shcd_initial_credential_12345678901234567890123",
	}
	if err := client.Save(stateDir, initial); err != nil {
		t.Fatal(err)
	}

	app := newAppController(stateDir)
	app.httpClient = server.Client()
	if err := app.addFolder(folderDir); err != nil {
		t.Fatal(err)
	}
	app.startServiceLoop()

	// 1. While session fails, status must stay "Connecting", never "Connected".
	time.Sleep(250 * time.Millisecond)
	status, _, _, _, _ := app.snapshotVisualState()
	if status != "Connecting" {
		t.Fatalf("offline retry visual state = %q, want Connecting", status)
	}

	// 2. Allow session, hold ready frame: still Connecting until ready arrives.
	allowSession.Store(true)
	app.wakeService()
	time.Sleep(250 * time.Millisecond)
	status, _, _, _, _ = app.snapshotVisualState()
	if status != "Connecting" {
		t.Fatalf("pre-ready visual state = %q, want Connecting", status)
	}

	// 3. Release ready frame: transitions to Connected.
	close(readyGate)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, _, _, _, _ = app.snapshotVisualState()
		if status == "Connected" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if status != "Connected" {
		t.Fatalf("post-ready visual state = %q, want Connected", status)
	}

	// 4. Disconnect while house revoke endpoint is unreachable:
	//    must pause locally, keep credential, and show pending revoke.
	allowRevoke.Store(false)
	app.disconnect()
	status, _, paired, paused, revPending := app.snapshotVisualState()
	if !paired || !paused || !revPending || !strings.Contains(status, "Disconnect pending") {
		t.Fatalf("failed disconnect state = (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}
	stAfterFail, err := client.Load(stateDir)
	if err != nil || stAfterFail.Credential == "" || !stAfterFail.Paused || stAfterFail.Uninstalled {
		t.Fatalf("expected retained credential & Paused=true after failed revoke, got %+v (err=%v)", stAfterFail, err)
	}
	app.shutdown()

	// 5. Simulate restart while house is still unreachable:
	//    must remain paused/pending and never dial /session.
	sessionsBeforeRestart := sessionHits.Load()
	app2 := newAppController(stateDir)
	app2.httpClient = server.Client()
	app2.startServiceLoop()
	time.Sleep(300 * time.Millisecond)
	if sessionHits.Load() != sessionsBeforeRestart {
		t.Fatalf("restarted app dialled /session while revoke was pending")
	}
	status, _, paired, paused, revPending = app2.snapshotVisualState()
	if !paired || !paused || !revPending {
		t.Fatalf("restarted pending state = (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}

	// 6. Restore house reachability: revoke completes and clears credential.
	allowRevoke.Store(true)
	app2.wakeService()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, _, paired, _, revPending = app2.snapshotVisualState()
		if !paired && !revPending && status == "Not paired" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	app2.shutdown()
	if paired || revPending || status != "Not paired" {
		t.Fatalf("recovered disconnect state = (%q, paired=%v, revPending=%v), want Not paired", status, paired, revPending)
	}
	stFinal, err := client.Load(stateDir)
	if err != nil || !stFinal.Uninstalled || stFinal.Credential != "" {
		t.Fatalf("expected cleared credential & Uninstalled=true after confirmed revoke, got %+v (err=%v)", stFinal, err)
	}
}
