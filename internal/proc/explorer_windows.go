//go:build windows

package proc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"nagi/internal/guard"
)

// OpenExplorer opens target in Windows Explorer — selecting the file itself
// when target is a file — and then raises that window to the front.
//
// 为什么需要后半截：nagi 自己没有窗口（windowsgui + 浏览器界面），从这种后台进程
// 里拉起的 explorer.exe 拿不到前台激活权，于是"查看目录"会在浏览器后面静悄悄打开，
// 用户以为没反应。改 Z 序不需要那个权限，所以抬到 HWND_TOP 再尽力抢前台；
// 用户明确不要 always-on-top，不能再用 topmost → not-topmost 那套。
func OpenExplorer(target string) error {
	before := explorerWindows()

	var cmd *exec.Cmd
	if st, err := os.Stat(target); err == nil && !st.IsDir() {
		cmd = exec.Command("explorer.exe", "/select,", target)
	} else {
		cmd = exec.Command("explorer.exe", target)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()

	guard.Go("资源管理器置前", func() { raiseOpenedExplorer(before, target) })
	return nil
}

const (
	swRestore  = 9
	swpNoMove  = 0x0002
	swpNoSize  = 0x0001
	swpShowWin = 0x0040
	hwndTop    = uintptr(0) // HWND_TOP：普通 Z 序最前，不是 always-on-top
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	pEnumWindows         = user32.NewProc("EnumWindows")
	pGetClassName        = user32.NewProc("GetClassNameW")
	pGetWindowText       = user32.NewProc("GetWindowTextW")
	pIsIconic            = user32.NewProc("IsIconic")
	pShowWindow          = user32.NewProc("ShowWindow")
	pSetWindowPos        = user32.NewProc("SetWindowPos")
	pSetForegroundWindow = user32.NewProc("SetForegroundWindow")
)

const explorerClass = "CabinetWClass"

// explorerWindows lists the handles of the Explorer windows currently open.
func explorerWindows() map[uintptr]bool {
	out := map[uintptr]bool{}
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		if className(hwnd) == explorerClass {
			out[hwnd] = true
		}
		return 1
	})
	_, _, _ = pEnumWindows.Call(cb, 0)
	return out
}

// raiseOpenedExplorer waits for the window the launch just created and raises
// it. Explorer delegates window creation to the already-running shell process,
// so the handle only shows up a moment later — hence the poll instead of a
// one-shot look.
func raiseOpenedExplorer(before map[uintptr]bool, target string) {
	dir := target
	if st, err := os.Stat(target); err == nil && !st.IsDir() {
		dir = filepath.Dir(target)
	}
	want := strings.ToLower(filepath.Base(dir))

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, hwnd := range allExplorerWindows() {
			if before[hwnd] {
				continue
			}
			raise(hwnd)
			return
		}
		time.Sleep(80 * time.Millisecond)
	}

	// 没等到新窗口：多半是这个目录本来就开着，Explorer 复用了它。按标题认一下再提，
	// 认不出来就不动 —— 乱提别人的窗口比不提更烦人。
	for _, hwnd := range allExplorerWindows() {
		if strings.Contains(strings.ToLower(windowText(hwnd)), want) {
			raise(hwnd)
			return
		}
	}
}

func allExplorerWindows() []uintptr {
	var out []uintptr
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		if className(hwnd) == explorerClass {
			out = append(out, hwnd)
		}
		return 1
	})
	_, _, _ = pEnumWindows.Call(cb, 0)
	return out
}

// raise 把窗口抬到普通 Z 序最前，再尽力抢一下前台。用户明确不要
// always-on-top：以前用 topmost → not-topmost 的招数，Explorer 会一直压在
// 所有普通窗口上面；现在只抬到 HWND_TOP，点别的窗口它就会让开。
func raise(hwnd uintptr) {
	if iconic, _, _ := pIsIconic.Call(hwnd); iconic != 0 {
		_, _, _ = pShowWindow.Call(hwnd, swRestore)
	}
	flags := uintptr(swpNoMove | swpNoSize | swpShowWin)
	_, _, _ = pSetWindowPos.Call(hwnd, hwndTop, 0, 0, 0, 0, flags)
	_, _, _ = pSetForegroundWindow.Call(hwnd)
}

func className(hwnd uintptr) string {
	buf := make([]uint16, 256)
	n, _, _ := pGetClassName.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func windowText(hwnd uintptr) string {
	buf := make([]uint16, 256)
	n, _, _ := pGetWindowText.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}
