//go:build windows

package browser

import (
	"context"
	"errors"
	"io"
)

func RunNativeHost(_ context.Context, _, _ string, _ io.Reader, _ io.Writer) error {
	return errors.New("chrome native messaging host is not supported on Windows")
}
