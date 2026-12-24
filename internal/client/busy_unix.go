//go:build unix

package client

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// MarkBusy marks one operation as running until the returned function is
// called. It is advice for the updater, never authority: if the mark can't be
// made, the operation still runs.
func MarkBusy(dir string) func() {
	f, err := os.OpenFile(busyPath(dir), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return func() {}
	}
	// Blocks only for the instant Busy holds the lock to look.
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_SH)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	return func() { f.Close() }
}

// Busy says whether an operation is running. When it can't tell, it says yes.
func Busy(dir string) bool {
	f, err := os.OpenFile(busyPath(dir), os.O_RDWR|unix.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	defer f.Close()
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil
}
