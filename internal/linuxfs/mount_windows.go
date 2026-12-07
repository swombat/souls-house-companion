//go:build windows

package linuxfs

import (
	"github.com/swombat/souls-house-companion/internal/volumes"
)

// OpenVerified binds the retained handle to an exact, allowed Windows folder
// row and a fresh snapshot.
func OpenVerified(m volumes.Mount, protected []string, identities *Protected) (*Root, error) {
	if m.Denied != "" || m.Key == "" || m.UUID == "" {
		return nil, ErrMount
	}
	r, err := openRoot(m.Mountpoint, protected, identities)
	if err != nil {
		return nil, err
	}
	mounts, snapshot, err := volumes.LoadSystem()
	if err != nil {
		r.Close()
		return nil, err
	}
	r.snapshot = snapshot
	found := false
	for _, row := range mounts {
		if row == m {
			found = true
			break
		}
	}
	if !found {
		r.Close()
		return nil, ErrMount
	}
	if err := volumes.VerifyHandle(r.handle, m); err != nil {
		r.Close()
		return nil, err
	}
	if err := r.Validate(); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// VerifyMount is the Linux statx compatibility API; unsupported on Windows.
func (r *Root) VerifyMount(_ uint64, _, _ uint32) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.ready || r.handle == 0 {
		return ErrClosed
	}
	r.invalid.Store(true)
	return ErrUnsupported
}

func (r *Root) Validate() error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.ready {
		return ErrClosed
	}
	return r.checkMount()
}

func (r *Root) checkMount() error {
	if r.invalid.Load() {
		return volumes.ErrMountChanged
	}
	id, err := r.checkBoundary(r.handle)
	if err != nil || id != r.rootID {
		r.invalid.Store(true)
		return volumes.ErrMountChanged
	}
	if r.snapshot != nil {
		if err := r.snapshot.Validate(); err != nil {
			r.invalid.Store(true)
			return err
		}
	}
	return nil
}
