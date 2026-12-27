//go:build windows

package proc

import (
	"syscall"
	"unsafe"
)

// 用系统自己的表把 ANSI 码页的字节换成 UTF-16，再由 UTF16ToString 编成 UTF-8。
// 自己内置一张 GBK/CP932 映射表要几十 KB，而且换一台机器码页就变了 —— 问
// kernel32 才是"这台机器认为这些字节是什么"的权威来源。
//
// CP_ACP(0) 而不是控制台输出码页：Python 在非 tty 上写的是 locale 编码，
// 也就是 ANSI 码页；实测本机那个 `’` 正是 GBK 的 a1 af。
var (
	kernel32Text                = syscall.NewLazyDLL("kernel32.dll")
	procMultiByteToWideCharText = kernel32Text.NewProc("MultiByteToWideChar")
)

const cpACP = 0

// decodeNative 转一段字节码文本。长度查询与转换都失败时回 ok=false，
// 调用方保留原样。
func decodeNative(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	src := unsafe.StringData(s)
	n, _, _ := procMultiByteToWideCharText.Call(
		uintptr(cpACP), 0, uintptr(unsafe.Pointer(src)), uintptr(len(s)), 0, 0)
	if n == 0 || n > 1<<24 {
		return "", false
	}
	buf := make([]uint16, n)
	n2, _, _ := procMultiByteToWideCharText.Call(
		uintptr(cpACP), 0, uintptr(unsafe.Pointer(src)), uintptr(len(s)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n2 == 0 {
		return "", false
	}
	return syscall.UTF16ToString(buf[:n2]), true
}
