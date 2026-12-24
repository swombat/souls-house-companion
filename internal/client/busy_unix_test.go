//go:build unix

package client

import (
	"os"
	"testing"
)

func TestBusyWhileAnyOperationRuns(t *testing.T) {
	dir := t.TempDir()
	if Busy(dir) {
		t.Fatal("busy before anything ran")
	}
	first, second := MarkBusy(dir), MarkBusy(dir)
	if !Busy(dir) {
		t.Fatal("not busy with two operations running")
	}
	first()
	if !Busy(dir) {
		t.Fatal("not busy with one operation still running")
	}
	second()
	if Busy(dir) {
		t.Fatal("still busy after both finished")
	}
}

func TestBusyWhenItCannotTell(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("elsewhere", busyPath(dir)); err != nil {
		t.Fatal(err)
	}
	if !Busy(dir) {
		t.Fatal("an unreadable mark must count as busy")
	}
	MarkBusy(dir)() // still harmless
}
