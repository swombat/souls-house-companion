//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	if err != nil || stAfterFail.Credential == "" || !stAfterFail.Paused || !stAfterFail.RevokePending || stAfterFail.Uninstalled {
		t.Fatalf("expected retained credential, Paused=true, and RevokePending=true after failed revoke, got %+v (err=%v)", stAfterFail, err)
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
	if err != nil || !stFinal.Uninstalled || stFinal.RevokePending || stFinal.Credential != "" {
		t.Fatalf("expected cleared credential, RevokePending=false, and Uninstalled=true after confirmed revoke, got %+v (err=%v)", stFinal, err)
	}
}

func TestDisconnectRemainsPendingWhenStateSaveFails(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "companion")
	folderDir := filepath.Join(t.TempDir(), "Shared")
	if err := os.MkdirAll(folderDir, 0700); err != nil {
		t.Fatal(err)
	}
	volumes.SetWindowsStateDir(stateDir)

	var allowRevoke atomic.Bool
	var sessionHits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/companion/session":
			sessionHits.Add(1)
			http.Error(w, "unexpected session", http.StatusInternalServerError)
		case "/api/v1/companion/revoke":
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

	var failSave atomic.Bool
	failSave.Store(true)

	app := newAppController(stateDir)
	app.httpClient = server.Client()
	app.saveState = func(dir string, st client.State) error {
		if failSave.Load() {
			return errors.New("simulated disk full")
		}
		return client.Save(dir, st)
	}
	if err := app.addFolder(folderDir); err != nil {
		t.Fatal(err)
	}

	app.disconnect()
	status, _, paired, paused, revPending := app.snapshotVisualState()
	if !paired || !paused || !revPending || !strings.Contains(status, "save failed") {
		t.Fatalf("expected save-failed paused-for-this-run status when state.json save failed, got (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}

	// togglePause must NOT resume while revoke is pending in memory.
	app.togglePause()
	status, _, paired, paused, revPending = app.snapshotVisualState()
	if !paired || !paused || !revPending {
		t.Fatalf("togglePause cleared pending revoke: (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}

	// Service loop must stay in revoke-retry mode and never dial /session.
	app.startServiceLoop()
	time.Sleep(300 * time.Millisecond)
	if sessionHits.Load() != 0 {
		t.Fatalf("service loop dialled /session (%d hits) while revoke was pending in memory", sessionHits.Load())
	}

	// Recover disk writes and house reachability: revoke completes and clears credential.
	failSave.Store(false)
	allowRevoke.Store(true)
	app.wakeService()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, _, paired, _, revPending = app.snapshotVisualState()
		if !paired && !revPending && status == "Not paired" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	app.shutdown()
	if paired || revPending || status != "Not paired" {
		t.Fatalf("recovered disconnect state = (%q, paired=%v, revPending=%v), want Not paired", status, paired, revPending)
	}
	if sessionHits.Load() != 0 {
		t.Fatalf("service loop dialled /session (%d hits) during revoke recovery", sessionHits.Load())
	}
	stFinal, err := client.Load(stateDir)
	if err != nil || !stFinal.Uninstalled || stFinal.RevokePending || stFinal.Credential != "" {
		t.Fatalf("expected cleared credential & Uninstalled=true after recovery, got %+v (err=%v)", stFinal, err)
	}
}

func TestDisconnectRecoversLostSessionRotationWithoutOpeningCable(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "companion")
	folderDir := filepath.Join(t.TempDir(), "Shared")
	if err := os.MkdirAll(folderDir, 0700); err != nil {
		t.Fatal(err)
	}
	volumes.SetWindowsStateDir(stateDir)

	const (
		initialCred = "shcd_initial_credential_12345678901234567890123"
		rotatedCred = "shcd_rotated_credential_12345678901234567890123"
	)

	var mu sync.Mutex
	currentCred := initialCred
	recoveredReqID := ""
	var cableHits atomic.Int32
	var revokeUnauthorizedHits atomic.Int32
	var revokeAcceptedHits atomic.Int32
	sessionRotated := make(chan struct{})
	var firstSessionOnce atomic.Bool

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.URL.Path {
		case "/api/v1/companion/session":
			var body struct {
				RequestID string `json:"request_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)

			mu.Lock()
			isFirst := firstSessionOnce.CompareAndSwap(false, true)
			if isFirst {
				// House rotates the credential and stores the recovery request_id,
				// then the response is lost because Disconnect cancels the request.
				if auth != initialCred || body.RequestID == "" {
					mu.Unlock()
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				currentCred = rotatedCred
				recoveredReqID = body.RequestID
				mu.Unlock()
				close(sessionRotated)
				<-r.Context().Done()
				return
			}
			// Recovery replay: old credential + matching request_id returns rotated credential.
			okReplay := auth == initialCred && body.RequestID != "" && body.RequestID == recoveredReqID
			mu.Unlock()
			if !okReplay {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_id":         "dev-win",
				"device_credential": rotatedCred,
				"cable_ticket":      "ticket-recovery-unused",
				"revision":          1,
				"policy":            policy.Policy{},
			})
		case "/cable":
			cableHits.Add(1)
			http.Error(w, "cable must not open during disconnect recovery", http.StatusInternalServerError)
		case "/api/v1/companion/revoke":
			mu.Lock()
			want := currentCred
			mu.Unlock()
			if auth != want {
				revokeUnauthorizedHits.Add(1)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			revokeAcceptedHits.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()

	initial := client.State{
		URL:        server.URL,
		DeviceID:   "dev-win",
		Credential: initialCred,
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

	select {
	case <-sessionRotated:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for house to rotate credential on /session")
	}

	// Disconnect cancels the in-flight /session before the rotated credential reaches the client.
	// tryCompleteRevoke must hit 401 with initialCred, replay PendingSession without opening /cable,
	// and succeed on /revoke with rotatedCred.
	app.disconnect()
	app.shutdown()

	if cableHits.Load() != 0 {
		t.Fatalf("expected 0 /cable dials during revoke recovery, got %d", cableHits.Load())
	}
	if revokeUnauthorizedHits.Load() == 0 {
		t.Fatalf("expected initial /revoke with stale credential to receive 401")
	}
	if revokeAcceptedHits.Load() != 1 {
		t.Fatalf("expected /revoke to succeed once with recovered credential, got %d", revokeAcceptedHits.Load())
	}
	status, _, paired, _, revPending := app.snapshotVisualState()
	if paired || revPending || status != "Not paired" {
		t.Fatalf("post-recovery disconnect state = (%q, paired=%v, revPending=%v), want Not paired", status, paired, revPending)
	}
	stFinal, err := client.Load(stateDir)
	if err != nil || !stFinal.Uninstalled || stFinal.RevokePending || stFinal.Credential != "" || stFinal.PendingSession != "" {
		t.Fatalf("expected cleanly uninstalled state after recovery, got %+v (err=%v)", stFinal, err)
	}
}

func TestDisconnectDirectsOwnerToHouseWhenAuthorityUnrecoverable(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "companion")
	folderDir := filepath.Join(t.TempDir(), "Shared")
	if err := os.MkdirAll(folderDir, 0700); err != nil {
		t.Fatal(err)
	}
	volumes.SetWindowsStateDir(stateDir)

	var sessionHits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/companion/session":
			sessionHits.Add(1)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/api/v1/companion/revoke":
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer server.Close()

	initial := client.State{
		URL:        server.URL,
		DeviceID:   "dev-win",
		Credential: "shcd_stale_credential_1234567890123456789012345",
	}
	if err := client.Save(stateDir, initial); err != nil {
		t.Fatal(err)
	}

	app := newAppController(stateDir)
	app.httpClient = server.Client()
	if err := app.addFolder(folderDir); err != nil {
		t.Fatal(err)
	}

	app.disconnect()
	status, _, paired, paused, revPending := app.snapshotVisualState()
	if !paired || !paused || !revPending || !strings.Contains(status, "Revoke in house") {
		t.Fatalf("expected Revoke in house (access paused), got (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}
	app.mu.Lock()
	fullStatus := app.statusText
	app.mu.Unlock()
	if !strings.Contains(fullStatus, "/computers") {
		t.Fatalf("expected statusText to direct owner to /computers, got %q", fullStatus)
	}
	app.shutdown()

	// Durable local block must survive restart and never dial /session.
	stAfter, err := client.Load(stateDir)
	if err != nil || !stAfter.Paused || !stAfter.RevokePending || stAfter.Uninstalled {
		t.Fatalf("expected durable local block after unrecoverable authority error, got %+v (err=%v)", stAfter, err)
	}
	app2 := newAppController(stateDir)
	app2.httpClient = server.Client()
	app2.startServiceLoop()
	time.Sleep(300 * time.Millisecond)
	app2.shutdown()
	if sessionHits.Load() != 0 {
		t.Fatalf("fresh controller dialled /session (%d hits) while revoke was pending", sessionHits.Load())
	}
}

func TestTogglePauseFailsClosedWhenStateSaveFails(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "companion")
	initial := client.State{
		URL:        "https://souls.house",
		DeviceID:   "dev-win",
		Credential: "shcd_initial_credential_12345678901234567890123",
	}
	if err := client.Save(stateDir, initial); err != nil {
		t.Fatal(err)
	}

	var failSave atomic.Bool
	failSave.Store(true)
	app := newAppController(stateDir)
	app.saveState = func(dir string, st client.State) error {
		if failSave.Load() {
			return errors.New("simulated disk full")
		}
		return client.Save(dir, st)
	}

	// Pausing when disk save fails must stay paused in memory.
	app.togglePause()
	status, _, paired, paused, revPending := app.snapshotVisualState()
	if !paired || !paused || revPending || !strings.Contains(status, "save failed") {
		t.Fatalf("expected Paused for this run (save failed) when save fails on pause, got (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}

	// Resuming while disk save still fails must remain paused.
	app.togglePause()
	status, _, paired, paused, revPending = app.snapshotVisualState()
	if !paired || !paused || revPending || !strings.Contains(status, "save failed") {
		t.Fatalf("expected Paused for this run (save failed) when save fails on resume, got (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}

	// Once disk save succeeds, Resume clears pause.
	failSave.Store(false)
	app.togglePause()
	status, _, paired, paused, revPending = app.snapshotVisualState()
	if !paired || paused || revPending || status != "Connecting" {
		t.Fatalf("expected Connecting after successful resume, got (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}
	app.shutdown()
}

func TestSessionRefreshPreservesPendingRevokeAcrossRestart(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "companion")
	folderDir := filepath.Join(t.TempDir(), "Shared")
	if err := os.MkdirAll(folderDir, 0700); err != nil {
		t.Fatal(err)
	}
	volumes.SetWindowsStateDir(stateDir)

	sessionReached := make(chan struct{})
	releaseSession := make(chan struct{})
	var sessionOnce atomic.Bool
	var sessionHits atomic.Int32
	var allowRevoke atomic.Bool

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/companion/session":
			sessionHits.Add(1)
			if sessionOnce.CompareAndSwap(false, true) {
				close(sessionReached)
				<-releaseSession
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_id":         "dev-win",
				"device_credential": "shcd_rotated_credential_12345678901234567890123",
				"cable_ticket":      "ticket-1",
				"revision":          1,
				"policy":            policy.Policy{},
			})
		case "/api/v1/companion/revoke":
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

	// Intercept RunOnce's post-session credential save so we know it ran after disconnect saved RevokePending.
	rotatedSaved := make(chan struct{}, 1)
	app.saveState = func(dir string, st client.State) error {
		err := client.Save(dir, st)
		if err == nil && st.Credential == "shcd_rotated_credential_12345678901234567890123" {
			select {
			case rotatedSaved <- struct{}{}:
			default:
			}
		}
		return err
	}

	app.startServiceLoop()
	select {
	case <-sessionReached:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /session request")
	}

	// Trigger Disconnect while /session is in flight (house /revoke unreachable).
	disconnectDone := make(chan struct{})
	go func() {
		app.disconnect()
		close(disconnectDone)
	}()

	// Wait until Disconnect has durably saved RevokePending=true to state.json.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := client.Load(stateDir); err == nil && st.RevokePending && st.Paused {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stBeforeRelease, err := client.Load(stateDir)
	if err != nil || !stBeforeRelease.RevokePending || !stBeforeRelease.Paused {
		t.Fatalf("expected RevokePending=true & Paused=true before releasing /session, got %+v (err=%v)", stBeforeRelease, err)
	}

	// Release /session response so RunOnce saves the rotated credential from its stale snapshot.
	close(releaseSession)
	<-disconnectDone
	select {
	case <-rotatedSaved:
	case <-time.After(500 * time.Millisecond):
		// If context cancellation aborted /session before RunOnce reached c.Save,
		// deterministically invoke saveSessionState with a stale rotated snapshot
		// (Paused=false, RevokePending=false) to prove it cannot overwrite Disconnect.
		stale := initial
		stale.Credential = "shcd_rotated_credential_12345678901234567890123"
		stale.Paused = false
		stale.RevokePending = false
		if err := app.saveSessionState(stale); err != nil {
			t.Fatalf("saveSessionState with stale snapshot failed: %v", err)
		}
	}
	app.shutdown()

	// Disk state must have the rotated credential AND retain RevokePending=true, Paused=true.
	stAfterRace, err := client.Load(stateDir)
	if err != nil || stAfterRace.Credential != "shcd_rotated_credential_12345678901234567890123" || !stAfterRace.RevokePending || !stAfterRace.Paused || stAfterRace.Uninstalled {
		t.Fatalf("session refresh lost rotated credential or overwrote pending revoke: %+v (err=%v)", stAfterRace, err)
	}

	// Fresh controller (restart) must see pending revoke and never dial /session.
	sessionsBeforeRestart := sessionHits.Load()
	app2 := newAppController(stateDir)
	app2.httpClient = server.Client()
	app2.startServiceLoop()
	time.Sleep(300 * time.Millisecond)
	if sessionHits.Load() != sessionsBeforeRestart {
		t.Fatalf("fresh controller dialled /session after restart (before=%d, after=%d)", sessionsBeforeRestart, sessionHits.Load())
	}
	status, _, paired, paused, revPending := app2.snapshotVisualState()
	if !paired || !paused || !revPending || !strings.Contains(status, "Disconnect pending") {
		t.Fatalf("fresh controller state = (%q, paired=%v, paused=%v, revPending=%v)", status, paired, paused, revPending)
	}

	// Restore /revoke: fresh controller completes revoke and clears credential.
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
	if err != nil || !stFinal.Uninstalled || stFinal.RevokePending || stFinal.Credential != "" {
		t.Fatalf("expected cleared credential & Uninstalled=true after recovery, got %+v (err=%v)", stFinal, err)
	}
}
