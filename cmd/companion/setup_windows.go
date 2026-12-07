//go:build windows

package main

import (
	"context"

	"golang.org/x/sys/windows"
)

type windowsSetupPlatform struct{}

func newSetupPlatform() setupPlatform { return windowsSetupPlatform{} }

func (windowsSetupPlatform) checkServiceManager(_ context.Context) error { return nil }

func (windowsSetupPlatform) mountSize(mountpoint string) (uint64, bool) {
	u16, err := windows.UTF16PtrFromString(mountpoint)
	if err != nil {
		return 0, false
	}
	var freeAvail, totalBytes, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(u16, &freeAvail, &totalBytes, &totalFree); err != nil {
		return 0, false
	}
	return totalBytes, true
}

func (windowsSetupPlatform) installService(unitPath, stateDir string) error {
	return installUnit(unitPath, stateDir)
}

func (windowsSetupPlatform) startService(unitPath string) error {
	return startUserUnit(unitPath)
}

func (windowsSetupPlatform) detectTrayHost(_ context.Context) (bool, string) {
	return false, "use the souls.house Windows companion app"
}

func (windowsSetupPlatform) installTray(_ context.Context) error {
	return newUserError("companion setup: Linux tray is not used on Windows", nil)
}

func (windowsSetupPlatform) lingerStatus(_ context.Context) (bool, bool, string) {
	return false, false, ""
}

func (windowsSetupPlatform) enableLinger(_ context.Context) error { return nil }
