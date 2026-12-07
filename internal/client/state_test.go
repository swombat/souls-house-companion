package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLoadPreservesAbsentDirectoryAndRejectsUnsafeDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if _, err := Load(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing directory lost its absence classification")
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory mode check; Windows owner check is covered by TestWindowsPrivateDirectoryOwnerCheck")
	}
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	// Chmod makes the unsafe fixture independent of the caller's umask.
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsafe directory treated as absent")
	}
}

func TestRevokePendingRoundTripAndRefusesRunOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	in := State{
		URL:           "https://souls.house",
		DeviceID:      "dev-1",
		Credential:    "shcd_test_credential",
		RevokePending: true,
	}
	if err := Save(dir, in); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !got.RevokePending {
		t.Fatalf("expected RevokePending=true after Load, got %+v", got)
	}
	c := New(nil)
	if err := c.RunOnce(context.Background(), &got); err == nil {
		t.Fatal("RunOnce succeeded while RevokePending=true")
	}
}
