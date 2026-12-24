package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/swombat/souls-house-companion/internal/policy"
)

// ErrLocked is returned by Lock when another companion process holds the state lock.
var ErrLocked = errors.New("companion is already running")

// ErrStateNotFound is returned by Load when the state directory or state.json
// does not exist (this computer has not been paired yet).
var ErrStateNotFound = errors.New("state file not found")

// State is private; never print or log it. PendingSession is persisted before
// credential exchange so a lost HTTP response can be retried with the same ID.
type State struct {
	URL              string        `json:"url"`
	DeviceID         string        `json:"device_id"`
	Credential       string        `json:"device_credential"`
	Ceiling          policy.Policy `json:"ceiling"`
	PendingSession   string        `json:"pending_session,omitempty"`
	Paused           bool          `json:"paused"`
	RevokePending    bool          `json:"revoke_pending,omitempty"`
	Uninstalled      bool          `json:"uninstalled,omitempty"`
	ExecuteLifecycle string        `json:"execute_lifecycle,omitempty"`
	// LaterResidents is read by Load from LaterResidentsFile, never from or
	// into state.json. SetLaterResidents changes it.
	LaterResidents bool `json:"-"`
}

func Load(dir string) (State, error) {
	var state State
	if err := privateDirectory(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, fmt.Errorf("%w: %w", ErrStateNotFound, err)
		}
		return state, err
	}
	f, err := openStateRead(filepath.Join(dir, "state.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, fmt.Errorf("%w: %w", ErrStateNotFound, err)
		}
		return state, err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	err = d.Decode(&state)
	if err == nil {
		err = state.Ceiling.Validate()
	}
	if err == nil {
		state.LaterResidents = laterResidentsAllowed(dir, state)
	}
	return state, err
}

// Save requires a private owned physical directory. Atomic replacement preserves
// the old credential until the next value is durably written.
func Save(dir string, state State) error {
	if err := state.Ceiling.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := privateDirectory(dir); err != nil {
		return err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return writeStateFile(dir, "state.json", data)
}

// writeStateFile durably replaces one private file in the state directory.
func writeStateFile(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	return syncDir(dir)
}

// Lock refuses a second service/setup process instead of racing credential
// rotation or local ceiling changes.
func Lock(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := privateDirectory(dir); err != nil {
		return nil, err
	}
	return lockStateFile(filepath.Join(dir, "lock"))
}
