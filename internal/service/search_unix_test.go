//go:build unix

package service

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestScanSkippedPersistsAndNeverClaimsComplete(t *testing.T) {
	dir := t.TempDir()
	for i := range 70 {
		scanFixtureFile(t, filepath.Join(dir, fmt.Sprintf("match-%03d", i)))
	}
	if err := unix.Mkfifo(filepath.Join(dir, "unsupported-fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	root := scanFixtureRoot(t, dir)
	h := &Handler{}
	args := arguments{Volume: "fixture-volume", Path: ".", Pattern: "match", Limit: 5}
	found, previousSkipped := 0, 0
	for page := 0; ; page++ {
		if page > 30 {
			t.Fatal("skipped scan did not terminate")
		}
		out, err := h.scan(context.Background(), root, scanFixtureRequest(), scanFixturePolicy(), args, true)
		if err != nil {
			t.Fatal(err)
		}
		found += len(out.Paths)
		if out.Skipped < previousSkipped || out.Complete {
			t.Fatalf("skipped state lost or falsely complete: %+v", out)
		}
		previousSkipped = out.Skipped
		if out.Cursor == "" {
			if out.Skipped != 1 || found != 70 {
				t.Fatalf("exhausted skipped search: found=%d result=%+v", found, out)
			}
			break
		}
		args.Cursor = out.Cursor
	}
}
