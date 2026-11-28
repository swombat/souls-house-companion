//go:build windows

package desktop

import (
	"errors"
	"os"
)

var errDesktopUnsupported = errors.New("desktop control is unsupported on Windows")

func readPrivate(_ string) ([]byte, error) { return nil, errDesktopUnsupported }
func privateDir(_ string) error            { return errDesktopUnsupported }
func openNoFollow(_ string, _ int, _ os.FileMode) (*os.File, error) {
	return nil, errDesktopUnsupported
}
