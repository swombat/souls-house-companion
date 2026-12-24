//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/swombat/souls-house-companion/internal/client"
	"github.com/swombat/souls-house-companion/internal/volumes"
	"golang.org/x/sys/windows/registry"
)

const (
	winRunKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	winRunValName = "souls.house companion"
)

func idleBeforeServe(state client.State, err error) (bool, error) {
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return state.Uninstalled || state.DeviceID == "" || state.Credential == "", nil
}

func platformDiagnostic(_ error) string { return "" }

func uninstallTrayUnit(_ context.Context, _ string) (string, error) { return "", nil }

func platformServiceSummary() string {
	k, err := registry.OpenKey(registry.CURRENT_USER, winRunKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return "not installed"
	}
	defer k.Close()
	if _, _, err := k.GetStringValue(winRunValName); err != nil {
		return "not installed"
	}
	return "sign-in startup enabled"
}

func userUnitPath(_ string) string { return "" }
func reloadUserManager() error     { return nil }

func addPlatformStatus(status map[string]any) {
	status["platform"] = "windows"
	status["startup"] = platformServiceSummary()
}

func unitRunning(_ context.Context) (bool, error) { return false, nil }

func stopUserUnit(_ context.Context) error { return nil }

func disableUserUnit(_ context.Context, _ string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, winRunKeyPath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(winRunValName); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

func startUserUnit(_ string) error { return nil }

func installUnit(_, _ string) error { return nil }

func prepareProtectedPaths(_, dir, _, exe string) ([]string, error) {
	paths := []string{dir, exe}
	for _, name := range []string{"state.json", volumes.WindowsFoldersFile, "lock", "paused", client.LaterResidentsFile} {
		p := filepath.Join(dir, name)
		if _, err := os.Lstat(p); err == nil {
			paths = append(paths, p)
		}
	}
	return paths, nil
}
