//go:build windows

package linuxfs

import (
	"context"
	"errors"
)

const MaxWriteBytes = 8 << 20

var (
	ErrRootMutation     = errors.New("linuxfs: cannot mutate root")
	ErrHardlinkMutation = errors.New("linuxfs: multiply linked mutation target")
	ErrQuarantine       = errors.New("linuxfs: quarantine must be an owned private writable directory")
	ErrTargetChanged    = errors.New("linuxfs: mutation target changed")
)

type Mutation struct {
	Committed bool
	Bytes     int
	Pending   string
}

type WriteMode uint8

const (
	WriteCreate WriteMode = iota
	WriteOverwrite
	WriteAppend
)

// Windows v1 is strictly read-only; all mutations fail closed.
func (r *Root) Mkdir(_ context.Context, _ string) (Mutation, error) {
	return Mutation{}, ErrUnsupported
}

func (r *Root) Write(_ context.Context, _ string, _ []byte, _ WriteMode) (Mutation, error) {
	return Mutation{}, ErrUnsupported
}

func (r *Root) Rename(_ context.Context, _, _ string) (Mutation, error) {
	return Mutation{}, ErrUnsupported
}

func (r *Root) Trash(_ context.Context, _, _, _ string) (Mutation, error) {
	return Mutation{}, ErrUnsupported
}
