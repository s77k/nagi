//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"nagi/internal/config"
)

// 同一个项目根只许一个实例（#139 的闸）。
//
// 此前判"有没有实例在跑"靠 ping 一下端口，超时就换端口另起——于是同一个根
// 跑起两份、共用 data/ 互相覆盖台账。现在用项目根级命名互斥：把手被谁攥着
// 谁就是活实例；进程一死内核自动松手，所以把手本身就是存活证明，没有 PID
// 文件会过期的问题。不同文件夹各有一把，照旧可以并跑。
//
// 这台机器没有 gcc，cgo 不可用——kernel32 走 syscall 直接调。

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW = kernel32.NewProc("CreateMutexW")
	procCloseHandle  = kernel32.NewProc("CloseHandle")
	procReleaseMutex = kernel32.NewProc("ReleaseMutex")
)

// rootMutexName 由项目根派生：大小写折叠（Windows 路径不分区），同名互斥体
// 在 Local\ 名字空间里只此一份。
func rootMutexName() string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(config.Root))))
	return "Local\\nagi.root." + hex.EncodeToString(sum[:8])
}

// claimRoot 尝试攥住项目根。owned=false 表示同根已有实例活着（err 为 nil）。
// 拿到把手的进程要攥到退出——句柄由 heldMutex 存着，不释放；内核在进程退出
// 时统一回收，无需显式清理。
var heldMutex uintptr

func claimRoot() (owned bool, err error) {
	name, err := syscall.UTF16PtrFromString(rootMutexName())
	if err != nil {
		return true, err // 名字造不出来就不拦，回退老的 ping 规则
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return true, callErr // 同上：闸失效时宁可回到老行为，也不挡启动
	}
	if callErr == syscall.ERROR_ALREADY_EXISTS {
		procCloseHandle.Call(h)
		return false, nil
	}
	heldMutex = h
	return true, nil
}

// releaseRoot 松开把手：测试里让同进程第二次 claim 能拿到；relaunch 里让新进程
// 不会在旧进程退场前误判「已有实例」。
func releaseRoot() {
	if heldMutex != 0 {
		procReleaseMutex.Call(heldMutex)
		procCloseHandle.Call(heldMutex)
		heldMutex = 0
	}
}
