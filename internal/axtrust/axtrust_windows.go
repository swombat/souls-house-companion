//go:build windows

package axtrust

import "os"

func openNoFollowNonBlock(_ string, _ int, _ os.FileMode) (*os.File, error) {
	return nil, ErrUnsupported
}
