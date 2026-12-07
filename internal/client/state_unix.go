//go:build unix

package client

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func openStateRead(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 128<<10 {
		f.Close()
		return nil, errors.New("private state file required")
	}
	if stat, ok := st.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, errors.New("state file has wrong owner")
	}
	return f, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func lockStateFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, ErrLocked
	}
	return f, nil
}

func privateDirectory(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err // Preserve absence for Darwin's idle-before-enrollment path.
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errors.New("private state directory required")
	}
	if stat, ok := st.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("state directory has wrong owner")
	}
	return nil
}
