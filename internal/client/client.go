package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/swombat/souls-house-companion/internal/policy"
)

const maxJSON = 128 << 10

// No remote error text, headers or credential-bearing state reaches logs.
var ErrTransport = errors.New("companion transport refused")
var ErrPaused = errors.New("companion paused")
var ErrAuthority = errors.New("companion authority refused")

// ErrReconnect is the house closing this connection and asking for a new one,
// as it does after an owner changes a resident's permissions. The owner is
// usually watching the Computers page, so the companion comes back promptly.
// It is still a transport exit: every drain and shutdown rule for one applies.
var ErrReconnect = fmt.Errorf("%w: house asked for a new connection", ErrTransport)

// ErrExecuteShutdown means an execute or desktop worker exceeded the shutdown grace.
// Returning from RunOnce is not proof that its transient unit is quiescent.
var ErrExecuteShutdown = errors.New("companion execute shutdown incomplete")

// The runner allows 10s for independent cleanup and up to 3s to reap its
// launcher afterward. Leave headroom without extending the grace per worker.
const executeShutdownGrace = 15 * time.Second

type Request struct {
	Type          string          `json:"type"`
	ID            string          `json:"request_id"`
	DeviceID      string          `json:"device_id"`
	ResidentID    string          `json:"resident_id"`
	ResidentName  string          `json:"resident_name,omitempty"`
	Revision      int             `json:"grant_revision"`
	Epoch         string          `json:"connection_epoch"`
	Deadline      time.Time       `json:"deadline"`
	Operation     string          `json:"operation"`
	Arguments     json.RawMessage `json:"arguments"`
	Policy        policy.Policy   `json:"policy"`
	Paused        bool            `json:"paused"`
	InputRequired bool            `json:"input_required"`
	Input         []byte          `json:"-"`
}

type Handler interface {
	Handle(context.Context, Request, policy.Policy) ([]byte, string, error)
}

// InputHandler checks both independent grants before secret input is fetched.
type InputHandler interface {
	AuthorizeInput(Request, policy.Policy) error
}

type Client struct {
	HTTP    *http.Client
	Handler Handler
	// Save is invoked before and after rotation, never just in memory.
	Save func(State) error
	// BeforeDelivery checks local pause/mount/policy again before and after
	// I/O, and several times a second while connected.
	BeforeDelivery func() error
	// OnReady is called once per connection after the house's ready frame is
	// validated and the ceiling report has been written.
	OnReady func()
	// MarkBusy, if set, is called as each operation starts; what it returns is
	// called once the operation's result has been sent.
	MarkBusy func() func()
	// IdleLimit is how long a connection may go without any frame before it
	// is treated as dead. Action Cable pings every 3 seconds, so silence
	// means a half-open socket (typically after the Mac slept), and without
	// this the companion waited minutes for TCP to notice while the house
	// sent operations into the dead socket. Zero means DefaultIdleLimit.
	IdleLimit   time.Duration
	workerOnce  sync.Once
	workerSlots chan struct{}
}

// DefaultIdleLimit is five missed Action Cable pings.
const DefaultIdleLimit = 15 * time.Second

func New(handler Handler) *Client {
	return &Client{Handler: handler, HTTP: &http.Client{
		Timeout:       35 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrTransport },
	}}
}

func validateURL(base string) error {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("an HTTPS origin without path or credentials is required")
	}
	return nil
}

func newID() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("system randomness unavailable")
	}
	return hex.EncodeToString(b[:])
}

func (c *Client) json(ctx context.Context, base, path, credential string, input, output any) error {
	if err := validateURL(base); err != nil {
		return err
	}
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(base, "/")+path, bytes.NewReader(body))
	if err != nil {
		return ErrTransport
	}
	req.Header.Set("Content-Type", "application/json")
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return ErrTransport
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if res.StatusCode == http.StatusLocked {
			return ErrPaused
		}
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			return ErrAuthority
		}
		return fmt.Errorf("%w (HTTP %d)", ErrTransport, res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxJSON+1))
	if err != nil || len(data) > maxJSON {
		return ErrTransport
	}
	if err := json.Unmarshal(data, output); err != nil {
		return ErrTransport
	}
	return nil
}

func (c *Client) Enroll(ctx context.Context, base, requestID, token string, ceiling policy.Policy) (State, error) {
	state := State{URL: base, Ceiling: ceiling}
	if err := ceiling.Validate(); err != nil {
		return state, err
	}
	var result struct {
		DeviceID   string `json:"device_id"`
		Credential string `json:"device_credential"`
	}
	err := c.json(ctx, base, "/api/v1/companion/enroll", "", map[string]string{
		"enrollment_token": token, "device_request_id": requestID,
	}, &result)
	if err != nil {
		return state, err
	}
	if result.DeviceID == "" || !strings.HasPrefix(result.Credential, "shcd_") {
		return state, ErrTransport
	}
	state.DeviceID, state.Credential = result.DeviceID, result.Credential
	return state, nil
}

type session struct {
	DeviceID   string        `json:"device_id"`
	Credential string        `json:"device_credential"`
	Ticket     string        `json:"cable_ticket"`
	Policy     policy.Policy `json:"policy"`
	Revision   int           `json:"revision"`
}

// RunOnce opens one connection. Its owner may reconnect, but requests and
// results are never replayed. Cancellation suppresses delivery before Close.
// Before returning it gives execute workers a bounded grace for independent
// cleanup. Filesystem workers may remain abandoned in the client's slot pool.
func (c *Client) RunOnce(ctx context.Context, state *State) error {
	return c.runOnce(ctx, state, executeShutdownGrace)
}

func (c *Client) runOnce(ctx context.Context, state *State, shutdownGrace time.Duration) (runErr error) {
	if state.Uninstalled {
		return ErrAuthority
	}
	if state.Paused || state.RevokePending {
		return errors.New("locally paused")
	}
	if c.Save == nil || c.Handler == nil {
		return errors.New("durable state and handler required")
	}
	if state.PendingSession == "" {
		state.PendingSession = newID()
		if err := c.Save(*state); err != nil {
			return err
		}
	}
	var s session
	if err := c.json(ctx, state.URL, "/api/v1/companion/session", state.Credential,
		map[string]string{"request_id": state.PendingSession}, &s); err != nil {
		return err
	}
	if s.DeviceID != state.DeviceID || s.Ticket == "" || !strings.HasPrefix(s.Credential, "shcd_") || s.Policy.Validate() != nil {
		return ErrTransport
	}
	state.Credential = s.Credential
	// Once the new credential is durable, recovery of the previous response is
	// unnecessary. A new exchange may wait for the server's recovery window,
	// but must not endlessly replay an already-consumed Cable ticket.
	state.PendingSession = ""
	if err := c.Save(*state); err != nil {
		return err
	}
	u, _ := url.Parse(strings.TrimRight(state.URL, "/") + "/cable")
	u.Scheme = "wss"
	dialClient := *c.HTTP
	dialClient.Timeout = 0 // A connected socket is not a 35-second HTTP request.
	dialCtx, finishDial := context.WithTimeout(ctx, 30*time.Second)
	conn, _, err := websocket.Dial(dialCtx, u.String(), &websocket.DialOptions{
		HTTPClient: &dialClient, Subprotocols: []string{"actioncable-v1-json", "souls-house.companion." + s.Ticket},
	})
	finishDial()
	if err != nil {
		return ErrTransport
	}
	defer conn.CloseNow()
	conn.SetReadLimit(256 << 10)
	identifier := `{"channel":"CompanionChannel"}`
	frame, _ := json.Marshal(map[string]string{"command": "subscribe", "identifier": identifier})
	if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
		return ErrTransport
	}
	ctx, cancel := context.WithCancel(ctx)
	var executions executeWorkers
	defer func() {
		cancel() // Revoke delivery and start independent runner cleanup first.
		conn.CloseNow()
		if !executions.wait(shutdownGrace) {
			runErr = errors.Join(runErr, ErrExecuteShutdown)
		}
	}()
	// Slots belong to the client, not the connection. An uninterruptible
	// filesystem syscall may outlive cancellation, but reconnect cannot create
	// an unbounded collection of abandoned workers.
	c.workerOnce.Do(func() { c.workerSlots = make(chan struct{}, 4) })
	connectionState := *state
	beforeDelivery := c.BeforeDelivery
	if beforeDelivery != nil {
		go func() {
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if beforeDelivery() != nil {
						cancel()
						return
					}
				}
			}
		}()
	}
	seen := make(map[string]bool)
	refusalSlot := make(chan struct{}, refusalReports)
	var epoch string
	idleLimit := c.IdleLimit
	if idleLimit <= 0 {
		idleLimit = DefaultIdleLimit
	}
	for {
		readCtx, stopRead := context.WithTimeout(ctx, idleLimit)
		_, raw, err := conn.Read(readCtx)
		stopRead()
		if err != nil {
			cancel() // suppress HTTP result before waiting for workers
			return ErrTransport
		}
		var frame struct {
			Type      string          `json:"type"`
			Message   json.RawMessage `json:"message"`
			Reconnect bool            `json:"reconnect"`
		}
		if json.Unmarshal(raw, &frame) != nil {
			return ErrTransport
		}
		switch frame.Type {
		case "welcome", "ping", "confirm_subscription":
			// Action Cable control frames are not application payloads. In
			// particular ping.message is a Unix timestamp, not a Request.
			continue
		case "disconnect":
			if frame.Reconnect {
				return ErrReconnect
			}
			return ErrTransport
		case "reject_subscription":
			return ErrTransport
		case "":
			// Channel transmissions have no top-level type.
		default:
			return ErrTransport
		}
		if len(frame.Message) == 0 {
			continue
		}
		var request Request
		if json.Unmarshal(frame.Message, &request) != nil {
			return ErrTransport
		}
		if request.Type == "ready" {
			if request.DeviceID != state.DeviceID || request.Paused {
				return ErrTransport
			}
			epoch = request.Epoch
			// Tell the house what this Mac's local ceiling allows, so its
			// owner page can offer folder changes. The report names volume
			// keys and access only, is tied to this connection's epoch, and
			// authorises nothing: every request is still checked here.
			// The accepted contract is the one this connection started with;
			// accepting or revoking needs the state lock, so it always happens
			// across a pause and a new connection, which reports again.
			ceiling := policy.WithLaterResidents(connectionState.Ceiling, request.Policy)
			if frame, err := ceilingReportFrame(identifier, epoch, ceiling, request.Policy,
				executeLifecycleReport(connectionState.ExecuteLifecycle, ceiling, request.Policy)); err != nil ||
				conn.Write(ctx, websocket.MessageText, frame) != nil {
				return ErrTransport
			}
			if c.OnReady != nil {
				c.OnReady()
			}
			continue
		}
		if request.Type == "pause" || request.Type == "revoke" {
			cancel()
			return ErrTransport
		}
		if request.Type != "request" || epoch == "" || request.Epoch != epoch || request.DeviceID != state.DeviceID ||
			request.ID == "" || seen[request.ID] || request.Policy.Validate() != nil {
			return ErrTransport
		}
		seen[request.ID] = true
		if len(seen) > 10000 { // bounded connection lifetime / duplicate ledger
			return ErrTransport
		}
		deadline, ok := localDeadline(request, time.Now())
		if !ok {
			// A deadline out of range here is almost always clock skew
			// between this device and the house, not a broken connection.
			// Refuse this operation only; dropping the socket would make
			// every later operation reconnect and fail the same way.
			// The report runs off this loop, so a stalled POST cannot delay
			// reading a pause or revoke. Reports in flight are bounded: past
			// refusalReports, a refusal goes unreported and the house
			// times the operation out itself. Cancelling ctx (pause, revoke,
			// exit) cancels the report.
			select {
			case refusalSlot <- struct{}{}:
				go func(request Request) {
					defer func() { <-refusalSlot }()
					reportCtx, stop := context.WithTimeout(ctx, deadlineRefusalReport)
					defer stop()
					c.result(reportCtx, connectionState, request, nil, "json", errDeadline)
				}(request)
			default:
			}
			continue
		}
		request.Deadline = deadline
		select {
		case c.workerSlots <- struct{}{}:
		default:
			// Capacity exhaustion is terminal for this operation, not the
			// connection. Report synchronously with its existing deadline;
			// never add another worker just to reject excess work.
			opctx, stop := context.WithDeadline(ctx, request.Deadline)
			c.result(opctx, connectionState, request, nil, "json", errUnavailable)
			stop()
			continue
		}
		finishExecute := func() {}
		if request.Operation == "execute" || request.Operation == "desktop" || request.Operation == "browser" {
			// Both own subprocesses. Register before spawning, so cancellation cannot miss a worker
			// that has not yet reached Handle (including input fetches).
			finishExecute = executions.start()
		}
		go func() {
			defer finishExecute()
			defer func() { <-c.workerSlots }()
			if c.MarkBusy != nil {
				defer c.MarkBusy()()
			}
			opctx, stop := context.WithDeadline(ctx, request.Deadline)
			defer stop()
			var handlerErr error
			ceiling := policy.WithLaterResidents(connectionState.Ceiling, request.Policy)
			if request.InputRequired {
				authorizer, ok := c.Handler.(InputHandler)
				if !ok {
					handlerErr = ErrAuthority
				} else {
					handlerErr = authorizer.AuthorizeInput(request, ceiling)
				}
				if handlerErr == nil {
					request.Input, handlerErr = c.input(opctx, connectionState, request)
				}
			}
			// The ticker above notices a local change within a moment; this
			// keeps an operation from starting inside that moment.
			if beforeDelivery != nil && beforeDelivery() != nil {
				cancel()
				return
			}
			var data []byte
			format := "json"
			if handlerErr == nil {
				data, format, handlerErr = c.Handler.Handle(opctx, request, ceiling)
			}
			if opctx.Err() != nil || (beforeDelivery != nil && beforeDelivery() != nil) {
				return
			}
			if len(data) > 8<<20 || (format != "binary" && format != "json") {
				data, format, handlerErr = nil, "json", errors.New("invalid result")
			}
			c.result(opctx, connectionState, request, data, format, handlerErr)
		}()
	}
}

var errUnavailable = errors.New("companion worker capacity unavailable")

// errDeadline refuses one operation whose deadline is already past, or too far
// ahead, by this device's clock. It reports as "clock".
var errDeadline = errors.New("companion operation deadline out of range")

// deadlineRefusalReport bounds the synchronous report of a deadline refusal,
// which has no usable deadline of its own.
const deadlineRefusalReport = 5 * time.Second

// refusalReports bounds deadline-refusal reports in flight on one connection.
const refusalReports = 4

// ErrorClassifier is optionally implemented by a Handler to name why an
// operation was refused. Only the fixed codes in safeErrorCodes ever leave the
// device; anything else, including an empty or unknown answer, is "failed".
type ErrorClassifier interface {
	ErrorCode(error) string
}

var safeErrorCodes = map[string]bool{
	"protected": true, "denied": true, "symlink": true, "not_found": true, "invalid": true,
}

func (c *Client) errorCode(failure error) string {
	if errors.Is(failure, errUnavailable) {
		return "unavailable"
	}
	if errors.Is(failure, errDeadline) {
		// The deadline was out of range on arrival: usually this device's
		// clock disagreeing with the house's (a bare "failed" once hid a clock
		// nine hours off), occasionally a very late delivery.
		return "clock"
	}
	if classifier, ok := c.Handler.(ErrorClassifier); ok {
		if code := classifier.ErrorCode(failure); safeErrorCodes[code] {
			return code
		}
	}
	return "failed"
}

func (c *Client) result(ctx context.Context, state State, r Request, data []byte, format string, failure error) {
	if failure != nil {
		data = nil // Never deliver a partial payload on a failed operation.
	}
	req, err := http.NewRequestWithContext(ctx, "POST",
		strings.TrimRight(state.URL, "/")+"/api/v1/companion/operations/"+url.PathEscape(r.ID)+"/result", bytes.NewReader(data))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+state.Credential)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Companion-Epoch", r.Epoch)
	req.Header.Set("X-Companion-Revision", strconv.Itoa(r.Revision))
	req.Header.Set("X-Companion-Format", format)
	if failure != nil {
		req.Header.Set("X-Companion-Error", c.errorCode(failure))
	}
	res, err := c.HTTP.Do(req)
	if err == nil {
		res.Body.Close()
	}
	// Failed/unknown delivery is never automatically retried.
}
