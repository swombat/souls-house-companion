//go:build windows

package linuxfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsReadOnlyRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello windows"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "secret"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret", "key.txt"), []byte("nope"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := Open(dir, []string{"secret"})
	if err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	}
	defer root.Close()

	ctx := context.Background()
	data, err := root.Read(ctx, "hello.txt", 0, 1024)
	if err != nil || string(data) != "hello windows" {
		t.Fatalf("Read = (%q, %v)", string(data), err)
	}
	if _, err := root.Read(ctx, "SECRET/key.txt", 0, 1024); !errors.Is(err, ErrProtected) {
		t.Fatalf("case-insensitive protected Read = %v, want ErrProtected", err)
	}
	if _, err := root.Read(ctx, "hello.txt:ads", 0, 1024); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("ADS Read = %v, want ErrInvalidPath", err)
	}
	if _, err := root.Mkdir(ctx, "newdir"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Mkdir = %v, want ErrUnsupported", err)
	}
	if _, err := root.Write(ctx, "x.txt", []byte("x"), WriteCreate); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Write = %v, want ErrUnsupported", err)
	}
	if _, err := root.Rename(ctx, "hello.txt", "b.txt"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Rename = %v, want ErrUnsupported", err)
	}
	if _, err := root.Trash(ctx, "hello.txt", "q", "n"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Trash = %v, want ErrUnsupported", err)
	}
	if _, err := root.TransferTo(ctx, "hello.txt", root, "copy.txt", false); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("TransferTo = %v, want ErrUnsupported", err)
	}
}
