//go:build windows

package volumes

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var ErrMountChanged = errors.New("volumes: mount table changed or unavailable")

var (
	windowsStateDirMu sync.RWMutex
	windowsStateDir   string
)

// SetWindowsStateDir configures the companion state directory where folders.json
// lives. Passing an empty string reverts to %LOCALAPPDATA%\souls.house\companion.
func SetWindowsStateDir(dir string) {
	windowsStateDirMu.Lock()
	defer windowsStateDirMu.Unlock()
	windowsStateDir = dir
}

// WindowsStateDir returns the active state directory for Windows folder config.
func WindowsStateDir() string {
	windowsStateDirMu.RLock()
	dir := windowsStateDir
	windowsStateDirMu.RUnlock()
	if dir != "" {
		return dir
	}
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "souls.house", "companion")
	}
	if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
		return filepath.Join(cfg, "souls.house", "companion")
	}
	return ""
}

// WindowsFileIdentity binds a handle to its volume serial and 128-bit file ID
// (or 64-bit FileIndex fallback on FAT/exFAT where FileIdInfo is unavailable).
type WindowsFileIdentity struct {
	VolumeSerial uint64
	FileID       [16]byte
	LegacyIndex  bool
}

func (id WindowsFileIdentity) String() string {
	prefix := "fid128"
	if id.LegacyIndex {
		prefix = "fid64"
	}
	return fmt.Sprintf("%s:%016x:%s", prefix, id.VolumeSerial, hex.EncodeToString(id.FileID[:]))
}

// fileIDInfo matches Win32 FILE_ID_INFO (Windows 8 / Server 2012+, Win10/11).
type fileIDInfo struct {
	VolumeSerialNumber uint64
	FileId             [16]byte
}

// QueryWindowsHandleIdentity extracts the volume serial and 128-bit FileIdInfo
// from an already-opened handle.
func QueryWindowsHandleIdentity(h windows.Handle) (WindowsFileIdentity, error) {
	var fid fileIDInfo
	err := windows.GetFileInformationByHandleEx(
		h,
		windows.FileIdInfo,
		(*byte)(unsafe.Pointer(&fid)),
		uint32(unsafe.Sizeof(fid)),
	)
	if err == nil {
		if fid.VolumeSerialNumber == 0 {
			return WindowsFileIdentity{}, errors.New("volumes: zero volume serial")
		}
		return WindowsFileIdentity{
			VolumeSerial: fid.VolumeSerialNumber,
			FileID:       fid.FileId,
		}, nil
	}
	if !errors.Is(err, windows.ERROR_INVALID_PARAMETER) && !errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return WindowsFileIdentity{}, err
	}
	var bhfi windows.ByHandleFileInformation
	if err2 := windows.GetFileInformationByHandle(h, &bhfi); err2 != nil {
		return WindowsFileIdentity{}, err2
	}
	if bhfi.VolumeSerialNumber == 0 {
		return WindowsFileIdentity{}, errors.New("volumes: zero volume serial")
	}
	var id [16]byte
	id[0] = byte(bhfi.FileIndexHigh >> 24)
	id[1] = byte(bhfi.FileIndexHigh >> 16)
	id[2] = byte(bhfi.FileIndexHigh >> 8)
	id[3] = byte(bhfi.FileIndexHigh)
	id[4] = byte(bhfi.FileIndexLow >> 24)
	id[5] = byte(bhfi.FileIndexLow >> 16)
	id[6] = byte(bhfi.FileIndexLow >> 8)
	id[7] = byte(bhfi.FileIndexLow)
	return WindowsFileIdentity{
		VolumeSerial: uint64(bhfi.VolumeSerialNumber),
		FileID:       id,
		LegacyIndex:  true,
	}, nil
}

func supportedWindowsFilesystem(fs string) bool {
	switch strings.ToUpper(fs) {
	case "NTFS", "REFS", "EXFAT", "FAT32", "FAT":
		return true
	default:
		return false
	}
}

func openWindowsFolderNoReparse(canonicalPath string) (windows.Handle, error) {
	root := canonicalPath[:3] // e.g. C:\
	driveType := windows.GetDriveType(windows.StringToUTF16Ptr(root))
	if driveType != windows.DRIVE_FIXED && driveType != windows.DRIVE_REMOVABLE {
		return windows.InvalidHandle, errors.New("volumes: unsupported or network drive type")
	}
	rest := canonicalPath[3:]
	var parts []string
	if rest != "" {
		parts = strings.Split(rest, `\`)
	}
	curPath := root
	openDir := func(p string) (windows.Handle, error) {
		u16, err := windows.UTF16PtrFromString(p)
		if err != nil {
			return windows.InvalidHandle, err
		}
		h, err := windows.CreateFile(
			u16,
			windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
			0,
		)
		if err != nil {
			return windows.InvalidHandle, err
		}
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			windows.CloseHandle(h)
			return windows.InvalidHandle, err
		}
		if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			windows.CloseHandle(h)
			return windows.InvalidHandle, errors.New("volumes: reparse point refused")
		}
		if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			windows.CloseHandle(h)
			return windows.InvalidHandle, errors.New("volumes: path is not a directory")
		}
		return h, nil
	}
	h, err := openDir(curPath)
	if err != nil {
		return windows.InvalidHandle, err
	}
	rootID, err := QueryWindowsHandleIdentity(h)
	if err != nil {
		windows.CloseHandle(h)
		return windows.InvalidHandle, err
	}
	for _, part := range parts {
		if strings.HasSuffix(curPath, `\`) {
			curPath += part
		} else {
			curPath += `\` + part
		}
		next, err := openDir(curPath)
		windows.CloseHandle(h)
		if err != nil {
			return windows.InvalidHandle, err
		}
		nextID, err := QueryWindowsHandleIdentity(next)
		if err != nil || nextID.VolumeSerial != rootID.VolumeSerial {
			windows.CloseHandle(next)
			return windows.InvalidHandle, errors.New("volumes: volume boundary crossed")
		}
		h = next
	}
	return h, nil
}

func probeWindowsHandle(h windows.Handle) (fsName string, id WindowsFileIdentity, err error) {
	var fsBuf [64]uint16
	var volSerial, maxComp, fsFlags uint32
	if err := windows.GetVolumeInformationByHandle(
		h,
		nil, 0,
		&volSerial,
		&maxComp,
		&fsFlags,
		&fsBuf[0], uint32(len(fsBuf)),
	); err != nil {
		return "", WindowsFileIdentity{}, err
	}
	fsName = windows.UTF16ToString(fsBuf[:])
	if !supportedWindowsFilesystem(fsName) {
		return "", WindowsFileIdentity{}, errors.New("volumes: unsupported filesystem")
	}
	id, err = QueryWindowsHandleIdentity(h)
	if err != nil {
		return "", WindowsFileIdentity{}, err
	}
	return strings.ToLower(fsName), id, nil
}

type windowsRow struct {
	Path       string
	Filesystem string
	UUID       string
	Device     string
}

// Snapshot captures the verified Windows folder table and fails closed on any
// observed change or probe error.
type Snapshot struct {
	mu      sync.Mutex
	rows    []windowsRow
	invalid bool
}

func loadWindowsConfigFile() (WindowsFoldersConfig, error) {
	dir := WindowsStateDir()
	if dir == "" {
		return WindowsFoldersConfig{Version: 1}, nil
	}
	cfgPath := filepath.Join(dir, WindowsFoldersFile)
	u16, err := windows.UTF16PtrFromString(cfgPath)
	if err != nil {
		return WindowsFoldersConfig{}, err
	}
	h, err := windows.CreateFile(
		u16,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return WindowsFoldersConfig{Version: 1}, nil
		}
		return WindowsFoldersConfig{}, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		windows.CloseHandle(h)
		return WindowsFoldersConfig{}, errors.New("volumes: folders.json must be a regular file")
	}
	f := os.NewFile(uintptr(h), cfgPath)
	defer f.Close()
	return ParseWindowsFoldersConfig(f)
}

func probeConfiguredWindowsFolders() ([]Mount, []windowsRow, error) {
	cfg, err := loadWindowsConfigFile()
	if err != nil {
		return nil, nil, err
	}
	mounts := make([]Mount, 0, len(cfg.Folders))
	rows := make([]windowsRow, 0, len(cfg.Folders))
	seenUUID := make(map[string]int, len(cfg.Folders))

	for _, f := range cfg.Folders {
		canon, err := ValidateWindowsFolderPath(f.Path)
		if err != nil {
			mounts = append(mounts, Mount{Mountpoint: f.Path, Root: `\`, Denied: "invalid folder path"})
			continue
		}
		h, err := openWindowsFolderNoReparse(canon)
		if err != nil {
			mounts = append(mounts, Mount{Mountpoint: canon, Root: `\`, Denied: "folder unavailable or reparse point"})
			continue
		}
		fsName, id, probeErr := probeWindowsHandle(h)
		windows.CloseHandle(h)
		if probeErr != nil {
			mounts = append(mounts, Mount{Mountpoint: canon, Root: `\`, Denied: "unsupported filesystem or identity unavailable"})
			continue
		}
		uuid := id.String()
		dev := fmt.Sprintf("%016x", id.VolumeSerial)
		seenUUID[uuid]++
		m := Mount{
			ID:         WindowsMountID(uuid, canon),
			Device:     dev,
			Root:       `\`,
			Mountpoint: canon,
			Filesystem: fsName,
			UUID:       uuid,
			Key:        WindowsFolderKey(uuid, canon),
		}
		mounts = append(mounts, m)
		rows = append(rows, windowsRow{Path: canon, Filesystem: fsName, UUID: uuid, Device: dev})
	}
	for i := range mounts {
		if mounts[i].Denied == "" && seenUUID[mounts[i].UUID] != 1 {
			mounts[i].Denied = "ambiguous duplicate folder identity"
			mounts[i].Key = ""
			mounts[i].UUID = ""
		}
	}
	slices.SortFunc(rows, func(a, b windowsRow) int {
		return strings.Compare(strings.ToLower(a.Path), strings.ToLower(b.Path))
	})
	return mounts, rows, nil
}

func SnapshotCurrent() (*Snapshot, error) {
	_, rows, err := probeConfiguredWindowsFolders()
	if err != nil {
		return nil, err
	}
	s := &Snapshot{rows: rows}
	if err := s.Validate(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Snapshot) Validate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalid {
		return ErrMountChanged
	}
	_, rows, err := probeConfiguredWindowsFolders()
	if err != nil || !slices.Equal(s.rows, rows) {
		s.invalid = true
		return ErrMountChanged
	}
	return nil
}

func (s *Snapshot) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalid = true
	s.rows = nil
	return nil
}

// LoadSystem discovers all user-chosen Windows folders and returns a snapshot.
func LoadSystem() ([]Mount, *Snapshot, error) {
	mounts, rows, err := probeConfiguredWindowsFolders()
	if err != nil {
		return nil, nil, err
	}
	s := &Snapshot{rows: rows}
	if err := s.Validate(); err != nil {
		s.Close()
		return nil, nil, err
	}
	return mounts, s, nil
}

// VerifyHandle proves that an opened Windows directory handle matches the exact
// approved Mount row (volume serial, 128-bit FileIdInfo, filesystem, no reparse).
func VerifyHandle(h windows.Handle, m Mount) error {
	if m.Denied != "" || m.UUID == "" || m.Key != WindowsFolderKey(m.UUID, m.Mountpoint) {
		return errors.New("volumes: unapproved mount")
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrMountChanged
	}
	fsName, id, err := probeWindowsHandle(h)
	if err != nil {
		return ErrMountChanged
	}
	if fsName != m.Filesystem || id.String() != m.UUID || fmt.Sprintf("%016x", id.VolumeSerial) != m.Device {
		return ErrMountChanged
	}
	mounts, snap, err := LoadSystem()
	if err != nil {
		return err
	}
	defer snap.Close()
	found := false
	for _, cur := range mounts {
		if cur == m {
			if found {
				return errors.New("volumes: ambiguous selected mount")
			}
			found = true
		}
	}
	if !found {
		return ErrMountChanged
	}
	return snap.Validate()
}
