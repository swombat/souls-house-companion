package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/swombat/souls-house-companion/internal/browser"
	"github.com/swombat/souls-house-companion/internal/client"
	"github.com/swombat/souls-house-companion/internal/policy"
)

func TestBrowserAuthorizationAndErrorCodes(t *testing.T) {
	dir := t.TempDir()
	bridge := &browser.Bridge{StateDir: dir}
	h := &Handler{Browser: bridge}

	granted := policy.Policy{Residents: []policy.Resident{{ID: "mira", Browser: true}}}
	req := client.Request{
		ID:            "op_1",
		ResidentID:    "mira",
		ResidentName:  "Mira",
		Operation:     "browser",
		Arguments:     []byte(`{"command":"tabs","input_size":18}`),
		Policy:        granted,
		InputRequired: true,
		Input:         []byte(`{"command":"tabs"}`),
	}

	// Local switch off -> denied.
	if err := h.AuthorizeInput(req, policy.Policy{}); err == nil || h.ErrorCode(err) != "denied" {
		t.Fatalf("expected denied when switch off, got %v (%q)", err, h.ErrorCode(err))
	}

	// Turn local switch on -> authorized.
	if _, err := browser.SetEnabled(dir, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.AuthorizeInput(req, policy.Policy{}); err != nil {
		t.Fatalf("expected authorized when switch on + grant present, got %v", err)
	}

	// Ungranted resident -> denied.
	ungrantedReq := req
	ungrantedReq.ResidentID = "lume"
	if err := h.AuthorizeInput(ungrantedReq, policy.Policy{}); err == nil || h.ErrorCode(err) != "denied" {
		t.Fatalf("expected denied for ungranted resident, got %v", err)
	}

	// Invalid payload -> invalid error code.
	badReq := req
	badReq.Input = []byte(`{"command":"bogus"}`)
	if _, _, err := h.Handle(context.Background(), badReq, policy.Policy{}); err == nil || h.ErrorCode(err) != "invalid" {
		t.Fatalf("expected invalid error code, got %v (%q)", err, h.ErrorCode(err))
	}

	// Valid payload when Chrome isn't connected -> structured JSON with err == nil.
	data, format, err := h.Handle(context.Background(), req, policy.Policy{})
	if err != nil || format != "json" || !bytes.Contains(data, []byte("chrome_not_connected")) {
		t.Fatalf("expected chrome_not_connected JSON, got err=%v format=%s data=%s", err, format, data)
	}
}
