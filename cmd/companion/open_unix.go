//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func defaultStateDir(home string) string {
	return filepath.Join(home, ".local/share/souls-house-companion")
}

func configureVolumeStateDir(_ string) {}

func openNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag|syscall.O_NOFOLLOW, perm)
}

func lockExclusiveNonBlock(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return newUserError("companion upgrade: another upgrade is already in progress", err)
		}
		return err
	}
	return nil
}
