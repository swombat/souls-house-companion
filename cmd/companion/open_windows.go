//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/swombat/souls-house-companion/internal/volumes"
	"golang.org/x/sys/windows"
)

func defaultStateDir(home string) string {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "souls.house", "companion")
	}
	return filepath.Join(home, "AppData", "Local", "souls.house", "companion")
}

func configureVolumeStateDir(dir string) {
	volumes.SetWindowsStateDir(dir)
}

func openNoFollow(path string, flag int, _ os.FileMode) (*os.File, error) {
	u16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	var access uint32
	switch flag & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR) {
	case os.O_WRONLY:
		access = windows.GENERIC_WRITE
	case os.O_RDWR:
		access = windows.GENERIC_READ | windows.GENERIC_WRITE
	default:
		access = windows.GENERIC_READ
	}
	if flag&os.O_APPEND != 0 {
		access = windows.FILE_APPEND_DATA | windows.SYNCHRONIZE
	}
	var creation uint32 = windows.OPEN_EXISTING
	switch {
	case flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL:
		creation = windows.CREATE_NEW
	case flag&(os.O_CREATE|os.O_TRUNC) == os.O_CREATE|os.O_TRUNC:
		creation = windows.CREATE_ALWAYS
	case flag&os.O_CREATE != 0:
		creation = windows.OPEN_ALWAYS
	case flag&os.O_TRUNC != 0:
		creation = windows.TRUNCATE_EXISTING
	}
	h, err := windows.CreateFile(
		u16,
		access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		creation,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		windows.CloseHandle(h)
		return nil, errors.New("companion: regular non-reparse file required")
	}
	return os.NewFile(uintptr(h), path), nil
}

func lockExclusiveNonBlock(f *os.File) error {
	var ol windows.Overlapped
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
	if err != nil {
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, syscall.Errno(33)) {
			return newUserError("companion upgrade: another upgrade is already in progress", err)
		}
		return err
	}
	return nil
}
