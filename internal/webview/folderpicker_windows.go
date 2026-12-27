//go:build windows

package webview

// 系统「选择文件夹」对话框（IFileOpenDialog + FOS_PICKFOLDERS）。
//
// 为什么只能走原生：网页里没有拿到真实磁盘路径的正当办法 —— `<input type=file
// webkitdirectory>` 给的是文件列表而不是目录，而 Wails 的 runtime.js 在我们这种
// "加载外部 URL"的形态下根本不会注入（§21 里拖拽那条是同一个坑）。想要
// "在资源管理器里点一个目录当保存位置"，只有这一条路。
//
// ⚠ 代价写清楚：这个框是系统画的，**不跟界面主题走** —— 与 §21.9 那个"退出确认
// 改成网页自己画"相反的取舍。那里能改是因为只是几句话，这里改不了是因为
// 拿路径必须由 shell 来做。
//
// ⚠ COM 的三条硬规矩，违反了都不会有好认的报错：
//  1. 必须在**同一个 OS 线程**上初始化并调用到底 —— 整段跑在 LockOSThread 的
//     专用 goroutine 里。Go 的调度器会把 goroutine 换线程，STA 套间就散了。
//  2. vtable 槽号错一个，调的就是别人的方法：要么崩，要么静默拿到垃圾。
//     IFileDialog 从 IUnknown 之后数：3 Show / 4 GetResult / 7 SetTitle /
//     9 SetOkButtonLabel / 16 SetOptions；IShellItem 是 5 GetDisplayName。
//  3. COM 对象以 unsafe.Pointer 存，**不要存成 uintptr**：uintptr→Pointer 的来回
//     转换会被 `go vet` 报 possible misuse（第一版就栽在这儿，而项目口径是 vet
//     必须干净）。用 typed 指针算术 *(**[64]uintptr)(obj)[slot] 才过得去。

import (
	"log"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"
	"unsafe"
)

const (
	fosPickFolders     = 0x00000020 // 选目录而不是文件
	fosForceFileSystem = 0x00000040 // 只接受文件系统路径（挡掉 shell 里那些虚拟项）
	fosDontAddToRecent = 0x02000000 // 别往"最近使用"里塞一条

	sigdnFilePathSystem = 0x80058000 // 完整文件系统路径
	clsCtxInProcServer  = 0x1
	coinitSTA           = 0x0 // COINIT_APARTMENTTHREADED
	sOK                 = 0
	sFalse              = 1 // CoInitializeEx：这个线程早就初始化过，也算成

	maxPathUnits = 32767 // UTF-16 单元上限：防着没有结束符时一路读到天上去
)

// vtable 槽号 —— ⚠ 别再"背头文件"，这份顺序对着 vendor 里
// github.com/wailsapp/wails/v3/internal/go-common-file-dialog/cfd/vtblCommon.go 抄。
// 坑在这里：IFileDialog 在 IModalWindow::Show 之后**还有五槽**
// SetFileTypes / SetFileTypeIndex / GetFileTypeIndex / Advise / Unadvise，
// 所以 SetOptions 是 9 而不是 16。11-02 第一版按"Show 之后直接 GetResult"去数，
// 拿 16 调 SetOptions —— 那槽其实是 GetFileName(PWSTR*)，把我自己的 flags
// 0x2000060 当指针写了进去，进程当场 0xc0000005 静默死（GUI 程序没有 stderr）。
const (
	vtblRelease          = 2  // IUnknown
	vtblShow             = 3  // IModalWindow
	vtblSetOptions       = 9  // func(FILEOPENDIALOGOPTIONS)
	vtblGetOptions       = 10 // func(*FILEOPENDIALOGOPTIONS)
	vtblSetTitle         = 17 // func(LPCWSTR)
	vtblSetOkButtonLabel = 18 // func(LPCWSTR)
	vtblGetResult        = 20 // func(**IShellItem)

	vtblShellGetDisplayName = 5 // IShellItem: BindToHandler(3) GetParent(4) GetDisplayName(5)
)

var (
	ole32         = syscall.NewLazyDLL("ole32.dll")
	procCoCreate  = ole32.NewProc("CoCreateInstance")
	procCoInit    = ole32.NewProc("CoInitializeEx")
	procCoUninit  = ole32.NewProc("CoUninitialize")
	procCoMemFree = ole32.NewProc("CoTaskMemFree")

	clsidFileOpen = syscall.GUID{
		Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
	}
	iidFileOpen = syscall.GUID{
		Data1: 0xD57C7288, Data2: 0xD4AD, Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
	}

	// 标题与确认键文案。确认键写「存到这里」而不是默认的「选择文件夹」：
	// 这一行的动作就是定保存位置。
	dialogTitle    = "选一个保存目录"
	dialogOKButton = "存到这里"
)

// comCall 按槽号调用 COM 对象的方法，返回值就是 HRESULT（只拿它判 0）。
// 槽 0/1/2 是 QueryInterface / AddRef / Release。
func comCall(obj unsafe.Pointer, slot uintptr, args ...uintptr) uintptr {
	// obj 指向的是"方法指针数组的指针"（COM 对象的第一项就是 vtable）。
	// 必须两步走：*(**[64]uintptr)(obj)[slot] 会被解析成"给那个双重指针取下标"，
	// 编译不过。
	vtbl := *(**[64]uintptr)(obj)
	fn := vtbl[slot]
	all := append([]uintptr{uintptr(obj)}, args...)
	r, _, _ := syscall.SyscallN(fn, all...)
	return r
}

// PickFolder 弹出系统的目录选择框，父窗口是 nagi 自己的窗口（没开窗口时用桌面）。
// 返回 (路径, 是否真选了)：取消、开不出框、取结果失败都回 ok=false ——
// 界面那边给一句人话就行，手填路径那条输入框一直都在。
func PickFolder() (string, bool) {
	type result struct {
		path string
		ok   bool
	}
	ch := make(chan result, 1)
	go func() {
		// COM/unsafe 指针代码 panic 面不小：无控制台进程里未捕获 panic 会静默
		// 杀死整个进程。这里保留自带的一份 recover（与 guard 包同理），因为还要
		// 在退出前 UnlockOSThread，不能换成通用包装。
		defer func() {
			if r := recover(); r != nil {
				log.Printf("folderpicker goroutine panic：%v\n%s", r, debug.Stack())
			}
		}()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		p, ok := pickFolderHere()
		ch <- result{p, ok}
	}()
	select {
	case r := <-ch:
		return r.path, r.ok
	case <-time.After(30 * time.Minute):
		// 30 分钟是保险丝，不是等待上限：人可能在几十个文件夹里翻，界面上那颗键
		// 写着"在选择框里等…"就够了。真出了意外也不能让 handler 永远挂着。
		log.Printf("目录选择框 30 分钟没回话，界面这边先放手")
		return "", false
	}
}

func pickFolderHere() (string, bool) {
	if hr, _, _ := procCoInit.Call(0, coinitSTA); hr != sOK && hr != sFalse {
		log.Printf("开目录选择框失败：COM 初始化返回 %d", hr)
		return "", false
	}
	defer procCoUninit.Call()

	var dlg unsafe.Pointer
	if hr, _, _ := procCoCreate.Call(
		uintptr(unsafe.Pointer(&clsidFileOpen)), 0, clsCtxInProcServer,
		uintptr(unsafe.Pointer(&iidFileOpen)), uintptr(unsafe.Pointer(&dlg))); hr != sOK || dlg == nil {
		log.Printf("开目录选择框失败：创建 IFileOpenDialog 返回 %d", hr)
		return "", false
	}
	defer comCall(dlg, vtblRelease) // Release

	// **自证槽号**：先用 GetOptions 读一次当前选项。它要求参数是"可写的指针"，
	// 所以槽号对了才返回 S_OK；错了要么报错要么根本不会走到这里 —— 宁可不开这个框，
	// 也绝不再拿一个整数当指针送进 shell（那是要人命的静默崩溃）。
	var curOpts uintptr
	if hr := comCall(dlg, vtblGetOptions, uintptr(unsafe.Pointer(&curOpts))); hr != sOK {
		log.Printf("IFileOpenDialog 的 vtable 槽号对不上（GetOptions 返回 %#x），这个框不开", hr)
		return "", false
	}
	comCall(dlg, vtblSetOptions, curOpts|fosPickFolders|fosForceFileSystem|fosDontAddToRecent)

	// UTF-16 串由 shell 自己复制，调用完就能回收。
	title, err1 := syscall.UTF16PtrFromString(dialogTitle)
	okBtn, err2 := syscall.UTF16PtrFromString(dialogOKButton)
	if err1 != nil || err2 != nil {
		return "", false
	}
	comCall(dlg, vtblSetTitle, uintptr(unsafe.Pointer(title)))
	comCall(dlg, vtblSetOkButtonLabel, uintptr(unsafe.Pointer(okBtn)))

	parent := mainHWND // 没开窗口时是 0，对话框照样出（挂在桌面上）
	if parent != 0 {
		setForeground(parent) // 模态框要在自己窗口前面出来
	}
	if hr := comCall(dlg, vtblShow, parent); hr != sOK { // 取消也走这一条
		return "", false
	}

	var item unsafe.Pointer
	if hr := comCall(dlg, vtblGetResult, uintptr(unsafe.Pointer(&item))); hr != sOK || item == nil {
		log.Printf("目录选好了但取结果失败：%d", hr)
		return "", false
	}
	defer comCall(item, vtblRelease) // IShellItem Release

	var pStr unsafe.Pointer
	if hr := comCall(item, vtblShellGetDisplayName, sigdnFilePathSystem, uintptr(unsafe.Pointer(&pStr))); hr != sOK || pStr == nil {
		log.Printf("目录名取不出来：%d", hr)
		return "", false
	}
	defer procCoMemFree.Call(uintptr(pStr)) // 这块内存是 shell 分配的，必须还

	// 自己按 UTF-16 找结束符：syscall.UTF16ToString 要切片，而这里是裸指针。
	units := (*[maxPathUnits]uint16)(pStr)
	n := 0
	for n < maxPathUnits && units[n] != 0 {
		n++
	}
	if n == 0 {
		return "", false
	}
	return syscall.UTF16ToString(units[:n]), true
}
