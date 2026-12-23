//go:build !windows

package browser

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"
)

// Start listens on <StateDir>/chrome.sock (mode 0600 inside the 0700 state
// directory) and runs until ctx is cancelled.
func (b *Bridge) Start(ctx context.Context) error {
	b.init()
	if err := ensurePrivateDir(b.StateDir); err != nil {
		return err
	}
	sockPath := filepath.Join(b.StateDir, SocketFile)
	if info, err := os.Lstat(sockPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("refusing to remove symlink chrome.sock")
		}
		if err := os.Remove(sockPath); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		ln.Close()
		_ = os.Remove(sockPath)
		return err
	}

	go b.watchSwitch(ctx)
	go func() {
		<-ctx.Done()
		_ = ln.Close()
		b.closeAllProfiles()
		_ = os.Remove(sockPath)
	}()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go b.handleConn(ctx, conn)
		}
	}()
	return nil
}

// NotifySwitchChange pokes a running daemon on <stateDir>/chrome.sock so it
// broadcasts switch_state and aborts in-flight ops immediately. Best-effort.
func NotifySwitchChange(stateDir string) {
	sockPath := filepath.Join(stateDir, SocketFile)
	conn, err := net.DialTimeout("unix", sockPath, 500*time.Millisecond)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	_ = WriteFrame(conn, []byte(`{"type":"switch_notify"}`), MaxFromExtensionBytes)
}

// QueryStatus asks a running daemon on <stateDir>/chrome.sock for its connected
// profiles. Returns Running=false when no daemon is listening.
func QueryStatus(stateDir string) BridgeStatus {
	sockPath := filepath.Join(stateDir, SocketFile)
	conn, err := net.DialTimeout("unix", sockPath, 500*time.Millisecond)
	if err != nil {
		return BridgeStatus{ConnectedProfiles: []ProfileInfo{}}
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(1 * time.Second))
	if err := WriteFrame(conn, []byte(`{"type":"status_query"}`), MaxFromExtensionBytes); err != nil {
		return BridgeStatus{ConnectedProfiles: []ProfileInfo{}}
	}
	frame, err := ReadFrame(conn, MaxToExtensionBytes)
	if err != nil {
		return BridgeStatus{ConnectedProfiles: []ProfileInfo{}}
	}
	var st BridgeStatus
	if json.Unmarshal(frame, &st) != nil {
		return BridgeStatus{ConnectedProfiles: []ProfileInfo{}}
	}
	if st.ConnectedProfiles == nil {
		st.ConnectedProfiles = []ProfileInfo{}
	}
	return st
}
