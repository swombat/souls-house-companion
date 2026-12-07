//go:build windows

package linuxfs

import (
	"errors"
	"strings"
	"sync"

	"github.com/swombat/souls-house-companion/internal/volumes"
	"golang.org/x/sys/windows"
)

// Protected owns attribute-only Windows handles pinning companion state and
// binary identities so they cannot be read even if a user shares an ancestor
// folder or creates a hardlink to them.
type Protected struct {
	mu      sync.Mutex
	handles []windows.Handle
	closed  bool
}

func openAbsoluteWin(path string, directory bool) (windows.Handle, error) {
	canon, err := volumes.ValidateWindowsFolderPath(path)
	if err != nil {
		return windows.InvalidHandle, ErrInvalidPath
	}
	root := canon[:3]
	rest := canon[3:]
	curPath := root
	cur, _, err := openWinHandle(curPath, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, true)
	if err != nil {
		return windows.InvalidHandle, err
	}
	if rest == "" {
		return cur, nil
	}
	parts := strings.Split(rest, `\`)
	for i, part := range parts {
		isDir := directory || i < len(parts)-1
		nextPath := joinWinPath(curPath, part)
		next, _, err := openWinHandle(nextPath, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, isDir)
		windows.CloseHandle(cur)
		if err != nil {
			return windows.InvalidHandle, err
		}
		cur = next
		curPath = nextPath
	}
	return cur, nil
}

// CaptureProtected pins each absolute path's Windows file/directory identity.
// Missing paths and reparse points fail closed.
func CaptureProtected(paths ...string) (*Protected, error) {
	p := &Protected{}
	for _, path := range paths {
		h, err := openAbsoluteWin(path, false)
		if err != nil {
			p.Close()
			return nil, err
		}
		p.handles = append(p.handles, h)
	}
	return p, nil
}

func (p *Protected) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	var result error
	for _, h := range p.handles {
		result = errors.Join(result, windows.CloseHandle(h))
	}
	p.handles = nil
	return result
}

func (r *Root) addPin(h windows.Handle) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(h)
		return ErrSymlink
	}
	id, err := volumes.QueryWindowsHandleIdentity(h)
	if err != nil {
		windows.CloseHandle(h)
		return err
	}
	r.pins = append(r.pins, h)
	r.identities[id] = true
	return nil
}

func (r *Root) copyProtected(p *Protected) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	proc := windows.CurrentProcess()
	for _, h := range p.handles {
		var dup windows.Handle
		if err := windows.DuplicateHandle(proc, h, proc, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return err
		}
		if err := r.addPin(dup); err != nil {
			return err
		}
	}
	return nil
}
