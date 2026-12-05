//go:build windows

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var version = "0.1.0-dev"

const (
	appExeName       = "souls-house-companion-app.exe"
	cliExeName       = "souls-house-companion.exe"
	uninstallExeName = "souls-house-companion-uninstall.exe"
	shortcutName     = "souls.house companion.lnk"

	runKeyPath       = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValueName     = "souls.house companion"
	uninstallKeyPath = `Software\Microsoft\Windows\CurrentVersion\Uninstall\souls.house-companion`
)

var (
	user32DLL       = windows.NewLazySystemDLL("user32.dll")
	procMessageBoxW = user32DLL.NewProc("MessageBoxW")
)

func showBox(title, msg string, flags uint32) {
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(msg)
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), uintptr(flags))
}

func installDir() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, "AppData", "Local")
	}
	return filepath.Join(base, "Programs", "souls.house"), nil
}

func startMenuShortcutPath() (string, error) {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		appData = filepath.Join(home, "AppData", "Roaming")
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", shortcutName), nil
}

func main() {
	uninstall := flag.Bool("uninstall", false, "uninstall souls.house companion for the current user")
	silent := flag.Bool("silent", false, "suppress UI message boxes")
	noLaunch := flag.Bool("no-launch", false, "do not launch the companion app after installing")
	flag.Parse()

	var err error
	if *uninstall {
		err = runUninstall()
		if err != nil {
			if !*silent {
				showBox("souls.house companion", "Uninstall failed:\n"+err.Error(), 0x10)
			}
			os.Exit(1)
		}
		if !*silent {
			showBox("souls.house companion", "souls.house companion has been uninstalled.\nYour shared folders were left untouched.", 0x40)
		}
		return
	}

	err = runInstall(!*noLaunch)
	if err != nil {
		if !*silent {
			showBox("souls.house companion", "Installation failed:\n"+err.Error(), 0x10)
		}
		os.Exit(1)
	}
}

func stopRunningApp(dir string) {
	appPath := filepath.Join(dir, appExeName)
	if _, err := os.Stat(appPath); err == nil {
		cmd := exec.Command(appPath, "--quit")
		_ = cmd.Run()
		time.Sleep(300 * time.Millisecond)
	}
}

func writeWithRollback(dest string, payload []byte) error {
	tmp := dest + ".staging"
	if err := os.WriteFile(tmp, payload, 0755); err != nil {
		return err
	}
	prev := dest + ".previous"
	if _, err := os.Stat(dest); err == nil {
		_ = os.Remove(prev)
		if err := os.Rename(dest, prev); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		if _, pErr := os.Stat(prev); pErr == nil {
			_ = os.Rename(prev, dest)
		}
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func copySelf(dest string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if strings.EqualFold(filepath.Clean(self), filepath.Clean(dest)) {
		return nil
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer src.Close()
	data, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	return writeWithRollback(dest, data)
}

func runInstall(launch bool) error {
	if len(embeddedAppExe) == 0 || len(embeddedCLIExe) == 0 {
		return errors.New("installer built without embedded payloads (use scripts/build-windows.sh)")
	}
	dir, err := installDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	stopRunningApp(dir)

	appDest := filepath.Join(dir, appExeName)
	cliDest := filepath.Join(dir, cliExeName)
	uninstDest := filepath.Join(dir, uninstallExeName)

	if err := writeWithRollback(appDest, embeddedAppExe); err != nil {
		return fmt.Errorf("install app: %w", err)
	}
	if err := writeWithRollback(cliDest, embeddedCLIExe); err != nil {
		return fmt.Errorf("install cli: %w", err)
	}
	if err := copySelf(uninstDest); err != nil {
		return fmt.Errorf("install uninstaller: %w", err)
	}

	lnkPath, err := startMenuShortcutPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(lnkPath), 0755); err != nil {
		return err
	}
	if err := createShortcut(lnkPath, appDest, dir, "souls.house companion"); err != nil {
		return fmt.Errorf("create Start Menu shortcut: %w", err)
	}

	// Per-user sign-in startup (offline on sign-out).
	runKey, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open HKCU Run key: %w", err)
	}
	if err := runKey.SetStringValue(runValueName, fmt.Sprintf(`"%s" --autostart`, appDest)); err != nil {
		runKey.Close()
		return fmt.Errorf("write HKCU Run value: %w", err)
	}
	runKey.Close()

	// Per-user Add/Remove Programs uninstall registration.
	uKey, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallKeyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open HKCU Uninstall key: %w", err)
	}
	_ = uKey.SetStringValue("DisplayName", "souls.house companion")
	_ = uKey.SetStringValue("DisplayVersion", version)
	_ = uKey.SetStringValue("Publisher", "souls.house")
	_ = uKey.SetStringValue("InstallLocation", dir)
	_ = uKey.SetStringValue("DisplayIcon", appDest+",0")
	_ = uKey.SetStringValue("UninstallString", fmt.Sprintf(`"%s" --uninstall`, uninstDest))
	_ = uKey.SetStringValue("QuietUninstallString", fmt.Sprintf(`"%s" --uninstall --silent`, uninstDest))
	_ = uKey.SetDWordValue("NoModify", 1)
	_ = uKey.SetDWordValue("NoRepair", 1)
	uKey.Close()

	if launch {
		cmd := exec.Command(appDest)
		cmd.Dir = dir
		_ = cmd.Start()
	}
	return nil
}

func runUninstall() error {
	dir, err := installDir()
	if err != nil {
		return err
	}
	stopRunningApp(dir)

	stateBase := os.Getenv("LOCALAPPDATA")
	if stateBase == "" {
		if home, err := os.UserHomeDir(); err == nil {
			stateBase = filepath.Join(home, "AppData", "Local")
		}
	}
	if stateBase != "" {
		stateDir := filepath.Join(stateBase, "souls.house", "companion")
		if _, err := os.Lstat(filepath.Join(stateDir, "state.json")); err == nil {
			cliPath := filepath.Join(dir, cliExeName)
			if _, err := os.Stat(cliPath); err == nil {
				cmd := exec.Command(cliPath, "uninstall", "--user", "--state-dir", stateDir)
				cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
				if out, err := cmd.CombinedOutput(); err != nil {
					msg := strings.TrimSpace(string(out))
					if msg != "" {
						return fmt.Errorf("revoke device before uninstall: %s", msg)
					}
					return fmt.Errorf("revoke device before uninstall: %w", err)
				}
				_ = os.Remove(filepath.Join(stateDir, "paused"))
				_ = os.Remove(filepath.Join(stateDir, "revoke-pending"))
			}
		}
	}

	if runKey, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE); err == nil {
		_ = runKey.DeleteValue(runValueName)
		runKey.Close()
	}
	_ = registry.DeleteKey(registry.CURRENT_USER, uninstallKeyPath)

	if lnkPath, err := startMenuShortcutPath(); err == nil {
		_ = os.Remove(lnkPath)
	}

	for _, name := range []string{
		appExeName,
		appExeName + ".previous",
		cliExeName,
		cliExeName + ".previous",
		uninstallExeName + ".previous",
	} {
		_ = os.Remove(filepath.Join(dir, name))
	}

	// Schedule deletion of our own uninstaller binary and the empty Programs\souls.house dir
	// after we exit, never touching user shared folders.
	uninstDest := filepath.Join(dir, uninstallExeName)
	if self, err := os.Executable(); err == nil && strings.EqualFold(filepath.Clean(self), filepath.Clean(uninstDest)) {
		cmd := exec.Command("cmd.exe", "/C", fmt.Sprintf(`ping 127.0.0.1 -n 2 > NUL & del /F /Q "%s" & rmdir "%s"`, uninstDest, dir))
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = cmd.Start()
	} else {
		_ = os.Remove(uninstDest)
		_ = os.Remove(dir)
	}
	return nil
}
