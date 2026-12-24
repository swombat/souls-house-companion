//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// updateAttempt keeps an automatic update that failed from being downloaded
// over and over: one try per version per check interval.
type updateAttempt struct {
	version string
	at      time.Time
}

func (a *updateAttempt) may(version string, now time.Time) bool {
	if a.version == version && now.Sub(a.at).Abs() < updateCheckInterval {
		return false
	}
	*a = updateAttempt{version, now}
	return true
}

// autoUpdatePath sits in the companion's private directory, which residents'
// file access can't reach. The file's presence is the owner's yes.
func autoUpdatePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local/share/souls-house-companion/auto-update"), nil
}

func autoUpdateOn() bool {
	path, err := autoUpdatePath()
	if err != nil {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func setAutoUpdate(on bool) error {
	path, err := autoUpdatePath()
	if err != nil {
		return err
	}
	if !on {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}
