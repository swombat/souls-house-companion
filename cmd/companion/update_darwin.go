//go:build darwin

package main

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
)

func defaultInstallDir(home string) string {
	return filepath.Join(home, ".local", "bin")
}

func releaseAssetName(ver string) (string, error) {
	return "", errors.New("self-update CLI is currently Linux-only; on macOS, download the signed souls.house app")
}

// downloadAssetName is the signed zip with the menu app in it. Releases are
// built for Apple silicon only.
func downloadAssetName(ver string) (string, error) {
	if runtime.GOARCH != "arm64" {
		return "", errors.New("releases are for Apple silicon Macs only")
	}
	return "souls-house-companion-" + ver + "-darwin-arm64.zip", nil
}

func restartTrayUnit(_ context.Context) error { return nil }
func installedUnitConfigForHome(_ string) (installedUnitConfig, bool, error) {
	return installedUnitConfig{}, false, nil
}

func verifyRunningBinary(ctx context.Context, _ string) error {
	running, err := unitRunning(ctx)
	if err != nil {
		return err
	}
	if !running {
		return errors.New("LaunchAgent is not running after start")
	}
	return nil
}
