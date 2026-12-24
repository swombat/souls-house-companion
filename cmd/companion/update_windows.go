//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

func defaultInstallDir(home string) string {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "Programs", "souls.house")
	}
	return filepath.Join(home, "AppData", "Local", "Programs", "souls.house")
}

func releaseAssetName(_ string) (string, error) {
	return "", errors.New("self-update CLI is currently Linux-only; on Windows, run the latest souls.house companion installer")
}

func downloadAssetName(string) (string, error) {
	return "", errors.New("--download is only for the Mac app")
}

func restartTrayUnit(_ context.Context) error { return nil }

func installedUnitConfigForHome(_ string) (installedUnitConfig, bool, error) {
	return installedUnitConfig{}, false, nil
}

func verifyRunningBinary(_ context.Context, _ string) error { return nil }
