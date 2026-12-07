package client

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// Revoke uses only the device credential and confers no resident authority.
// The endpoint is idempotent for the same current credential after revocation.
func (c *Client) Revoke(ctx context.Context, state State) error {
	if validateURL(state.URL) != nil {
		return ErrTransport
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(state.URL, "/")+"/api/v1/companion/revoke", nil)
	if err != nil {
		return ErrTransport
	}
	req.Header.Set("Authorization", "Bearer "+state.Credential)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return ErrTransport
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			return ErrAuthority
		}
		return fmt.Errorf("%w (HTTP %d)", ErrTransport, res.StatusCode)
	}
	return nil
}

// RecoverSession replays a previously persisted PendingSession request_id
// against /api/v1/companion/session to recover a rotated credential whose
// response was lost (for example when Disconnect cancelled an in-flight
// session refresh). It never opens a WebSocket or operation channel.
func (c *Client) RecoverSession(ctx context.Context, state *State) error {
	if state.PendingSession == "" {
		return ErrAuthority
	}
	var s session
	if err := c.json(ctx, state.URL, "/api/v1/companion/session", state.Credential,
		map[string]string{"request_id": state.PendingSession}, &s); err != nil {
		return err
	}
	if s.DeviceID != state.DeviceID || !strings.HasPrefix(s.Credential, "shcd_") {
		return ErrTransport
	}
	state.Credential = s.Credential
	state.PendingSession = ""
	return nil
}
