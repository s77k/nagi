//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	modshell32          = syscall.NewLazyDLL("shell32.dll")
	moduser32           = syscall.NewLazyDLL("user32.dll")
	procShellExecuteExW = modshell32.NewProc("ShellExecuteExW")
	procMessageBoxW     = moduser32.NewProc("MessageBoxW")
)

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	swShowNormal          = 1
	mbIconWarning         = 0x00000030
	mbSetForeground       = 0x00010000
)

type shellExecuteInfo struct {
	cbSize       uint32
	fMask        uint32
	hwnd         uintptr
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     uintptr
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    uintptr
	dwHotKey     uint32
	hIcon        uintptr
	hProcess     syscall.Handle
}

// launch hands the URL to the default browser. Unlike rundll32, ShellExecuteExW
// returns the real error (a Low-integrity process gets "access denied").
func launch(pageURL string) error {
	file, err := syscall.UTF16PtrFromString(pageURL)
	if err != nil {
		return err
	}
	sei := shellExecuteInfo{
		fMask:  seeMaskNoCloseProcess | seeMaskNoAsync,
		lpFile: file,
		nShow:  swShowNormal,
	}
	sei.cbSize = uint32(unsafe.Sizeof(sei))
	r, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return callErr
		}
		return syscall.EINVAL
	}
	if sei.hProcess != 0 {
		syscall.CloseHandle(sei.hProcess)
	}
	return nil
}

func notifyOpenFailure(pageURL string, cause error) {
	text := fmt.Sprintf("没能自动打开浏览器。\n\n请手动把这个地址复制到浏览器：\n%s\n\n（%v）", pageURL, cause)
	t, _ := syscall.UTF16PtrFromString(text)
	c, _ := syscall.UTF16PtrFromString("nagi")
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), mbIconWarning|mbSetForeground)
}
