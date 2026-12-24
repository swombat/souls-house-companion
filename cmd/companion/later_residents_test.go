package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/swombat/souls-house-companion/internal/client"
	"github.com/swombat/souls-house-companion/internal/policy"
)

// The owner's yes to later residents is its own choice at this computer: no
// other command turns it on, and `policy apply` always withdraws it.
func TestLaterResidentsIsItsOwnChoice(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "state")
	if err := client.Save(dir, client.State{DeviceID: "dev1", Credential: "shcd_fixture", Ceiling: pairedCeiling()}); err != nil {
		t.Fatal(err)
	}
	allowed := func() bool {
		t.Helper()
		state, err := client.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return state.LaterResidents
	}
	if allowed() {
		t.Fatal("an existing pairing took on later residents by itself")
	}
	deps := commandsDeps{out: &bytes.Buffer{}, now: time.Now,
		unitRunning: func(context.Context) (bool, error) { return false, nil }}
	if err := commandsCommand(context.Background(), home, []string{"on", "--state-dir", dir}, deps); err != nil {
		t.Fatal(err)
	}
	if allowed() {
		t.Fatal("turning commands on also opened folders to later residents")
	}

	set := func(value string) {
		t.Helper()
		if err := laterResidentsCommand(home, []string{value, "--state-dir", dir}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	set("on")
	if !allowed() {
		t.Fatal("later-residents on did nothing")
	}
	set("off")
	if allowed() {
		t.Fatal("later-residents off did nothing")
	}

	// Even an unchanged list, applied by hand, means exactly what it lists.
	set("on")
	file := filepath.Join(home, "policy.json")
	data, _ := json.Marshal(policy.Policy{Residents: pairedCeiling().Residents})
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"policy", "apply", "--policy", file, "--state-dir", dir}); err != nil {
		t.Fatal(err)
	}
	if allowed() {
		t.Fatal("policy apply kept later residents on")
	}
}
