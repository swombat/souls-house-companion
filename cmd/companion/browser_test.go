package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swombat/souls-house-companion/internal/browser"
)

func TestBrowserCLIOnPrintsStoreURL(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	originalStdout := os.Stdout
	defer func() { os.Stdout = originalStdout }()
	os.Stdout = w
	runErr := browserCommand(home, []string{"on", "--state-dir", stateDir})
	os.Stdout = originalStdout
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if runErr != nil {
		t.Fatalf("browser on: %v", runErr)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	const wantURL = "https://chromewebstore.google.com/detail/kbefeccjdoigfffocalbjhfeenpgdonf"
	if got := string(out); !strings.Contains(got, wantURL+"\n") || strings.Contains(got, "Load unpacked") {
		t.Errorf("browser on output = %q; want Store URL without unpacked instructions", got)
	}
}

func TestBrowserCLIOnOffAndInstallHost(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")

	if err := browserCommand(home, []string{"on", "--state-dir", stateDir}); err != nil {
		t.Fatalf("browser on: %v", err)
	}
	if !browser.IsEnabled(stateDir) {
		t.Fatal("expected browser switch enabled after 'browser on'")
	}
	if err := browserCommand(home, []string{"off", "--state-dir", stateDir}); err != nil {
		t.Fatalf("browser off: %v", err)
	}
	if browser.IsEnabled(stateDir) {
		t.Fatal("expected browser switch disabled after 'browser off'")
	}
	bin := filepath.Join(home, "bin", "souls-house-companion")
	if err := browserCommand(home, []string{"install-host", "--state-dir", stateDir, "--binary", bin}); err != nil {
		t.Fatalf("browser install-host: %v", err)
	}
}
