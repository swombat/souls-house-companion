//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32DLL             = windows.NewLazySystemDLL("ole32.dll")
	procCoInitializeEx   = ole32DLL.NewProc("CoInitializeEx")
	procCoUninitialize   = ole32DLL.NewProc("CoUninitialize")
	procCoCreateInstance = ole32DLL.NewProc("CoCreateInstance")
)

var (
	clsidShellLink  = windows.GUID{Data1: 0x00021401, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellLinkW  = windows.GUID{Data1: 0x000214F9, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIPersistFile = windows.GUID{Data1: 0x0000010b, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

type iUnknownVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
}

// IShellLinkW vtable layout (standard Win32 COM ABI, Win95 through Win11).
type iShellLinkWVtbl struct {
	iUnknownVtbl
	GetPath             uintptr
	GetIDList           uintptr
	SetIDList           uintptr
	GetDescription      uintptr
	SetDescription      uintptr
	GetWorkingDirectory uintptr
	SetWorkingDirectory uintptr
	GetArguments        uintptr
	SetArguments        uintptr
	GetHotkey           uintptr
	SetHotkey           uintptr
	GetShowCmd          uintptr
	SetShowCmd          uintptr
	GetIconLocation     uintptr
	SetIconLocation     uintptr
	SetRelativePath     uintptr
	Resolve             uintptr
	SetPath             uintptr
}

// IPersistFile vtable layout.
type iPersistFileVtbl struct {
	iUnknownVtbl
	GetClassID    uintptr
	IsDirty       uintptr
	Load          uintptr
	Save          uintptr
	SaveCompleted uintptr
	GetCurFile    uintptr
}

type shellLinkObj struct {
	vtbl *iShellLinkWVtbl
}

type persistFileObj struct {
	vtbl *iPersistFileVtbl
}

// createShortcut creates a standard Windows .lnk Start Menu shortcut using COM
// IShellLinkW + IPersistFile with zero child processes.
func createShortcut(lnkPath, targetPath, workDir, description string) error {
	hr, _, _ := procCoInitializeEx.Call(0, 0x2) // COINIT_APARTMENTTHREADED
	if hr == 0 || hr == 1 {
		defer procCoUninitialize.Call()
	}

	var sl *shellLinkObj
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidIShellLinkW)),
		uintptr(unsafe.Pointer(&sl)),
	)
	if int32(hr) < 0 || sl == nil {
		return fmt.Errorf("CoCreateInstance(IShellLinkW) failed: 0x%x", hr)
	}
	slVtbl := sl.vtbl
	defer syscall.SyscallN(slVtbl.Release, uintptr(unsafe.Pointer(sl)))

	tPtr, _ := syscall.UTF16PtrFromString(targetPath)
	wPtr, _ := syscall.UTF16PtrFromString(workDir)
	dPtr, _ := syscall.UTF16PtrFromString(description)
	lPtr, _ := syscall.UTF16PtrFromString(lnkPath)

	if hr, _, _ := syscall.SyscallN(slVtbl.SetPath, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(tPtr))); int32(hr) < 0 {
		return fmt.Errorf("IShellLinkW.SetPath failed: 0x%x", hr)
	}
	_, _, _ = syscall.SyscallN(slVtbl.SetWorkingDirectory, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(wPtr)))
	_, _, _ = syscall.SyscallN(slVtbl.SetDescription, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(dPtr)))
	_, _, _ = syscall.SyscallN(slVtbl.SetIconLocation, uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(tPtr)), 0)

	var pf *persistFileObj
	hr, _, _ = syscall.SyscallN(
		slVtbl.QueryInterface,
		uintptr(unsafe.Pointer(sl)),
		uintptr(unsafe.Pointer(&iidIPersistFile)),
		uintptr(unsafe.Pointer(&pf)),
	)
	if int32(hr) < 0 || pf == nil {
		return fmt.Errorf("QueryInterface(IPersistFile) failed: 0x%x", hr)
	}
	pfVtbl := pf.vtbl
	defer syscall.SyscallN(pfVtbl.Release, uintptr(unsafe.Pointer(pf)))

	hr, _, _ = syscall.SyscallN(pfVtbl.Save, uintptr(unsafe.Pointer(pf)), uintptr(unsafe.Pointer(lPtr)), 1)
	if int32(hr) < 0 {
		return fmt.Errorf("IPersistFile.Save failed: 0x%x", hr)
	}
	return nil
}
