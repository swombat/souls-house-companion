package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/swombat/souls-house-companion/internal/client"
	"github.com/swombat/souls-house-companion/internal/policy"
)

// Chris has no commands here and the house grants them. Leaving him out of the
// file would bring him back as a later resident with Claude's, so the apply is
// refused and changes nothing; listing him with nothing refuses him.
func TestPolicyApplyKeepsEveryListedResident(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "state")
	before := pairedCeiling()
	before.Residents[0].Execute = true
	if err := client.Save(dir, client.State{DeviceID: "dev1", Credential: "shcd_fixture", Ceiling: before}); err != nil {
		t.Fatal(err)
	}
	apply := func(p policy.Policy) (policy.Policy, error) {
		t.Helper()
		file := filepath.Join(home, "policy.json")
		data, _ := json.Marshal(p)
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		applyErr := run([]string{"policy", "apply", "--policy", file, "--state-dir", dir})
		state, err := client.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		return state.Ceiling, applyErr
	}

	got, err := apply(policy.Policy{Residents: before.Residents[:1]})
	if err == nil || !strings.Contains(err.Error(), "leaves out chris") {
		t.Fatalf("a file without Chris: %v", err)
	}
	if !reflect.DeepEqual(got, before) {
		t.Fatalf("the refused file changed the policy: %+v", got)
	}

	refused := policy.Policy{Residents: []policy.Resident{before.Residents[0], {ID: "chris", Volumes: []policy.Grant{}}}}
	got, err = apply(refused)
	if err != nil {
		t.Fatal(err)
	}
	house := policy.Policy{Residents: []policy.Resident{{ID: "chris", Volumes: []policy.Grant{}, Execute: true}}}
	if policy.AllowsExecute(policy.WithLaterResidents(got, house), house, "chris") {
		t.Fatal("listed with nothing, Chris can still run commands")
	}
}
