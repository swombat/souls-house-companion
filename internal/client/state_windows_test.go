//go:build windows

package client

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsPrivateDirectoryOwnerCheck(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	st := State{
		URL:        "https://souls.house",
		DeviceID:   "dev1",
		Credential: "shcd_test",
	}
	if err := Save(dir, st); err != nil {
		t.Fatalf("Save on user-owned directory failed: %v", err)
	}
	got, err := Load(dir)
	if err != nil || got.DeviceID != "dev1" {
		t.Fatalf("Load failed: %v (%+v)", err, got)
	}
	if winDir := os.Getenv("SystemRoot"); winDir != "" {
		if err := privateDirectory(winDir); err == nil {
			t.Fatalf("expected SystemRoot (%s) owned by TrustedInstaller/SYSTEM to be rejected", winDir)
		}
	}
}
