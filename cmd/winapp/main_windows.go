//go:build windows

package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"fyne.io/systray"
	"github.com/swombat/souls-house-companion/internal/volumes"
	"github.com/swombat/souls-house-companion/internal/winres"
	"golang.org/x/sys/windows"
)

var version = "development"

const (
	singleInstanceMutex = `Local\souls.house.companion.winapp`
	windowClassName     = "SoulsHouseCompanionWindow"

	wmAppShow    = 0x8001 // WM_APP + 1: restore & foreground Status window
	wmAppQuit    = 0x8002 // WM_APP + 2: graceful exit (used by installer/uninstaller)
	wmAppRefresh = 0x8003 // WM_APP + 3: refresh UI controls from state
	wmAppFolder  = 0x8004 // WM_APP + 4: open Choose Folder dialog
)

func defaultStateDir() string {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "souls.house", "companion")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "AppData", "Local", "souls.house", "companion")
}

func main() {
	runtime.LockOSThread()

	autostart := flag.Bool("autostart", false, "start hidden in the system tray")
	quitExisting := flag.Bool("quit", false, "ask any running instance to exit cleanly")
	stateDirFlag := flag.String("state-dir", defaultStateDir(), "companion state directory")
	flag.Parse()

	if *quitExisting {
		signalExistingWindow(wmAppQuit)
		waitForMutexRelease(5 * time.Second)
		return
	}

	mutexName, _ := windows.UTF16PtrFromString(singleInstanceMutex)
	mutexHandle, err := windows.CreateMutex(nil, false, mutexName)
	if err != nil {
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			if mutexHandle != 0 {
				windows.CloseHandle(mutexHandle)
			}
			signalExistingWindow(wmAppShow)
			return
		}
	}
	if mutexHandle != 0 {
		defer windows.CloseHandle(mutexHandle)
	}

	stateDir, err := filepath.Abs(*stateDirFlag)
	if err != nil {
		stateDir = *stateDirFlag
	}
	_ = os.MkdirAll(stateDir, 0700)
	volumes.SetWindowsStateDir(stateDir)

	app := newAppController(stateDir)
	app.startServiceLoop()

	// Start fyne.io/systray in its own goroutine so it owns its tray message loop
	// while the main thread owns the Status/Control Win32 window.
	go func() {
		systray.Run(app.onTrayReady, app.onTrayExit)
	}()

	app.runWindowLoop(!*autostart)
	app.shutdown()
	systray.Quit()
}

func signalExistingWindow(msg uint32) {
	cls, _ := windows.UTF16PtrFromString(windowClassName)
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, uintptr(msg), 0, 0)
	}
}

func waitForMutexRelease(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	mutexName, _ := windows.UTF16PtrFromString(singleInstanceMutex)
	for time.Now().Before(deadline) {
		h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, mutexName)
		if err != nil {
			return
		}
		windows.CloseHandle(h)
		time.Sleep(150 * time.Millisecond)
	}
}

func (a *appController) onTrayReady() {
	a.trayReady.Store(true)
	systray.SetTitle("souls.house companion")
	systray.SetTooltip("souls.house companion")
	systray.SetIcon(winres.RenderMarkICO(winres.MarkDisconnected, true))

	mOpen := systray.AddMenuItem("Open Status", "Show the souls.house companion window")
	mFolder := systray.AddMenuItem("Choose Folder...", "Add a read-only folder to share")
	mPause := systray.AddMenuItem("Pause", "Pause or resume companion connection")
	systray.AddSeparator()
	mQuit := systray.AddMenuItem("Quit", "Disconnect and quit souls.house companion")

	a.mu.Lock()
	a.mPause = mPause
	a.mu.Unlock()
	a.updateTrayVisuals()

	go func() {
		for {
			select {
			case <-mOpen.ClickedCh:
				a.postToWindow(wmAppShow)
			case <-mFolder.ClickedCh:
				a.postToWindow(wmAppFolder)
			case <-mPause.ClickedCh:
				a.togglePause()
			case <-mQuit.ClickedCh:
				a.postToWindow(wmAppQuit)
				return
			case <-a.done:
				return
			}
		}
	}()
}

func (a *appController) onTrayExit() {}

func (a *appController) updateTrayVisuals() {
	if !a.trayReady.Load() {
		return
	}
	status, mark, paired, paused, revokePending := a.snapshotVisualState()
	systray.SetTooltip("souls.house companion — " + status)
	systray.SetIcon(winres.RenderMarkICO(mark, true))
	a.mu.Lock()
	mp := a.mPause
	a.mu.Unlock()
	if mp != nil {
		if !paired || revokePending {
			mp.Disable()
			if revokePending {
				mp.SetTitle("Paused")
			} else {
				mp.SetTitle("Pause")
			}
		} else {
			mp.Enable()
			if paused {
				mp.SetTitle("Resume")
			} else {
				mp.SetTitle("Pause")
			}
		}
	}
}

func openURLInBrowser(rawURL string) {
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(rawURL)
	_, _, _ = procShellExecuteW.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
}

func (a *appController) startPairingAsync(houseURL string) {
	go func() {
		ctx, cancel := context.WithTimeout(a.rootCtx, 16*time.Minute)
		defer cancel()
		a.runPairingFlow(ctx, houseURL)
	}()
}
