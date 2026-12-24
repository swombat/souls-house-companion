package client

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/swombat/souls-house-companion/internal/policy"
)

// LaterResidentsFile holds the owner's yes, given at this computer, to
// residents added in the house after pairing getting what every resident in
// the ceiling has. Nothing turns it on but the owner. It sits beside state.json, never inside it, so state.json stays
// loadable by binaries that predate it.
const LaterResidentsFile = "later-residents.json"

// laterResidents is a yes for one list of residents on one enrollment. Any
// change to who is listed voids it, so removing someone from the ceiling, with
// this binary or an older one, can never turn them into a "later" resident.
type laterResidents struct {
	Version   int      `json:"version"`
	DeviceID  string   `json:"device_id"`
	Residents []string `json:"residents"`
}

func laterResidentsFor(state State) laterResidents {
	ids := make([]string, 0, len(state.Ceiling.Residents))
	for _, r := range state.Ceiling.Residents {
		ids = append(ids, r.ID)
	}
	slices.Sort(ids)
	return laterResidents{Version: 1, DeviceID: state.DeviceID, Residents: ids}
}

// laterResidentsAllowed is false for a file that is absent, unreadable,
// malformed, or given for another enrollment or list.
func laterResidentsAllowed(dir string, state State) bool {
	f, err := openStateRead(filepath.Join(dir, LaterResidentsFile))
	if err != nil {
		return false
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	var saved laterResidents
	if d.Decode(&saved) != nil || d.Decode(new(any)) != io.EOF {
		return false
	}
	want := laterResidentsFor(state)
	return len(want.Residents) > 0 && saved.Version == want.Version && saved.DeviceID == want.DeviceID &&
		slices.Equal(saved.Residents, want.Residents)
}

// SetLaterResidents records or withdraws the owner's yes. It needs no state
// lock: a running service checks for a change several times a second and before
// each operation, drops its connection and starts the next one under the new
// answer.
func SetLaterResidents(dir string, state State, allow bool) error {
	path := filepath.Join(dir, LaterResidentsFile)
	if !allow {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDir(dir)
	}
	if state.DeviceID == "" || state.Uninstalled || len(state.Ceiling.Residents) == 0 {
		return errors.New("no paired residents")
	}
	data, err := json.Marshal(laterResidentsFor(state))
	if err != nil {
		return err
	}
	return writeStateFile(dir, LaterResidentsFile, data)
}

// ceilingFor is the local ceiling to hold a connection's requests to.
func (s State) ceilingFor(house policy.Policy) policy.Policy {
	if !s.LaterResidents {
		return s.Ceiling
	}
	return policy.WithLaterResidents(s.Ceiling, house)
}
