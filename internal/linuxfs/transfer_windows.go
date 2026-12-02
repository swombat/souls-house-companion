//go:build windows

package linuxfs

import "context"

type Transfer struct {
	Copied         bool
	SourceRetained bool
	Bytes          int
}

// Windows v1 is strictly read-only; copy and move fail closed.
func (r *Root) TransferTo(_ context.Context, _ string, _ *Root, _ string, _ bool) (Transfer, error) {
	return Transfer{SourceRetained: true}, ErrUnsupported
}
