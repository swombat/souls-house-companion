// Package browser bridges souls.house companion browser operations to the
// Chrome Manifest V3 extension over Chrome Native Messaging and a local
// 0600 Unix domain socket (<state-dir>/chrome.sock).
//
// Local authority lives in a single file beside state.json, never inside it:
//
//   - browser-switch.json: the local on/off switch. Absent, unreadable,
//     malformed or disabled means off.
package browser

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"time"
)

const (
	SwitchFile    = "browser-switch.json"
	SocketFile    = "chrome.sock"
	ExtensionDir  = "chrome-extension"
	HostName      = "house.souls.companion"
	ExtensionID   = "ajaccdflanpgmplaajclagipabihdhcf"
	AllowedOrigin = "chrome-extension://" + ExtensionID + "/"

	maxSwitchFile = 4 << 10
)

var (
	ErrDenied  = errors.New("browser operation denied")
	ErrInvalid = errors.New("invalid browser operation")
)

// Switch is the single local on/off switch persisted in browser-switch.json.
type Switch struct {
	Version int       `json:"version"`
	Enabled bool      `json:"enabled"`
	SetAt   time.Time `json:"set_at"`
}

func (s Switch) validate() error {
	if s.Version != 1 || s.SetAt.IsZero() {
		return errors.New("browser switch: invalid")
	}
	return nil
}

// ReadSwitch returns the persisted switch state. Absent, unreadable or
// malformed files read as off (fail closed).
func ReadSwitch(dir string) (Switch, bool) {
	data, err := readPrivate(filepath.Join(dir, SwitchFile))
	if err != nil {
		return Switch{}, false
	}
	var sw Switch
	if strictDecode(data, &sw) != nil || sw.validate() != nil {
		return Switch{}, false
	}
	return sw, sw.Enabled
}

// IsEnabled reports whether the local browser switch is currently on.
func IsEnabled(dir string) bool {
	_, on := ReadSwitch(dir)
	return on
}

// SetEnabled atomically writes browser-switch.json with mode 0600.
func SetEnabled(dir string, enabled bool, now time.Time) (Switch, error) {
	if err := ensurePrivateDir(dir); err != nil {
		return Switch{}, err
	}
	sw := Switch{
		Version: 1,
		Enabled: enabled,
		SetAt:   now.UTC(),
	}
	data, err := json.Marshal(sw)
	if err != nil {
		return Switch{}, err
	}
	data = append(data, '\n')
	if err := writePrivateAtomic(filepath.Join(dir, SwitchFile), data); err != nil {
		return Switch{}, err
	}
	return sw, nil
}

func strictDecode(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}
