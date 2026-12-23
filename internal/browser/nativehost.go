//go:build !windows

package browser

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"time"
)

// RunNativeHost bridges Chrome's 4-byte LE length-prefixed Native Messaging
// stdio stream to the running companion daemon's <stateDir>/chrome.sock.
func RunNativeHost(ctx context.Context, origin, stateDir string, stdin io.Reader, stdout io.Writer) error {
	if origin != AllowedOrigin {
		return errors.New("unexpected chrome extension origin")
	}
	sockPath := filepath.Join(stateDir, SocketFile)
	var conn net.Conn
	var dialErr error
	deadline := time.Now().Add(2 * time.Second)
	for {
		var d net.Dialer
		conn, dialErr = d.DialContext(ctx, "unix", sockPath)
		if dialErr == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return dialErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	defer conn.Close()

	done := make(chan error, 2)
	// Extension (stdin) -> companion daemon (unix socket)
	go func() {
		for {
			frame, err := ReadFrame(stdin, MaxFromExtensionBytes)
			if err != nil {
				done <- err
				return
			}
			if err := WriteFrame(conn, frame, MaxFromExtensionBytes); err != nil {
				done <- err
				return
			}
		}
	}()
	// Companion daemon (unix socket) -> extension (stdout)
	go func() {
		for {
			frame, err := ReadFrame(conn, MaxToExtensionBytes)
			if err != nil {
				done <- err
				return
			}
			if err := WriteFrame(stdout, frame, MaxToExtensionBytes); err != nil {
				done <- err
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
		_ = conn.Close()
		return ctx.Err()
	case err := <-done:
		_ = conn.Close()
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
}
