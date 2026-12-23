package main

import (
	"path/filepath"
	"testing"

	"github.com/swombat/souls-house-companion/internal/browser"
)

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
