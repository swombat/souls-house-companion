//go:build windows

package linuxfs

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/swombat/souls-house-companion/internal/volumes"
	"golang.org/x/sys/windows"
)

const MaxListScanEntries = 1_000_000

var ErrDirectoryChanged = errors.New("linuxfs: directory changed; restart listing")

type directoryVersion struct {
	id        volumes.WindowsFileIdentity
	writeTime int64
	chgTime   int64
}

// ListCursor is immutable and opaque, not a serialized capability.
type ListCursor struct {
	path   string
	root   volumes.WindowsFileIdentity
	dir    directoryVersion
	offset int
}

type Page struct {
	Names     []string
	Next      *ListCursor
	Truncated bool
	Skipped   int
}

func (r *Root) listedChild(dirPath, relParent, name string) (bool, error) {
	if err := volumes.ValidateWindowsComponent(name); err != nil {
		return false, nil
	}
	childRel := name
	if relParent != "." {
		childRel = relParent + "/" + name
	}
	if windowsPathDenied(r.protected, childRel) {
		return false, nil
	}
	h, info, err := openWinHandle(joinWinPath(dirPath, name), windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, false)
	if err != nil {
		if errors.Is(err, ErrSymlink) || errors.Is(err, ErrFileType) || errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer windows.CloseHandle(h)
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false, nil
	}
	id, err := r.checkBoundary(h)
	if err != nil {
		if errors.Is(err, ErrMount) {
			return false, ErrMount
		}
		if errors.Is(err, ErrContainment) {
			return false, nil
		}
		return false, err
	}
	if r.identities[id] {
		return false, nil
	}
	return true, nil
}

func (r *Root) ListPage(ctx context.Context, path string, cursor *ListCursor, limit int) (Page, error) {
	if limit <= 0 || limit > MaxListEntries {
		return Page{}, ErrBounds
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if err := r.check(ctx, path); err != nil {
		return Page{}, err
	}
	walked, dirPath, err := r.walk(path, true)
	if err != nil {
		return Page{}, err
	}
	defer windows.CloseHandle(walked)
	basic, err := queryBasicInfo(walked)
	if err != nil {
		return Page{}, err
	}
	if basic.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return Page{}, ErrFileType
	}
	walkedID, err := r.checkBoundary(walked)
	if err != nil {
		return Page{}, err
	}
	dirVer := directoryVersion{id: walkedID, writeTime: basic.LastWriteTime, chgTime: basic.ChangeTime}
	offset := 0
	if cursor != nil {
		if cursor.path != path || cursor.root != r.rootID || cursor.dir != dirVer || cursor.offset < 0 {
			return Page{}, ErrDirectoryChanged
		}
		offset = cursor.offset
	}
	if offset >= MaxListScanEntries {
		return Page{}, ErrBounds
	}
	// Open directory handle for enumeration.
	f, err := os.Open(dirPath)
	if err != nil {
		return Page{}, err
	}
	defer f.Close()
	enumHandle := windows.Handle(f.Fd())
	enumBasic, err := queryBasicInfo(enumHandle)
	if err != nil {
		return Page{}, err
	}
	enumID, err := r.checkBoundary(enumHandle)
	if err != nil {
		return Page{}, err
	}
	if (directoryVersion{id: enumID, writeTime: enumBasic.LastWriteTime, chgTime: enumBasic.ChangeTime}) != dirVer {
		return Page{}, ErrDirectoryChanged
	}
	for skipped := 0; skipped < offset; {
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		names, err := f.Readdirnames(min(256, offset-skipped))
		skipped += len(names)
		if err == io.EOF {
			return Page{}, ErrDirectoryChanged
		}
		if err != nil {
			return Page{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	count := min(limit, MaxListScanEntries-offset)
	names, err := f.Readdirnames(count + 1)
	if err != nil && err != io.EOF {
		return Page{}, err
	}
	raw := min(len(names), count)
	out := Page{Names: make([]string, 0, raw), Truncated: len(names) > count}
	for _, name := range names[:raw] {
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		if strings.ContainsAny(name, `/\`) {
			continue
		}
		allowed, err := r.listedChild(dirPath, path, name)
		if errors.Is(err, ErrMount) {
			out.Skipped++
			continue
		}
		if err != nil {
			return Page{}, err
		}
		if allowed {
			out.Names = append(out.Names, name)
		}
	}
	afterBasic, err := queryBasicInfo(enumHandle)
	if err != nil {
		return Page{}, err
	}
	if (directoryVersion{id: enumID, writeTime: afterBasic.LastWriteTime, chgTime: afterBasic.ChangeTime}) != dirVer {
		return Page{}, ErrDirectoryChanged
	}
	if err := r.checkMount(); err != nil {
		return Page{}, err
	}
	if out.Truncated && offset+raw < MaxListScanEntries {
		out.Next = &ListCursor{
			path:   path,
			root:   r.rootID,
			dir:    dirVer,
			offset: offset + raw,
		}
	}
	return out, nil
}
