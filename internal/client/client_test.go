package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/swombat/souls-house-companion/internal/policy"
)

func TestCancellationDoesNotWaitForBlockedWorkersOrGrowThemOnReconnect(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var started atomic.Int32
	var denied atomic.Bool
	unavailable := make(chan struct{}, 4)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/companion/session" {
			json.NewEncoder(w).Encode(map[string]any{"device_id": "device", "device_credential": "shcd_next",
				"cable_ticket": "synthetic-ticket", "revision": 1, "policy": policy.Policy{}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/result") {
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get("X-Companion-Error") != "unavailable" || len(body) != 0 {
				t.Error("saturated worker did not return a safe unavailable result")
			}
			unavailable <- struct{}{}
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
		send := func(req Request) {
			raw, _ := json.Marshal(map[string]any{"message": req})
			_ = ws.Write(r.Context(), websocket.MessageText, raw)
		}
		send(Request{Type: "ready", DeviceID: "device", Epoch: "epoch"})
		for i := range 4 {
			send(Request{Type: "request", ID: fmt.Sprint(i), DeviceID: "device", Epoch: "epoch",
				Deadline: time.Now().Add(20 * time.Second)})
		}
		// Hold the socket open until the client closes it. The client also
		// sends its ceiling report after "ready", so drain rather than
		// treating the first frame as the close.
		for {
			if _, _, err := ws.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	c := New(handlerFunc(func(context.Context, Request, policy.Policy) ([]byte, string, error) {
		started.Add(1)
		<-release // Deliberately models an uninterruptible kernel call.
		return []byte("must not deliver"), "binary", nil
	}))
	tlsClient(c, server)
	c.Save = func(State) error { return nil }
	c.BeforeDelivery = func() error {
		if denied.Load() {
			return errors.New("mount or local pause changed")
		}
		return nil
	}
	state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.RunOnce(ctx, &state) }()
	deadline := time.Now().Add(3 * time.Second)
	for started.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if started.Load() != 4 {
		t.Fatal("fixture did not start four blocked workers")
	}
	denied.Store(true) // Independent watcher must end socket, not await I/O.
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("authority change waited for blocked filesystem workers")
	}
	denied.Store(false)
	go func() { done <- c.RunOnce(ctx, &state) }()
	for range 4 {
		select {
		case <-unavailable:
		case err := <-done:
			t.Fatalf("saturated socket disconnected instead of replying: %v", err)
		case <-ctx.Done():
			t.Fatal("saturated request was not reported")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("saturated socket did not remain open: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if started.Load() != 4 {
		t.Fatal("reconnect grew abandoned worker pool")
	}
	cancel()
	<-done
}

type handlerFunc func(context.Context, Request, policy.Policy) ([]byte, string, error)

func (f handlerFunc) Handle(ctx context.Context, r Request, p policy.Policy) ([]byte, string, error) {
	return f(ctx, r, p)
}

func tlsClient(c *Client, s *httptest.Server) {
	c.HTTP.Transport = s.Client().Transport
}

func TestPrivateStateAndExclusiveLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	state := State{URL: "https://example.invalid", DeviceID: "device", Credential: "synthetic-secret"}
	if err := Save(dir, state); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(dir)
	if err != nil || loaded.Credential != state.Credential {
		t.Fatal("state round trip failed", err)
	}
	f, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if other, err := Lock(dir); err == nil {
		other.Close()
		t.Fatal("second lock accepted")
	}
	if runtime.GOOS == "windows" {
		// Windows enforces directory owner/ACL isolation (covered by TestWindowsPrivateDirectoryOwnerCheck),
		// not POSIX file mode bits.
		return
	}
	if err := os.Chmod(filepath.Join(dir, "state.json"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("public credential accepted")
	}
}

func TestEnrollmentAndURLBoundary(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/companion/enroll" || r.Header.Get("Authorization") != "" {
			t.Error("enrollment used unexpected route/ambient credential")
		}
		var input map[string]string
		json.NewDecoder(r.Body).Decode(&input)
		if input["enrollment_token"] != "synthetic-enrollment" || input["device_request_id"] != "request" {
			t.Error("wrong explicit enrollment authority")
		}
		json.NewEncoder(w).Encode(map[string]string{"device_id": "device", "device_credential": "shcd_synthetic"})
	}))
	defer server.Close()
	c := New(nil)
	tlsClient(c, server)
	state, err := c.Enroll(context.Background(), server.URL, "request", "synthetic-enrollment", policy.Policy{})
	if err != nil || state.DeviceID != "device" {
		t.Fatal("enroll failed", err)
	}
	for _, bad := range []string{"http://example.invalid", "https://user:secret@example.invalid", "https://example.invalid/?token=x", "https://example.invalid/path"} {
		if validateURL(bad) == nil {
			t.Errorf("unsafe URL accepted: %s", bad)
		}
	}
}

func TestRedirectNeverReceivesCredential(t *testing.T) {
	var redirected bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected = true
	}))
	defer target.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	c := New(nil)
	tlsClient(c, source)
	var result any
	if err := c.json(context.Background(), source.URL, "/session", "synthetic-secret", map[string]string{}, &result); err == nil {
		t.Fatal("redirect accepted")
	}
	if redirected {
		t.Fatal("credential-bearing redirect followed")
	}
}

func TestSessionAuthorityFailuresAreTypedWithoutRemoteErrorText(t *testing.T) {
	for status, want := range map[int]error{401: ErrAuthority, 403: ErrAuthority, 423: ErrPaused} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte("synthetic-secret-must-not-reach-logs"))
			}))
			defer server.Close()
			c := New(nil)
			tlsClient(c, server)
			var output any
			err := c.json(context.Background(), server.URL, "/session", "synthetic", map[string]string{}, &output)
			if !errors.Is(err, want) || strings.Contains(err.Error(), "synthetic-secret") {
				t.Fatalf("unsafe/untyped refusal: %v", err)
			}
		})
	}
}

func TestSocketFixtureDeliveryAndSuppression(t *testing.T) {
	for _, suppress := range []bool{false, true} {
		t.Run(map[bool]string{false: "deliver", true: "suppress"}[suppress], func(t *testing.T) {
			var mu sync.Mutex
			var bodies [][]byte
			done := make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/companion/session":
					if r.Header.Get("Authorization") != "Bearer shcd_old" {
						t.Error("session used wrong credential")
					}
					json.NewEncoder(w).Encode(map[string]any{"device_id": "device", "device_credential": "shcd_next",
						"cable_ticket": "synthetic-ticket", "revision": 1, "policy": policy.Policy{}})
				case "/cable":
					ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
					if err != nil {
						t.Error(err)
						return
					}
					defer ws.CloseNow()
					ctx, stop := context.WithTimeout(r.Context(), 3*time.Second)
					defer stop()
					_, raw, err := ws.Read(ctx)
					if err != nil || !strings.Contains(string(raw), "CompanionChannel") {
						t.Error("not a companion subscription")
						return
					}
					write := func(v any) {
						b, _ := json.Marshal(map[string]any{"message": v})
						if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
							t.Error(err)
						}
					}
					for _, control := range []string{
						`{"type":"welcome"}`,
						`{"type":"ping","message":1792150000}`,
						`{"type":"confirm_subscription","identifier":"CompanionChannel"}`,
					} {
						if err := ws.Write(ctx, websocket.MessageText, []byte(control)); err != nil {
							t.Error(err)
						}
					}
					write(Request{Type: "ready", DeviceID: "device", Epoch: "epoch"})
					write(Request{Type: "request", ID: "operation", DeviceID: "device", Epoch: "epoch", Revision: 1,
						Deadline: time.Now().Add(2 * time.Second), Operation: "read", Arguments: json.RawMessage(`{}`)})
					select {
					case <-done:
					case <-ctx.Done():
						if !suppress {
							t.Error("no result delivered")
						}
					}
				case "/api/v1/companion/operations/operation/result":
					if r.Header.Get("Authorization") != "Bearer shcd_next" ||
						r.Header.Get("Content-Type") != "application/octet-stream" ||
						r.Header.Get("X-Companion-Epoch") != "epoch" {
						t.Error("wrong result authority")
					}
					body, _ := io.ReadAll(r.Body)
					mu.Lock()
					bodies = append(bodies, body)
					mu.Unlock()
					w.WriteHeader(http.StatusCreated)
					close(done)
				default:
					t.Error("unexpected route")
				}
			}))
			defer server.Close()
			c := New(handlerFunc(func(context.Context, Request, policy.Policy) ([]byte, string, error) {
				if suppress {
					defer close(done)
				}
				return []byte("fixture bytes"), "binary", nil
			}))
			tlsClient(c, server)
			var saved []State
			c.Save = func(s State) error { saved = append(saved, s); return nil }
			c.BeforeDelivery = func() error {
				if suppress {
					return errors.New("authority changed")
				}
				return nil
			}
			ctx, stop := context.WithTimeout(context.Background(), 4*time.Second)
			defer stop()
			state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old"}
			_ = c.RunOnce(ctx, &state)
			if len(saved) != 2 || saved[0].PendingSession == "" || saved[1].Credential != "shcd_next" || saved[1].PendingSession != "" {
				t.Fatal("credential not durably sequenced")
			}
			mu.Lock()
			defer mu.Unlock()
			if suppress && len(bodies) != 0 {
				t.Fatal("late result leaked")
			}
			if !suppress && (len(bodies) != 1 || string(bodies[0]) != "fixture bytes") {
				t.Fatal("fixture delivery failed")
			}
		})
	}
}

// A socket that stays open but goes silent is dead: after a Mac sleeps, the
// TCP connection can sit half-open for minutes while the house sends work
// into it. Action Cable pings every 3 seconds; missing them must end the
// connection so the run loop reconnects (YEDPGJ, 20 Nov 2026).
func TestSilentSocketIsTreatedAsDeadButPingsKeepItAlive(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pings bool
	}{{"silent", false}, {"pinging", true}} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/companion/session" {
					json.NewEncoder(w).Encode(map[string]any{"device_id": "device", "device_credential": "shcd_next",
						"cable_ticket": "synthetic-ticket", "revision": 1, "policy": policy.Policy{}})
					return
				}
				ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
				if err != nil {
					return
				}
				defer ws.CloseNow()
				_ = ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"welcome"}`))
				go func() {
					for {
						if _, _, err := ws.Read(r.Context()); err != nil {
							return
						}
					}
				}()
				for {
					select {
					case <-r.Context().Done():
						return
					case <-time.After(100 * time.Millisecond):
						if tc.pings {
							if ws.Write(r.Context(), websocket.MessageText, []byte(`{"type":"ping","message":1}`)) != nil {
								return
							}
						}
					}
				}
			}))
			defer server.Close()
			c := New(handlerFunc(func(context.Context, Request, policy.Policy) ([]byte, string, error) {
				return nil, "json", nil
			}))
			tlsClient(c, server)
			c.Save = func(State) error { return nil }
			c.IdleLimit = 400 * time.Millisecond
			state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old"}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- c.RunOnce(ctx, &state) }()
			select {
			case err := <-done:
				if tc.pings {
					t.Fatalf("a pinging connection was dropped: %v", err)
				}
				if !errors.Is(err, ErrTransport) {
					t.Fatalf("silent socket ended with %v, want ErrTransport", err)
				}
			case <-time.After(1500 * time.Millisecond):
				if !tc.pings {
					t.Fatal("a silent socket was still held after nearly four idle limits")
				}
			}
		})
	}
}

// A deadline out of range by this device's clock fails that operation and
// leaves the connection up. Before, it returned ErrTransport, so a device a
// second behind the house dropped and redialled on every operation.
func TestOutOfRangeDeadlineFailsOneOperationNotTheConnection(t *testing.T) {
	type outcome struct{ errorCode, body string }
	var mu sync.Mutex
	results := map[string]outcome{}
	allDone := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/companion/session":
			json.NewEncoder(w).Encode(map[string]any{"device_id": "device", "device_credential": "shcd_next",
				"cable_ticket": "synthetic-ticket", "revision": 1, "policy": policy.Policy{}})
		case r.URL.Path == "/cable":
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
			if err != nil {
				t.Error(err)
				return
			}
			defer ws.CloseNow()
			ctx, stop := context.WithTimeout(r.Context(), 3*time.Second)
			defer stop()
			if _, _, err := ws.Read(ctx); err != nil {
				t.Error(err)
				return
			}
			write := func(v any) {
				b, _ := json.Marshal(map[string]any{"message": v})
				if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
					t.Error(err)
				}
			}
			now := time.Now()
			write(Request{Type: "ready", DeviceID: "device", Epoch: "epoch"})
			// Production values: the house sends 30s, and this device is
			// 1.1s behind it. The valid read goes last, so it proves the
			// refusals before it left the socket up.
			for _, op := range []struct {
				id, operation string
				deadline      time.Time
			}{
				{"past", "read", now.Add(-time.Second)},
				{"far", "read", now.Add(31*time.Second + deadlineSkew + time.Minute)},
				{"mutation", "rename", now.Add(30*time.Second + 1100*time.Millisecond)},
				{"behind", "read", now.Add(30*time.Second + 1100*time.Millisecond)},
			} {
				write(Request{Type: "request", ID: op.id, DeviceID: "device", Epoch: "epoch", Revision: 1,
					Deadline: op.deadline, Operation: op.operation, Arguments: json.RawMessage(`{}`)})
			}
			select {
			case <-allDone:
			case <-ctx.Done():
				t.Error("not every operation reported on the one connection")
			}
		case strings.HasPrefix(r.URL.Path, "/api/v1/companion/operations/") && strings.HasSuffix(r.URL.Path, "/result"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/companion/operations/"), "/result")
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			results[id] = outcome{r.Header.Get("X-Companion-Error"), string(body)}
			if len(results) == 4 {
				close(allDone)
			}
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	var handled sync.Map
	c := New(handlerFunc(func(ctx context.Context, r Request, _ policy.Policy) ([]byte, string, error) {
		handled.Store(r.ID, true)
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > 31*time.Second {
			t.Errorf("%s worked to %v, beyond the read maximum", r.ID, time.Until(d))
		}
		return []byte("fixture bytes"), "binary", nil
	}))
	tlsClient(c, server)
	c.Save = func(State) error { return nil }
	ctx, stop := context.WithTimeout(context.Background(), 4*time.Second)
	defer stop()
	state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old"}
	_ = c.RunOnce(ctx, &state)
	mu.Lock()
	defer mu.Unlock()
	for _, id := range []string{"past", "far", "mutation"} {
		if got := results[id]; got.errorCode != "failed" || got.body != "" {
			t.Fatalf("%s: got %+v, want an empty failed result", id, got)
		}
		if _, ran := handled.Load(id); ran {
			t.Fatalf("%s: out-of-range operation reached the handler", id)
		}
	}
	if got := results["behind"]; got.errorCode != "" || got.body != "fixture bytes" {
		t.Fatalf("skewed operation: got %+v, want delivered bytes", got)
	}
}

// A refusal report whose POST stalls must not hold up the read loop: a pause
// or revoke frame behind it has to end the connection at once, and the stalled
// report must be cancelled with it.
func TestStalledRefusalReportDoesNotDelayPause(t *testing.T) {
	reportCancelled := make(chan struct{})
	reportReached := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/companion/session":
			json.NewEncoder(w).Encode(map[string]any{"device_id": "device", "device_credential": "shcd_next",
				"cable_ticket": "synthetic-ticket", "revision": 1, "policy": policy.Policy{}})
		case r.URL.Path == "/cable":
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
			if err != nil {
				t.Error(err)
				return
			}
			defer ws.CloseNow()
			ctx, stop := context.WithTimeout(r.Context(), 3*time.Second)
			defer stop()
			if _, _, err := ws.Read(ctx); err != nil {
				t.Error(err)
				return
			}
			write := func(v any) {
				b, _ := json.Marshal(map[string]any{"message": v})
				ws.Write(ctx, websocket.MessageText, b)
			}
			write(Request{Type: "ready", DeviceID: "device", Epoch: "epoch"})
			write(Request{Type: "request", ID: "past", DeviceID: "device", Epoch: "epoch", Revision: 1,
				Deadline: time.Now().Add(-time.Second), Operation: "read", Arguments: json.RawMessage(`{}`)})
			select { // send the pause only once the refusal report is stalled
			case <-reportReached:
			case <-ctx.Done():
				t.Error("refusal report never reached the server")
				return
			}
			write(Request{Type: "pause", DeviceID: "device", Epoch: "epoch"})
			<-ctx.Done()
		case r.URL.Path == "/api/v1/companion/operations/past/result":
			close(reportReached)
			<-r.Context().Done() // stall until the client gives up
			close(reportCancelled)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	c := New(handlerFunc(func(context.Context, Request, policy.Policy) ([]byte, string, error) {
		t.Error("refused operation reached the handler")
		return nil, "json", nil
	}))
	tlsClient(c, server)
	c.Save = func(State) error { return nil }
	ctx, stop := context.WithTimeout(context.Background(), 4*time.Second)
	defer stop()
	state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old"}
	started := time.Now()
	if err := c.RunOnce(ctx, &state); !errors.Is(err, ErrTransport) {
		t.Fatalf("pause ended the connection with %v, want ErrTransport", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("pause took %v to end the connection behind a stalled refusal report", elapsed)
	}
	select {
	case <-reportCancelled:
	case <-time.After(time.Second):
		t.Fatal("stalled refusal report outlived the connection")
	}
}

func TestOnReadyFiresOnlyAfterValidReadyFrame(t *testing.T) {
	var mode atomic.Int32
	readyEntered := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := mode.Load()
		switch {
		case r.URL.Path == "/api/v1/companion/session":
			if m == 0 {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"device_id": "device", "device_credential": "shcd_next",
				"cable_ticket": "synthetic-ticket", "revision": 1, "policy": policy.Policy{}})
		case r.URL.Path == "/cable":
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"actioncable-v1-json"}})
			if err != nil {
				return
			}
			defer ws.CloseNow()
			ctx, stop := context.WithTimeout(r.Context(), 2*time.Second)
			defer stop()
			if _, _, err := ws.Read(ctx); err != nil {
				return
			}
			write := func(v any) {
				b, _ := json.Marshal(map[string]any{"message": v})
				_ = ws.Write(ctx, websocket.MessageText, b)
			}
			if m == 1 {
				write(Request{Type: "ready", DeviceID: "device", Epoch: "epoch", Paused: true})
				return
			}
			write(Request{Type: "ready", DeviceID: "device", Epoch: "epoch"})
			if _, _, err := ws.Read(ctx); err != nil { // wait for ceiling report
				return
			}
			<-readyEntered
			write(Request{Type: "pause", DeviceID: "device", Epoch: "epoch"})
		}
	}))
	defer server.Close()

	var readyCalls atomic.Int32
	c := New(handlerFunc(func(context.Context, Request, policy.Policy) ([]byte, string, error) {
		return nil, "json", nil
	}))
	tlsClient(c, server)
	c.Save = func(State) error { return nil }
	c.OnReady = func() {
		if readyCalls.Add(1) == 1 {
			close(readyEntered)
		}
	}

	state := State{URL: server.URL, DeviceID: "device", Credential: "shcd_old"}
	ctx, stop := context.WithTimeout(context.Background(), 4*time.Second)
	defer stop()

	mode.Store(0)
	if err := c.RunOnce(ctx, &state); err == nil {
		t.Fatal("expected session failure")
	}
	if got := readyCalls.Load(); got != 0 {
		t.Fatalf("OnReady called %d times on failed session, want 0", got)
	}

	mode.Store(1)
	if err := c.RunOnce(ctx, &state); err == nil {
		t.Fatal("expected paused ready failure")
	}
	if got := readyCalls.Load(); got != 0 {
		t.Fatalf("OnReady called %d times on paused ready, want 0", got)
	}

	mode.Store(2)
	_ = c.RunOnce(ctx, &state)
	if got := readyCalls.Load(); got != 1 {
		t.Fatalf("OnReady called %d times on valid ready, want 1", got)
	}
}
