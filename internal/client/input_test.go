package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestInputOneShotBoundedAndCredentialScoped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		status int
		wantOK bool
	}{
		{"exact", "abc", 200, true},
		{"short", "ab", 200, false},
		{"long", "abcd", 200, false},
		{"gone", "abc", 410, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" || r.URL.Path != "/api/v1/companion/operations/op/input" ||
					r.Header.Get("Authorization") != "Bearer shcd_fixture" ||
					r.Header.Get("X-Companion-Epoch") != "epoch" || r.Header.Get("X-Companion-Revision") != "3" {
					t.Error("input authority envelope mismatch")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			c := New(nil)
			c.HTTP = server.Client()
			state := State{URL: server.URL, Credential: "shcd_fixture"}
			r := Request{ID: "op", Operation: "write", Epoch: "epoch", Revision: 3, Arguments: json.RawMessage(`{"input_size":3}`)}
			data, err := c.input(context.Background(), state, r)
			if (err == nil) != tc.wantOK || (tc.wantOK && string(data) != "abc") || calls.Load() != 1 {
				t.Fatalf("input result mismatch: ok=%v calls=%d", err == nil, calls.Load())
			}
		})
	}
}

func TestInputPauseAndMalformedMetadataNeverFetch(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()
	c := New(nil)
	c.HTTP = server.Client()
	state := State{URL: server.URL}
	for _, raw := range []string{`{}`, `{"input_size":-1}`, `{"input_size":8388609}`, `{"input_size":1.5}`} {
		if _, err := c.input(context.Background(), state, Request{Operation: "write", Arguments: json.RawMessage(raw)}); err == nil {
			t.Fatal("malformed size allowed")
		}
	}
	c.BeforeDelivery = func() error { return ErrPaused }
	if _, err := c.input(context.Background(), state, Request{Operation: "write", Arguments: json.RawMessage(`{"input_size":0}`)}); err == nil {
		t.Fatal("local pause allowed input")
	}
	if calls.Load() != 0 {
		t.Fatal("refused operation fetched input")
	}
}

func TestExecuteDeadlineDoesNotWidenFileDeadline(t *testing.T) {
	now := time.Now()
	if d, ok := localDeadline(Request{Operation: "execute", Deadline: now.Add(300 * time.Second)}, now); !ok || !d.Equal(now.Add(300*time.Second)) {
		t.Fatal("execute deadline within bound changed")
	}
	if _, ok := localDeadline(Request{Operation: "write", Deadline: now.Add(300 * time.Second)}, now); ok {
		t.Fatal("execute-length deadline accepted for a file operation")
	}
	if _, ok := localDeadline(Request{Operation: "execute", Deadline: now.Add(301*time.Second + deadlineSkew + time.Second)}, now); ok {
		t.Fatal("execute deadline beyond bound and skew accepted")
	}
}

// The house stamps deadlines with its own clock. A device whose clock trails
// it by a little sees a 30s read as 31.1s away; that must run, but only for
// the operation's own maximum. Run 2 on Windows (jXDqyj, 2 Dec 2026) refused
// every read 1.1s behind.
func TestReadOnlyDeadlinesTolerateClockSkewWithoutWideningWork(t *testing.T) {
	now := time.Now()
	for _, operation := range []string{"drives", "read", "stat", "list", "search"} {
		d, ok := localDeadline(Request{Operation: operation, Deadline: now.Add(31100 * time.Millisecond)}, now)
		if !ok {
			t.Fatalf("%s: 30s deadline from a house 1.1s ahead refused", operation)
		}
		if !d.Equal(now.Add(31 * time.Second)) {
			t.Fatalf("%s: skewed deadline worked to %v, want the 31s maximum", operation, d.Sub(now))
		}
		if _, ok := localDeadline(Request{Operation: operation, Deadline: now.Add(31*time.Second + deadlineSkew)}, now); !ok {
			t.Fatalf("%s: deadline at the edge of the skew allowance refused", operation)
		}
		if _, ok := localDeadline(Request{Operation: operation, Deadline: now.Add(31*time.Second + deadlineSkew + time.Millisecond)}, now); ok {
			t.Fatalf("%s: deadline past the skew allowance accepted", operation)
		}
	}
	for _, past := range []time.Duration{0, -time.Second} {
		if _, ok := localDeadline(Request{Operation: "read", Deadline: now.Add(past)}, now); ok {
			t.Fatalf("deadline %v from now accepted", past)
		}
	}
}

// A behind clock can make a delayed request look live after the house has
// given up on it. For an operation that changes this device, that is a change
// the house never sees confirmed, so mutations get no allowance.
func TestMutatingOperationsGetNoSkewAllowance(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		operation string
		maximum   time.Duration
	}{{"write", 31 * time.Second}, {"mkdir", 31 * time.Second}, {"rename", 31 * time.Second}, {"move", 31 * time.Second},
		{"copy", 31 * time.Second}, {"trash", 31 * time.Second}, {"desktop", 121 * time.Second}, {"browser", 121 * time.Second}, {"execute", 301 * time.Second}} {
		if _, ok := localDeadline(Request{Operation: tc.operation, Deadline: now.Add(tc.maximum)}, now); !ok {
			t.Fatalf("%s: deadline at its maximum refused", tc.operation)
		}
		if _, ok := localDeadline(Request{Operation: tc.operation, Deadline: now.Add(tc.maximum + time.Millisecond)}, now); ok {
			t.Fatalf("%s: deadline past its maximum accepted", tc.operation)
		}
	}
}
