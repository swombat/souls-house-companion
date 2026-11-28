//go:build unix

package axtrust

import (
	"os"
	"syscall"
)

func openNoFollowNonBlock(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, perm)
}
