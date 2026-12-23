package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/swombat/souls-house-companion/internal/browser"
)

// browserCommand manages the local Chrome browser bridge switch and host manifest.
// Needs no state lock: browser-switch.json is atomically replaced, so CLI, tray,
// menu bar, and the Chrome extension popup can flip it while the service runs.
//
//	browser on [--state-dir DIR]
//	browser off [--state-dir DIR]
//	browser status [--state-dir DIR] [--json]
//	browser install-host [--state-dir DIR] [--binary PATH]
func browserCommand(home string, args []string) error {
	if len(args) < 1 {
		return errors.New("browser on|off|status|install-host required")
	}
	flags := flag.NewFlagSet("browser", flag.ContinueOnError)
	dir := flags.String("state-dir", defaultStateDir(home), "private state directory")
	binary := flags.String("binary", "", "companion binary path for Native Messaging manifest")
	_ = flags.Bool("json", false, "machine-readable status")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if abs, err := filepath.Abs(*dir); err == nil {
		*dir = abs
	}
	switch args[0] {
	case "on":
		if _, err := browser.SetEnabled(*dir, true, time.Now()); err != nil {
			return err
		}
		browser.NotifySwitchChange(*dir)
		extDir := filepath.Join(*dir, browser.ExtensionDir)
		if _, err := os.Stat(filepath.Join(extDir, "manifest.json")); err != nil {
			installBrowserHostBestEffort(home, *dir, *binary)
		}
		fmt.Fprintf(os.Stdout, "Chrome browser control is ON.\nExtension folder: %s\nTo load in Chrome: open chrome://extensions, turn on Developer mode, click \"Load unpacked\", and select that folder.\n", extDir)
		return nil
	case "off":
		if _, err := browser.SetEnabled(*dir, false, time.Now()); err != nil {
			return err
		}
		browser.NotifySwitchChange(*dir)
		return nil
	case "status":
		sw, enabled := browser.ReadSwitch(*dir)
		st := browser.QueryStatus(*dir)
		out := map[string]any{
			"enabled":                    enabled,
			"running":                    st.Running,
			"extension_dir":              filepath.Join(*dir, browser.ExtensionDir),
			"expected_extension_version": browser.ExpectedExtensionVersion(),
			"default_profile":            st.DefaultProfile,
			"connected_profiles":         st.ConnectedProfiles,
		}
		if !sw.SetAt.IsZero() {
			out["set_at"] = sw.SetAt
		}
		return json.NewEncoder(os.Stdout).Encode(out)
	case "install-host":
		binPath := *binary
		if binPath == "" {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			if resolved, err := filepath.EvalSymlinks(exe); err == nil {
				exe = resolved
			}
			binPath = exe
		}
		extDir, manifests, err := browser.InstallNativeHost(home, *dir, binPath)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"extension_dir": extDir,
			"manifests":     manifests,
		})
	default:
		return errors.New("browser on|off|status|install-host required")
	}
}

func installBrowserHostBestEffort(home, stateDir, binaryPath string) {
	if binaryPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		binaryPath = exe
	}
	_, _, _ = browser.InstallNativeHost(home, stateDir, binaryPath)
}
