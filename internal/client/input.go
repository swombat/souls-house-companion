package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// deadlineSkew is how far this device's clock may trail the house's before a
// request's deadline reads as out of range. The house stamps deadlines with
// its own clock; a Windows PC between time syncs, or a VM, can be seconds or
// more behind. Run 2 (jXDqyj, 2 Dec 2026) saw a guest 1.1s behind refuse
// every 30s read.
const deadlineSkew = 60 * time.Second

// localDeadline is the deadline this device works to for r. It is never later
// than the operation's own maximum from now, so the skew allowance widens what
// is accepted, not how long a worker can be held. ok is false when the
// deadline has already passed here or lies beyond maximum+deadlineSkew; the
// caller then fails that one operation, not the connection.
func localDeadline(r Request, now time.Time) (deadline time.Time, ok bool) {
	maximum := 31 * time.Second
	switch r.Operation {
	case "execute":
		maximum = 301 * time.Second
	case "desktop":
		maximum = 121 * time.Second
	}
	remaining := r.Deadline.Sub(now)
	if remaining <= 0 || remaining > maximum+deadlineSkew {
		return time.Time{}, false
	}
	return now.Add(min(remaining, maximum)), true
}

// Input downloads are consumed once. An ambiguous failure is never retried.
func (c *Client) input(ctx context.Context, state State, r Request) ([]byte, error) {
	if validateURL(state.URL) != nil || (r.Operation != "write" && r.Operation != "execute" && r.Operation != "desktop") {
		return nil, ErrAuthority
	}
	var args struct {
		Size *int `json:"input_size"`
	}
	if json.Unmarshal(r.Arguments, &args) != nil || args.Size == nil || *args.Size < 0 || *args.Size > 8<<20 {
		return nil, ErrTransport
	}
	if c.BeforeDelivery != nil && c.BeforeDelivery() != nil {
		return nil, ErrAuthority
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(state.URL, "/")+"/api/v1/companion/operations/"+url.PathEscape(r.ID)+"/input", nil)
	if err != nil {
		return nil, ErrTransport
	}
	req.Header.Set("Authorization", "Bearer "+state.Credential)
	req.Header.Set("X-Companion-Epoch", r.Epoch)
	req.Header.Set("X-Companion-Revision", strconv.Itoa(r.Revision))
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, ErrTransport
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, ErrTransport
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(*args.Size)+1))
	if err != nil || len(data) != *args.Size || ctx.Err() != nil {
		return nil, ErrTransport
	}
	if c.BeforeDelivery != nil && c.BeforeDelivery() != nil {
		return nil, ErrAuthority
	}
	return data, nil
}
