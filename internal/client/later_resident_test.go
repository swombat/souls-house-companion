package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/swombat/souls-house-companion/internal/policy"
)

// With the owner's yes, a resident added in the house after pairing is reported
// and served with what the paired residents share. Without it (every computer
// that updates from an older version) nothing changes for them, although the
// house already grants commands and Mira has them. The saved ceiling is never
// touched.
func TestLaterResidentNeedsTheOwnersYes(t *testing.T) {
	for _, yes := range []bool{false, true} {
		t.Run(fmt.Sprintf("yes=%v", yes), func(t *testing.T) { laterResidentConnection(t, yes) })
	}
}

func laterResidentConnection(t *testing.T, yes bool) {
	disk := []policy.Grant{{Volume: "disk", Access: policy.Write}}
	house := policy.Policy{Residents: []policy.Resident{
		{ID: "mira", Volumes: disk}, {ID: "reed", Volumes: []policy.Grant{}, Execute: true},
	}}
	reports := make(chan string, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/companion/session" {
			json.NewEncoder(w).Encode(map[string]any{"device_id": "device", "device_credential": "shcd_next",
				"cable_ticket": "synthetic-ticket", "revision": 1, "policy": house})
			return
		}
		if r.URL.Path != "/cable" {
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx, stop := context.WithTimeout(r.Context(), 3*time.Second)
		defer stop()
		ws.Read(ctx) // subscribe
		send := func(request Request) {
			b, _ := json.Marshal(map[string]any{"message": request})
			ws.Write(ctx, websocket.MessageText, b)
		}
		send(Request{Type: "ready", DeviceID: "device", Epoch: "e", Policy: house})
		if _, raw, err := ws.Read(ctx); err == nil {
			reports <- string(raw)
		}
		send(Request{Type: "request", ID: "op", DeviceID: "device", Epoch: "e", ResidentID: "reed", Operation: "execute",
			Deadline: time.Now().Add(20 * time.Second), Policy: house})
		<-ctx.Done()
	}))
	defer server.Close()
	served := make(chan policy.Policy, 1)
	c := New(handlerFunc(func(_ context.Context, _ Request, ceiling policy.Policy) ([]byte, string, error) {
		served <- ceiling
		return []byte("{}"), "json", nil
	}))
	tlsClient(c, server)
	var saved State
	c.Save = func(s State) error { saved = s; return nil }
	state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old", LaterResidents: yes, Ceiling: policy.Policy{
		Residents: []policy.Resident{{ID: "mira", Execute: true, Volumes: disk}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = c.RunOnce(ctx, &state) }()

	select {
	case report := <-reports:
		if yes != strings.Contains(report, `{\"id\":\"reed\",\"execute\":true,\"volumes\":[{\"volume\":\"disk\",\"access\":\"write\"}]}`) {
			t.Errorf("later resident reported = %v: %s", !yes, report)
		}
	case <-ctx.Done():
		t.Fatal("no report")
	}
	select {
	case ceiling := <-served:
		if got := policy.AllowsExecute(ceiling, house, "reed"); got != yes {
			t.Errorf("the handler's ceiling allows the later resident = %v", got)
		}
	case <-ctx.Done():
		t.Fatal("request not served")
	}
	cancel()
	<-done
	if len(saved.Ceiling.Residents) != 1 {
		t.Errorf("saved ceiling changed: %+v", saved.Ceiling)
	}
}

// Mira can write, Reed can read, and the house grants both write. Taking Reed
// off the list must not hand him Mira's access as a "later" resident, whoever
// rewrites state.json, including a companion that predates the yes.
func TestRemovingAResidentVoidsTheYes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	grant := func(a policy.Access) []policy.Grant { return []policy.Grant{{Volume: "disk", Access: a}} }
	mira := policy.Resident{ID: "mira", Volumes: grant(policy.Write)}
	reed := policy.Resident{ID: "reed", Volumes: grant(policy.Read)}
	house := policy.Policy{Residents: []policy.Resident{mira, {ID: "reed", Volumes: grant(policy.Write)}}}
	save := func(device string, residents ...policy.Resident) State {
		t.Helper()
		if err := Save(dir, State{DeviceID: device, Ceiling: policy.Policy{Residents: residents}}); err != nil {
			t.Fatal(err)
		}
		state, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	if err := SetLaterResidents(dir, save("device", mira, reed), true); err != nil {
		t.Fatal(err)
	}
	if !save("device", reed, mira).LaterResidents {
		t.Fatal("the yes didn't last for the same residents")
	}
	removed := save("device", mira)
	if removed.LaterResidents || policy.Allows(removed.ceilingFor(house), house, "reed", "disk", policy.Read) {
		t.Fatal("removing a resident gave them access")
	}
	if save("another-enrollment", mira, reed).LaterResidents {
		t.Fatal("the yes outlived its enrollment")
	}
	if err := os.WriteFile(filepath.Join(dir, LaterResidentsFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if save("device", mira, reed).LaterResidents {
		t.Fatal("a damaged file counted as a yes")
	}
}

// Changing the answer while connected needs no pause: an idle connection drops
// by itself, the next one reports the new answer, and after a no, nothing sent
// on the open connection starts.
func TestLaterResidentsChangeWhileConnected(t *testing.T) {
	disk := []policy.Grant{{Volume: "disk", Access: policy.Write}}
	house := policy.Policy{Residents: []policy.Resident{{ID: "mira", Volumes: disk}, {ID: "reed", Volumes: disk}}}
	reports := make(chan bool, 1)
	sendRequest := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/companion/session" {
			json.NewEncoder(w).Encode(map[string]any{"device_id": "device", "device_credential": "shcd_next",
				"cable_ticket": "synthetic-ticket", "revision": 1, "policy": house})
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		ctx, stop := context.WithTimeout(r.Context(), 10*time.Second)
		defer stop()
		ws.Read(ctx) // subscribe
		send := func(request Request) {
			b, _ := json.Marshal(map[string]any{"message": request})
			ws.Write(ctx, websocket.MessageText, b)
		}
		send(Request{Type: "ready", DeviceID: "device", Epoch: "e", Policy: house})
		_, raw, err := ws.Read(ctx)
		if err != nil {
			return
		}
		reports <- strings.Contains(string(raw), "reed")
		gone := ws.CloseRead(ctx)
		select {
		case <-sendRequest:
			send(Request{Type: "request", ID: "op", DeviceID: "device", Epoch: "e", ResidentID: "reed", Operation: "list",
				Deadline: time.Now().Add(20 * time.Second), Policy: house})
			<-gone.Done()
		case <-gone.Done():
		}
	}))
	defer server.Close()

	dir := filepath.Join(t.TempDir(), "state")
	state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old", Ceiling: policy.Policy{
		Residents: []policy.Resident{{ID: "mira", Volumes: disk}}}}
	if err := Save(dir, state); err != nil {
		t.Fatal(err)
	}
	c := New(handlerFunc(func(context.Context, Request, policy.Policy) ([]byte, string, error) {
		t.Error("an operation started after the owner's no")
		return []byte("{}"), "json", nil
	}))
	tlsClient(c, server)
	c.Save = func(s State) error { return Save(dir, s) }
	// connect serves one connection the way the service loop does, makes the
	// change once it has reported, and waits for the connection to end.
	connect := func(wantReported bool, change func(State)) {
		t.Helper()
		state, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		connected := state.LaterResidents
		c.BeforeDelivery = func() error {
			if current, err := Load(dir); err != nil || current.LaterResidents != connected {
				return ErrPaused
			}
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() { defer close(done); _ = c.RunOnce(ctx, &state) }()
		select {
		case got := <-reports:
			if got != wantReported {
				t.Errorf("later resident reported = %v, want %v", got, wantReported)
			}
		case <-ctx.Done():
			t.Fatal("no report")
		}
		change(state)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("the connection outlived the change")
		}
	}
	set := func(s State, allow bool) {
		if err := SetLaterResidents(dir, s, allow); err != nil {
			t.Error(err)
		}
	}
	connect(false, func(s State) { set(s, true) })
	connect(true, func(s State) { set(s, false); close(sendRequest) })
}
