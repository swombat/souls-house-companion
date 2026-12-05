//go:build windows

package main

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"github.com/swombat/souls-house-companion/internal/volumes"
	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	ole32    = windows.NewLazySystemDLL("ole32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW     = user32.NewProc("RegisterClassExW")
	procCreateWindowExW      = user32.NewProc("CreateWindowExW")
	procDefWindowProcW       = user32.NewProc("DefWindowProcW")
	procShowWindow           = user32.NewProc("ShowWindow")
	procUpdateWindow         = user32.NewProc("UpdateWindow")
	procSetForegroundWindow  = user32.NewProc("SetForegroundWindow")
	procGetMessageW          = user32.NewProc("GetMessageW")
	procTranslateMessage     = user32.NewProc("TranslateMessage")
	procDispatchMessageW     = user32.NewProc("DispatchMessageW")
	procPostQuitMessage      = user32.NewProc("PostQuitMessage")
	procPostMessageW         = user32.NewProc("PostMessageW")
	procSendMessageW         = user32.NewProc("SendMessageW")
	procFindWindowW          = user32.NewProc("FindWindowW")
	procSetWindowTextW       = user32.NewProc("SetWindowTextW")
	procGetWindowTextW       = user32.NewProc("GetWindowTextW")
	procEnableWindow         = user32.NewProc("EnableWindow")
	procDestroyWindow        = user32.NewProc("DestroyWindow")
	procMessageBoxW          = user32.NewProc("MessageBoxW")
	procLoadCursorW          = user32.NewProc("LoadCursorW")
	procLoadIconW            = user32.NewProc("LoadIconW")
	procCreateFontW          = gdi32.NewProc("CreateFontW")
	procGetModuleHandleW     = kernel32.NewProc("GetModuleHandleW")
	procShellExecuteW        = shell32.NewProc("ShellExecuteW")
	procSHBrowseForFolderW   = shell32.NewProc("SHBrowseForFolderW")
	procSHGetPathFromIDListW = shell32.NewProc("SHGetPathFromIDListW")
	procCoInitializeEx       = ole32.NewProc("CoInitializeEx")
	procCoTaskMemFree        = ole32.NewProc("CoTaskMemFree")
)

const (
	wsOverlappedWindow = 0x00CF0000
	wsVisible          = 0x10000000
	wsChild            = 0x40000000
	wsTabStop          = 0x00010000
	wsBorder           = 0x00800000
	wsVScroll          = 0x00200000
	wsExClientEdge     = 0x00000200
	lbsNotify          = 0x0001
	esAutoHScroll      = 0x0080

	swHide    = 0
	swShow    = 5
	swRestore = 9

	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmSetFont         = 0x0030
	wmCommand         = 0x0111

	lbAddString    = 0x0180
	lbResetContent = 0x0184
	lbGetCurSel    = 0x0188

	idChooseFolder = 101
	idRemoveFolder = 102
	idHouseURL     = 103
	idPairBtn      = 104
	idOpenBrowser  = 105
	idPauseBtn     = 106
	idDisconnect   = 107
	idQuitBtn      = 108
	idFolderList   = 109

	bifReturnOnlyFSDirs = 0x0001
	bifNewDialogStyle   = 0x0040
	coinitApartment     = 0x2
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type msgStruct struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
}

type browseInfoW struct {
	hwndOwner      uintptr
	pidlRoot       uintptr
	pszDisplayName *uint16
	lpszTitle      *uint16
	ulFlags        uint32
	lpfn           uintptr
	lParam         uintptr
	iImage         int32
}

var globalApp *appController

type windowControls struct {
	lblStatus   uintptr
	listFolders uintptr
	editURL     uintptr
	lblPair     uintptr
	btnPair     uintptr
	btnBrowser  uintptr
	btnPause    uintptr
	btnDisconn  uintptr
	font        uintptr
	boldFont    uintptr
}

var ui windowControls

func (a *appController) postToWindow(msg uint32) {
	a.mu.Lock()
	h := a.hwnd
	a.mu.Unlock()
	if h != 0 {
		_, _, _ = procPostMessageW.Call(h, uintptr(msg), 0, 0)
	}
}

func (a *appController) runWindowLoop(showInitially bool) {
	globalApp = a
	_, _, _ = procCoInitializeEx.Call(0, coinitApartment)

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := syscall.UTF16PtrFromString(windowClassName)
	cursor, _, _ := procLoadCursorW.Call(0, 32512) // IDC_ARROW
	icon, _, _ := procLoadIconW.Call(hInst, 1)     // RT_GROUP_ICON ID 1

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   syscall.NewCallback(wndProc),
		hInstance:     hInst,
		hIcon:         icon,
		hCursor:       cursor,
		hbrBackground: 6, // COLOR_WINDOW + 1
		lpszClassName: clsName,
		hIconSm:       icon,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	title, _ := syscall.UTF16PtrFromString("souls.house companion (" + version + ")")
	style := uint32(wsOverlappedWindow &^ 0x00040000 &^ 0x00010000) // fixed-size window
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(title)),
		uintptr(style),
		140, 120, 620, 470,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return
	}
	a.mu.Lock()
	a.hwnd = hwnd
	a.mu.Unlock()

	createChildControls(hwnd, hInst)
	a.refreshWindowControls()

	if showInitially {
		_, _, _ = procShowWindow.Call(hwnd, swShow)
		_, _, _ = procUpdateWindow.Call(hwnd)
		_, _, _ = procSetForegroundWindow.Call(hwnd)
	}

	var m msgStruct
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func createFont(height int32, weight int32) uintptr {
	face, _ := syscall.UTF16PtrFromString("Segoe UI")
	f, _, _ := procCreateFontW.Call(
		uintptr(height), 0, 0, 0, uintptr(weight),
		0, 0, 0, 1, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(face)),
	)
	return f
}

func createControl(parent, hInst uintptr, class, text string, style, exStyle uint32, x, y, w, h int32, id uintptr, font uintptr) uintptr {
	c, _ := syscall.UTF16PtrFromString(class)
	t, _ := syscall.UTF16PtrFromString(text)
	ctrl, _, _ := procCreateWindowExW.Call(
		uintptr(exStyle),
		uintptr(unsafe.Pointer(c)),
		uintptr(unsafe.Pointer(t)),
		uintptr(wsChild|wsVisible|style),
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		parent, id, hInst, 0,
	)
	if font != 0 && ctrl != 0 {
		_, _, _ = procSendMessageW.Call(ctrl, wmSetFont, font, 1)
	}
	return ctrl
}

func createChildControls(hwnd, hInst uintptr) {
	ui.font = createFont(-14, 400)
	ui.boldFont = createFont(-18, 600)

	createControl(hwnd, hInst, "STATIC", "souls.house companion", 0, 0, 20, 16, 560, 26, 0, ui.boldFont)
	ui.lblStatus = createControl(hwnd, hInst, "STATIC", "", 0, 0, 20, 48, 560, 24, 0, ui.font)

	createControl(hwnd, hInst, "STATIC", "Shared folders (read-only):", 0, 0, 20, 82, 320, 20, 0, ui.font)
	ui.listFolders = createControl(hwnd, hInst, "LISTBOX", "", wsBorder|wsVScroll|lbsNotify|wsTabStop, wsExClientEdge, 20, 106, 560, 110, idFolderList, ui.font)

	createControl(hwnd, hInst, "BUTTON", "Choose Folder...", wsTabStop, 0, 20, 224, 140, 30, idChooseFolder, ui.font)
	createControl(hwnd, hInst, "BUTTON", "Remove Selected", wsTabStop, 0, 170, 224, 140, 30, idRemoveFolder, ui.font)

	createControl(hwnd, hInst, "STATIC", "House URL:", 0, 0, 20, 270, 90, 22, 0, ui.font)
	ui.editURL = createControl(hwnd, hInst, "EDIT", "https://souls.house", wsBorder|esAutoHScroll|wsTabStop, wsExClientEdge, 110, 268, 320, 26, idHouseURL, ui.font)
	ui.btnPair = createControl(hwnd, hInst, "BUTTON", "Pair with house", wsTabStop, 0, 440, 266, 140, 30, idPairBtn, ui.font)

	ui.lblPair = createControl(hwnd, hInst, "STATIC", "", 0, 0, 20, 306, 410, 42, 0, ui.font)
	ui.btnBrowser = createControl(hwnd, hInst, "BUTTON", "Open in browser", wsTabStop, 0, 440, 308, 140, 30, idOpenBrowser, ui.font)

	ui.btnPause = createControl(hwnd, hInst, "BUTTON", "Pause", wsTabStop, 0, 20, 372, 120, 32, idPauseBtn, ui.font)
	ui.btnDisconn = createControl(hwnd, hInst, "BUTTON", "Disconnect", wsTabStop, 0, 152, 372, 150, 32, idDisconnect, ui.font)
	createControl(hwnd, hInst, "BUTTON", "Quit", wsTabStop, 0, 460, 372, 120, 32, idQuitBtn, ui.font)
}

func setText(hwnd uintptr, s string) {
	if hwnd == 0 {
		return
	}
	p, _ := syscall.UTF16PtrFromString(s)
	_, _, _ = procSetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(p)))
}

func getText(hwnd uintptr) string {
	buf := make([]uint16, 512)
	_, _, _ = procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf)
}

func setEnabled(hwnd uintptr, on bool) {
	if hwnd == 0 {
		return
	}
	var v uintptr
	if on {
		v = 1
	}
	_, _, _ = procEnableWindow.Call(hwnd, v)
}

func (a *appController) refreshWindowControls() {
	a.mu.Lock()
	status := a.statusText
	folders := append([]volumes.WindowsFolder(nil), a.folders...)
	pairStatus := a.pairStatus
	pairURL := a.pairURL
	pairing := a.pairing
	paired := a.paired
	paused := a.paused
	revokePending := a.revokePending
	disconnecting := a.disconnecting
	houseURL := a.houseURL
	a.mu.Unlock()

	setText(ui.lblStatus, status)
	if getText(ui.editURL) == "" && houseURL != "" {
		setText(ui.editURL, houseURL)
	}
	_, _, _ = procSendMessageW.Call(ui.listFolders, lbResetContent, 0, 0)
	for _, f := range folders {
		p, _ := syscall.UTF16PtrFromString(f.Path)
		_, _, _ = procSendMessageW.Call(ui.listFolders, lbAddString, 0, uintptr(unsafe.Pointer(p)))
	}
	setText(ui.lblPair, pairStatus)
	setEnabled(ui.editURL, !paired && !pairing)
	setEnabled(ui.btnPair, !paired && !pairing && !revokePending && len(folders) > 0)
	setEnabled(ui.btnBrowser, pairURL != "")
	setEnabled(ui.btnPause, paired && !revokePending)
	setEnabled(ui.btnDisconn, paired && !disconnecting)
	if revokePending {
		setText(ui.btnPause, "Paused")
	} else if paused {
		setText(ui.btnPause, "Resume")
	} else {
		setText(ui.btnPause, "Pause")
	}
	if disconnecting {
		setText(ui.btnDisconn, "Disconnecting...")
	} else if revokePending {
		setText(ui.btnDisconn, "Retry Disconnect")
	} else {
		setText(ui.btnDisconn, "Disconnect")
	}
}

func browseForFolder(hwnd uintptr) (string, bool) {
	title, _ := syscall.UTF16PtrFromString("Choose a folder to share (read-only) with souls.house")
	var display [260]uint16
	bi := browseInfoW{
		hwndOwner:      hwnd,
		pszDisplayName: &display[0],
		lpszTitle:      title,
		ulFlags:        bifReturnOnlyFSDirs | bifNewDialogStyle,
	}
	pidl, _, _ := procSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return "", false
	}
	defer procCoTaskMemFree.Call(pidl)
	var pathBuf [1024]uint16
	ok, _, _ := procSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&pathBuf[0])))
	if ok == 0 {
		return "", false
	}
	return syscall.UTF16ToString(pathBuf[:]), true
}

func showErrorBox(hwnd uintptr, msg string) {
	t, _ := syscall.UTF16PtrFromString("souls.house companion")
	m, _ := syscall.UTF16PtrFromString(msg)
	_, _, _ = procMessageBoxW.Call(hwnd, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x10)
}

func wndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	a := globalApp
	switch msg {
	case wmAppShow:
		a.reloadDiskState()
		a.refreshWindowControls()
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
		_, _, _ = procSetForegroundWindow.Call(hwnd)
		return 0
	case wmAppRefresh:
		a.refreshWindowControls()
		return 0
	case wmAppFolder:
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
		_, _, _ = procSetForegroundWindow.Call(hwnd)
		if chosen, ok := browseForFolder(hwnd); ok {
			if err := a.addFolder(chosen); err != nil {
				showErrorBox(hwnd, fmt.Sprintf("Cannot share folder: %v", err))
			}
		}
		return 0
	case wmAppQuit:
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmClose:
		// Hide to system tray rather than quitting; Start Menu re-open brings it back.
		_, _, _ = procShowWindow.Call(hwnd, swHide)
		return 0
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wParam != 0 {
			a.shutdown()
			_, _, _ = procDestroyWindow.Call(hwnd)
		}
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	case wmCommand:
		ctrlID := wParam & 0xFFFF
		switch ctrlID {
		case idChooseFolder:
			if chosen, ok := browseForFolder(hwnd); ok {
				if err := a.addFolder(chosen); err != nil {
					showErrorBox(hwnd, fmt.Sprintf("Cannot share folder: %v", err))
				}
			}
		case idRemoveFolder:
			idx, _, _ := procSendMessageW.Call(ui.listFolders, lbGetCurSel, 0, 0)
			if int32(idx) >= 0 {
				_ = a.removeFolder(int(idx))
			}
		case idPairBtn:
			url := strings.TrimSpace(getText(ui.editURL))
			if url == "" {
				url = "https://souls.house"
			}
			a.startPairingAsync(url)
		case idOpenBrowser:
			a.mu.Lock()
			u := a.pairURL
			a.mu.Unlock()
			if u != "" {
				openURLInBrowser(u)
			}
		case idPauseBtn:
			go a.togglePause()
		case idDisconnect:
			go a.disconnect()
		case idQuitBtn:
			_, _, _ = procDestroyWindow.Call(hwnd)
		}
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}
