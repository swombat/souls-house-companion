package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/coder/websocket"
)

// ResidentBrowser is the app name a local scope lists to let a resident use
// the companion's own browser: a separate Google Chrome instance with its own
// profile under the companion's state directory. It never holds the owner's
// cookies or windows, and its tabs are loaded over the DevTools protocol with
// background targets, so nothing is brought to the front and no keystroke is
// sent. Measured on the owner's Mac (10 Nov): Launch Services `open -g -n`
// and DevTools navigation kept the frontmost app unchanged, where opening a
// URL in the owner's Chrome brought Chrome forward every time. Starting the
// browser with a window also brought it forward, so it starts with none.
const ResidentBrowser = "souls.house browser"

const (
	BrowserDir               = "browser"
	ReasonBrowserUnavailable = "browser_unavailable"
	browserStartTimeout      = 20 * time.Second
	activePortFile           = "DevToolsActivePort"
)

var browserPathPattern = regexp.MustCompile(`^/devtools/browser/[A-Za-z0-9-]{1,64}$`)

func dialBrowser(ctx context.Context, profile string) (*websocket.Conn, error) {
	endpoint, err := browserEndpoint(profile)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(dctx, endpoint, nil)
	if err != nil {
		return nil, err
	}
	// An accessibility tree of a long page runs to megabytes.
	conn.SetReadLimit(32 << 20)
	return conn, nil
}

// connectBrowser returns a DevTools connection to the resident browser,
// starting it first if it is not running (or its endpoint is stale).
func (s *Supervisor) connectBrowser(ctx context.Context) (*websocket.Conn, error) {
	profile := filepath.Join(s.StateDir, BrowserDir)
	if err := os.MkdirAll(profile, 0700); err != nil {
		return nil, err
	}
	if err := privateDir(profile); err != nil {
		return nil, err
	}
	if conn, err := dialBrowser(ctx, profile); err == nil {
		return conn, nil
	}
	// Not running, or a stale file from a browser that has gone: never
	// trust the old endpoint once a new browser is starting.
	_ = os.Remove(filepath.Join(profile, activePortFile))
	if err := s.launchBrowser(ctx, profile); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(browserStartTimeout)
	for {
		conn, err := dialBrowser(ctx, profile)
		if err == nil {
			return conn, nil
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

type cdp struct {
	conn *websocket.Conn
	next int
}

type cdpError struct {
	Message string `json:"message"`
}

// call sends one DevTools command and waits for its reply, skipping events.
func (c *cdp) call(ctx context.Context, session, method string, params any, out any) error {
	c.next++
	msg := map[string]any{"id": c.next, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if err := c.conn.Write(ctx, websocket.MessageText, data); err != nil {
		return err
	}
	for {
		_, reply, err := c.conn.Read(ctx)
		if err != nil {
			return err
		}
		var r struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *cdpError       `json:"error"`
		}
		if json.Unmarshal(reply, &r) != nil || r.ID != c.next {
			continue
		}
		if r.Error != nil {
			return errors.New(method + ": " + r.Error.Message)
		}
		if out != nil {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	}
}
