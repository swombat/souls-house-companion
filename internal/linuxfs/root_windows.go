//go:build windows

// Package linuxfs provides the Windows read-only handle-rooted filesystem engine.
package linuxfs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/swombat/souls-house-companion/internal/volumes"
	"golang.org/x/sys/windows"
)

const (
	MaxReadBytes   = 8 << 20
	MaxListEntries = 1024
	maxPathBytes   = 4095
)

var (
	ErrInvalidPath = errors.New("linuxfs: invalid relative path")
	ErrProtected   = errors.New("linuxfs: protected subtree")
	ErrBounds      = errors.New("linuxfs: request exceeds bounds")
	ErrFileType    = errors.New("linuxfs: unsupported file type")
	ErrClosed      = errors.New("linuxfs: root closed")
	ErrSymlink     = errors.New("linuxfs: symlink refused")
	ErrProcfs      = errors.New("linuxfs: trusted procfs unavailable")
	ErrContainment = errors.New("linuxfs: ancestry cannot be safely established")
	ErrMount       = errors.New("linuxfs: mount binding mismatch or unavailable")
	ErrSubvolume   = errors.New("linuxfs: subvolume boundary unavailable or crossed")
	ErrUnsupported = errors.New("linuxfs: operation unsupported on Windows read-only v1")
)

// fileBasicInfo matches Win32 FILE_BASIC_INFO (40 bytes, 8-byte aligned).
type fileBasicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	FileAttributes uint32
	_              uint32
}

// Root is concurrent-safe; Close waits for operations. Do not copy a Root.
type Root struct {
	mu         sync.RWMutex
	handle     windows.Handle
	ready      bool
	rootPath   string
	rootFinal  string
	rootID     volumes.WindowsFileIdentity
	pins       []windows.Handle
	identities map[volumes.WindowsFileIdentity]bool
	protected  []string
	snapshot   *volumes.Snapshot
	invalid    atomic.Bool
}

// Open is for fixtures/tests. Production callers must use OpenVerified.
func Open(rootPath string, protected []string) (*Root, error) {
	r, err := openRoot(rootPath, protected, nil)
	if err != nil {
		return nil, err
	}
	r.snapshot, err = volumes.SnapshotCurrent()
	if err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

func openRoot(path string, protected []string, identities *Protected) (*Root, error) {
	canon, err := volumes.ValidateWindowsFolderPath(path)
	if err != nil {
		return nil, ErrInvalidPath
	}
	for _, p := range protected {
		if !validateWindowsRelPath(p) {
			return nil, ErrInvalidPath
		}
	}
	h, err := openAbsoluteWin(canon, true)
	if err != nil {
		return nil, err
	}
	r := &Root{
		handle:     h,
		ready:      true,
		rootPath:   canon,
		protected:  append([]string(nil), protected...),
		identities: make(map[volumes.WindowsFileIdentity]bool),
	}
	id, err := volumes.QueryWindowsHandleIdentity(h)
	if err != nil {
		r.Close()
		return nil, err
	}
	finalPath, err := finalPathName(h)
	if err != nil {
		r.Close()
		return nil, err
	}
	r.rootID = id
	r.rootFinal = finalPath
	if err := r.copyProtected(identities); err != nil {
		r.Close()
		return nil, err
	}
	for _, p := range protected {
		pin, _, err := r.walk(p, false)
		if err == nil {
			err = r.addPin(pin)
		}
		if err != nil {
			r.Close()
			return nil, fmt.Errorf("linuxfs: capture protected path: %w", err)
		}
	}
	return r, nil
}

func (r *Root) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ready || r.handle == windows.InvalidHandle {
		return nil
	}
	result := windows.CloseHandle(r.handle)
	r.handle = windows.InvalidHandle
	r.ready = false
	for _, h := range r.pins {
		result = errors.Join(result, windows.CloseHandle(h))
	}
	r.pins = nil
	if r.snapshot != nil {
		result = errors.Join(result, r.snapshot.Close())
	}
	return result
}

func (r *Root) check(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validateWindowsRelPath(path) {
		return ErrInvalidPath
	}
	if !r.ready || r.handle == windows.InvalidHandle {
		return ErrClosed
	}
	if windowsPathDenied(r.protected, path) {
		return ErrProtected
	}
	return r.checkMount()
}

func queryBasicInfo(h windows.Handle) (fileBasicInfo, error) {
	var info fileBasicInfo
	err := windows.GetFileInformationByHandleEx(
		h,
		windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	return info, err
}

func finalPathName(h windows.Handle) (string, error) {
	// FILE_NAME_NORMALIZED (0x0) | VOLUME_NAME_DOS (0x0)
	const fileNameNormalizedVolumeDOS = 0x0
	buf := make([]uint16, 512)
	for range 3 {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), fileNameNormalizedVolumeDOS)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, int(n)+1)
	}
	return "", ErrContainment
}

func joinWinPath(base, name string) string {
	if strings.HasSuffix(base, `\`) {
		return base + name
	}
	return base + `\` + name
}

func openWinHandle(path string, access uint32, directory bool) (windows.Handle, windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	u16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, info, err
	}
	flags := uint32(windows.FILE_FLAG_BACKUP_SEMANTICS | windows.FILE_FLAG_OPEN_REPARSE_POINT)
	h, err := windows.CreateFile(
		u16,
		access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		flags,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return windows.InvalidHandle, info, os.ErrNotExist
		}
		return windows.InvalidHandle, info, err
	}
	ft, err := windows.GetFileType(h)
	if err != nil || ft != windows.FILE_TYPE_DISK {
		windows.CloseHandle(h)
		return windows.InvalidHandle, info, ErrFileType
	}
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return windows.InvalidHandle, info, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(h)
		return windows.InvalidHandle, info, ErrSymlink
	}
	if directory && info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		windows.CloseHandle(h)
		return windows.InvalidHandle, info, ErrFileType
	}
	return h, info, nil
}

func (r *Root) checkBoundary(h windows.Handle) (volumes.WindowsFileIdentity, error) {
	id, err := volumes.QueryWindowsHandleIdentity(h)
	if err != nil {
		return volumes.WindowsFileIdentity{}, ErrMount
	}
	if id.VolumeSerial != r.rootID.VolumeSerial {
		return volumes.WindowsFileIdentity{}, ErrMount
	}
	fp, err := finalPathName(h)
	if err != nil || !canonicalWindowsPrefixMatch(r.rootFinal, fp) {
		return volumes.WindowsFileIdentity{}, ErrContainment
	}
	return id, nil
}

// walk opens each component one step at a time, refusing reparse points,
// volume crossings, protected identities, and out-of-root renames.
func (r *Root) walk(path string, policy bool) (windows.Handle, string, error) {
	if !validateWindowsRelPath(path) {
		return windows.InvalidHandle, "", ErrInvalidPath
	}
	curPath := r.rootPath
	cur, _, err := openWinHandle(curPath, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, true)
	if err != nil {
		return windows.InvalidHandle, "", err
	}
	curID, err := r.checkBoundary(cur)
	if err != nil || curID != r.rootID {
		windows.CloseHandle(cur)
		return windows.InvalidHandle, "", ErrMount
	}
	if policy && r.identities[curID] {
		windows.CloseHandle(cur)
		return windows.InvalidHandle, "", ErrProtected
	}
	if path == "." {
		return cur, curPath, nil
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if err := r.checkMount(); err != nil {
			windows.CloseHandle(cur)
			return windows.InvalidHandle, "", err
		}
		isDir := i < len(parts)-1
		nextPath := joinWinPath(curPath, part)
		next, _, err := openWinHandle(nextPath, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, isDir)
		windows.CloseHandle(cur)
		if err != nil {
			return windows.InvalidHandle, "", err
		}
		nextID, err := r.checkBoundary(next)
		if err != nil {
			windows.CloseHandle(next)
			return windows.InvalidHandle, "", err
		}
		if policy && r.identities[nextID] {
			windows.CloseHandle(next)
			return windows.InvalidHandle, "", ErrProtected
		}
		cur = next
		curPath = nextPath
	}
	if err := r.checkMount(); err != nil {
		windows.CloseHandle(cur)
		return windows.InvalidHandle, "", err
	}
	return cur, curPath, nil
}

type Metadata struct {
	Size      int64
	Directory bool
	Mode      uint32
	Modified  time.Time
}

func filetimeToTime(ft windows.Filetime) time.Time {
	return time.Unix(0, ft.Nanoseconds())
}

func (r *Root) Stat(ctx context.Context, path string) (Metadata, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if err := r.check(ctx, path); err != nil {
		return Metadata{}, err
	}
	h, _, err := r.walk(path, true)
	if err != nil {
		return Metadata{}, err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return Metadata{}, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return Metadata{}, ErrSymlink
	}
	isDir := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	size := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	mode := uint32(0444)
	if isDir {
		mode = 0555
		size = 0
	}
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}
	if err := r.checkMount(); err != nil {
		return Metadata{}, err
	}
	return Metadata{
		Size:      size,
		Directory: isDir,
		Mode:      mode,
		Modified:  filetimeToTime(info.LastWriteTime),
	}, nil
}

// Read returns a bounded byte slice from a regular file under Root.
func (r *Root) Read(ctx context.Context, path string, offset int64, limit int) ([]byte, error) {
	if offset < 0 || limit <= 0 || limit > MaxReadBytes || offset > math.MaxInt64-int64(limit) {
		return nil, ErrBounds
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if err := r.check(ctx, path); err != nil {
		return nil, err
	}
	walked, fullPath, err := r.walk(path, true)
	if err != nil {
		return nil, err
	}
	walkedID, err := r.checkBoundary(walked)
	windows.CloseHandle(walked)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, info, err := openWinHandle(fullPath, windows.GENERIC_READ, false)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return nil, ErrFileType
	}
	openedID, err := r.checkBoundary(h)
	if err != nil {
		return nil, err
	}
	if openedID != walkedID {
		return nil, ErrContainment
	}
	if r.identities[openedID] {
		return nil, ErrProtected
	}
	fileSize := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	size := int64(limit)
	if remaining := fileSize - offset; remaining < size {
		size = max(remaining, 0)
	}
	if size == 0 {
		if err := r.checkMount(); err != nil {
			return nil, err
		}
		return []byte{}, nil
	}
	if _, err := windows.Seek(h, offset, 0); err != nil {
		return nil, err
	}
	buf := make([]byte, int(size))
	n := 0
	for n < len(buf) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunk := min(n+(64<<10), len(buf))
		var got uint32
		err := windows.ReadFile(h, buf[n:chunk], &got, nil)
		n += int(got)
		if err != nil {
			if errors.Is(err, windows.ERROR_HANDLE_EOF) {
				break
			}
			return nil, err
		}
		if got == 0 {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	afterID, err := r.checkBoundary(h)
	if err != nil || afterID != openedID || r.identities[afterID] {
		return nil, ErrContainment
	}
	if err := r.checkMount(); err != nil {
		return nil, err
	}
	return buf[:n], nil
}

type Listing struct {
	Names     []string
	Truncated bool
	Skipped   int
}

func (r *Root) List(ctx context.Context, path string, limit int) (Listing, error) {
	p, err := r.ListPage(ctx, path, nil, limit)
	return Listing{p.Names, p.Truncated, p.Skipped}, err
}
