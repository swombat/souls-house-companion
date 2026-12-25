package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/swombat/souls-house-companion/internal/policy"
)

// A resident added in the house after pairing is reported and served with what
// the paired residents share, with nothing to turn on here. The saved ceiling
// is never touched.
func TestLaterResidentIsIncluded(t *testing.T) {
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
	state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old", Ceiling: policy.Policy{
		Residents: []policy.Resident{{ID: "mira", Execute: true, Volumes: disk}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = c.RunOnce(ctx, &state) }()

	select {
	case report := <-reports:
		if !strings.Contains(report, `{\"id\":\"reed\",\"execute\":true,\"volumes\":[{\"volume\":\"disk\",\"access\":\"write\"}]}`) {
			t.Errorf("later resident not reported: %s", report)
		}
	case <-ctx.Done():
		t.Fatal("no report")
	}
	select {
	case ceiling := <-served:
		if !policy.AllowsExecute(ceiling, house, "reed") {
			t.Error("the handler's ceiling refuses the later resident")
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
