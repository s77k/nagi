//go:build windows

// Package webview 是独立窗口的宿主层。
//
// 2026-11-01 起窗口由 **Wails v3** 创建（Frameless + 合成层承载 + 非客户区支持），
// hwnd 到手后再用 Win32 子类化补齐：托盘、窗口几何记忆、× 语义。
// 之前用的是 jchv/go-webview2（子 HWND 承载），它的限制是"无边框"与
// "原生拖拽/贴边分屏"只能二选一 —— Wails 的合成层承载把这件事件同时做到了。
//
// 职责仍刻意收窄：开一个装着 http://127.0.0.1:{port} 的原生窗口，仅此而已。
// 前端与后端的通信本来就是 HTTP+SSE，窗口只是又一个"视图"——因此前端
// 零改动、engine 零改动，这里的任何失败都回落默认浏览器，绝不影响下载主链路。
package webview

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"

	"nagi/internal/config"
	"nagi/internal/guard"
)

// 进程级 DPI 感知（Per-Monitor V2）：不设的话高分屏上 DWM 把整个窗口位图
// 拉伸——文字和图标全糊（10-31 用户实报"窗口很糊图标也很糊"）。Wails/Nonoka
// 启动时都设同一项。必须在任何窗口创建之前生效，所以放在包初始化里。
const dpiAwarenessContextPerMonitorV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4

func init() {
	procSetProcessDpiAwarenessContext.Call(dpiAwarenessContextPerMonitorV2)
}

// Options 是打开窗口的全部可调项。StatePath 非空时启用窗口位置/大小记忆（W3）。
type Options struct {
	URL       string
	Title     string
	DataPath  string // WebView2 的用户数据目录（应指向便携目录内，theme 才能持久）
	StatePath string // 窗口位置/大小记忆文件
	MinWidth  int
	MinHeight int
	// OnQuit：用户在 × 确认框/托盘菜单里选了「真退出」时调用。宿主应走
	// 与 /api/quit 完全相同的收尾（停任务→清碎片→杀通道窗口→进程结束）。
	// 前后台一体：选了退出就没有任何后台残留。
	// mode = 素材口径（keep 保留未完成片段 / delete 一并清掉）。
	// 原生这条路（Alt+F4、任务栏、托盘菜单）只会传 keep —— 它没有「删素材」
	// 这个选项，不能替人决定删；要删就走网页那个框，那里有得选。
	OnQuit func(mode string)
}

type savedFile struct {
	Width  int `json:"w"`
	Height int `json:"h"`
	X      int `json:"x"`
	Y      int `json:"y"`
	Max    bool
	// CloseAction：× 的记住的偏好。""=每次问（默认），"quit"=直接真退出，"tray"=收托盘。
	CloseAction string `json:"close_action,omitempty"`
}

// Available 报告本机是否装了 WebView2 运行时。Win11 预装；缺失时调用方应
// 回落默认浏览器（W6）。
// Wails v3 自带 WebView2 的引导与失败提示，不需要我们再查版本。
func Available() bool { return true }

// Open 打开独立窗口并**永不返回**（进程退出由 startQuit → quitHook 负责）。
//
// 窗口交给 Wails v3：Frameless（无边框）+ WebView2CompositionHosting（合成层
// 承载）+ NonClientRegionSupport（非客户区支持）。这三项合起来，才是"整个窗口
// 都是界面"与"拖拽/贴边分屏仍是原生行为"能同时成立的唯一办法 ——
// 之前用的 jchv/go-webview2 是子 HWND 承载，这两件事只能二选一。
//
// 拿到 hwnd 之后，托盘、几何记忆、× 语义**继续走原来那套 Win32**：它们都是
// 真机验过的，而且 Wails 不提供托盘，没必要重写。
func Open(opts Options) (ok bool) {
	// Wails 起不来（比如 WebView2 运行时缺失）时别把服务一起拖死：收住 panic、
	// 返回 false，让调用方回落默认浏览器 —— 下载主链路照跑。
	defer func() {
		if r := recover(); r != nil {
			log.Printf("Wails 窗口创建失败（%v），回落默认浏览器", r)
			ok = false
		}
	}()
	w, h, x, y, max := restoreState(opts.StatePath)
	// 服务先于窗口起来（main.go 里 Open 在 srv 之后），所以这一行可能和已在跑的
	// /api/close-action 撞上 —— 走同一个加锁的口。
	setCloseAction(loadCloseAction(opts.StatePath))
	quitHook = opts.OnQuit

	app := application.New(application.Options{
		Name:        opts.Title,
		Description: opts.Title,
		Windows: application.WindowsOptions{
			WebviewUserDataPath: opts.DataPath,
		},
	})
	winOpts := application.WebviewWindowOptions{
		Name:  "main",
		Title: opts.Title,
		// Nonoka 默认 1180×760（它的主区没有侧栏），我们左边常驻 236px，
		// 所以按他说的"比它小一点"取 1120×720 —— 主区约 884px，够放两栏。
		// 这是**逻辑**尺寸，按 systemScale() 放大成物理像素：DPI 感知的窗口
		// 不放大，在缩放屏上开出来就会明显偏小。
		// ⚠ Wails 的 Width/Height 是**逻辑**单位，它内部会按显示器 DPI 再乘一次
		// （windows 实现里就有 scaleFactor = dpi/96）。所以这里**绝不能**再乘
		// systemScale() —— 乘了就是双重放大，11-01 实测开出来大得离谱。
		// 反过来，恢复记忆时要除回来：state 里存的是 GetWindowRect 读到的
		// **物理**像素，交给 Wails 之前得换算成逻辑值。
		Width:    firstNonZero(physicalToLogical(w, systemScale()), 1120),
		Height:   firstNonZero(physicalToLogical(h, systemScale()), 720),
		MinWidth: opts.MinWidth, MinHeight: opts.MinHeight,
		URL:       opts.URL,
		Frameless: true,
		// 窗口底色必须给：拖边调整大小、或者 WebView 还没铺满的那一瞬间，
		// 露出来的就是这一层。留默认的黑，边框上就是一道黑边（11-01 实测）。
		BackgroundType:   application.BackgroundTypeSolid,
		BackgroundColour: windowBg(false),
		Windows: application.WindowsWindow{
			NonClientRegionSupport:     true,
			WebView2CompositionHosting: true,
		},
	}
	if w == 0 {
		winOpts.InitialPosition = application.WindowCentered
	}
	win := app.Window.NewWithOptions(winOpts)
	wailsApp = app
	wailsWin = win
	// 能走到这里就说明确实进了独立窗口模式（而不是回落到浏览器）。
	// 前端拿这个信号来决定「只跟窗口有关」的控件该不该露出来 —— 最典型的就是
	// 设置页那个「退出后台程序」：窗口模式下关掉窗口就是退出，它是多余的；
	// 浏览器回落模式下关标签页不算退出，它是唯一出路。
	inWindow = true

	// ⚠ Wails 是**懒创建**的：NewWithOptions（甚至 Show）之后 HWND 仍可能是 0 ——
	// 11-01 的日志里真的打出过"拿不到窗口句柄"，紧随其后才出现
	// "[WebView2] Environment created successfully"。窗口要等 Run() 里的消息泵
	// 转起来才真正建出来，而 Run() 是阻塞的，所以不能在这儿干等。
	//
	// 拿不到句柄的后果很重且**静默**：托盘、几何记忆、× 语义、顶栏拖拽全都是
	// 挂在这个句柄上的 Win32 子类化，缺了它们不报错、窗口照常能用，事后极难查
	// （"拖不动窗口"就是这么来的）。所以这里改成后台轮询，等窗口出现再挂。
	hwnd := uintptr(win.NativeWindow())
	if hwnd == 0 {
		win.Show()
		hwnd = uintptr(win.NativeWindow())
	}
	if hwnd != 0 {
		hookWindow(hwnd, opts.StatePath)
	} else {
		// 懒创建时下面的 SetPosition/Maximise 会打在 hwnd=0 上被 Wails 忽略，
		// 位置与最大化状态要等句柄出现后再补一次。
		guard.Go("等窗口出现", func() { waitForWindow(opts, x, y, max) })
	}
	if x != 0 || y != 0 {
		// ⚠ restoreState 读到的是 GetWindowRect 的**物理**像素，而 Wails 的
		// SetPosition 收的是 DIP（逻辑）—— 它的 setBounds 内部还会再做一次
		// DipToPhysicalRect。直接把物理坐标喂进去就是双重缩放：150% 屏上窗口
		// 会往右下偏出一大截。与 11-01 修掉的「尺寸双重缩放」是同一个坑，
		// 当时只改了 Width/Height，漏了位置。
		s := windowScale(hwnd)
		win.SetPosition(physicalToLogical(x, s), physicalToLogical(y, s))
	}
	if max {
		win.Maximise()
	}
	app.Run() // 阻塞；真正的退出由 startQuit → quitHook → srv.QuitNow → os.Exit，回不到这里
	// app.Run 返回只可能是消息泵意外结束（宿主异常、窗口被外部强制销毁）。
	// 以前这里无条件 return true，调用方 main 收到后又直接 return —— 于是窗口
	// 一异常关闭，进程连日志、退出收尾都不做就静默消失，正在下载的任务、.part
	// 碎片、浏览器通道全留在盘上，正是"进程无缘无故断开"最难查的一种。
	// 打日志，让调用方走与 /api/quit 相同的完整收尾。
	log.Printf("窗口消息泵意外结束（app.Run 返回），按退出收尾，避免进程静默消失")
	return true
}

// FocusExisting 把 nagi 窗口调回前台（W5：再次启动=唤起）。隐藏态也找得到
// （FindWindow 认隐藏窗口），恢复+置前台。找不到回 false。
func FocusExisting(title string) bool {
	hwnd := findWindowByPrefix(title)
	if hwnd == 0 {
		return false
	}
	// 最小化过的情形必须单独发 SW_RESTORE：SW_SHOWNA 只把窗口"按当前状态显示"，
	// 而当前状态就是最小化 —— 11-02 实测到的正是这个：收进托盘后双击能出来，
	// 最小化之后双击不出来。
	// ⚠ 不能不分情况一律 SW_RESTORE：那会顺手把**最大化**的窗口也还原掉
	//（IsIconic 只在最小化时为真，所以最大化进不到这一支，状态不会丢）。
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		showWindow(hwnd, 9) // SW_RESTORE
	} else {
		showWindow(hwnd, 8) // SW_SHOWNA：显示但不抢激活
	}
	setForeground(hwnd)
	return true
}

// ---------- 子类化：W3/W4 的钩子 ----------

var (
	user32                            = syscall.NewLazyDLL("user32.dll")
	kernel32                          = syscall.NewLazyDLL("kernel32.dll")
	shell32                           = syscall.NewLazyDLL("shell32.dll")
	procGetWindowLongPtrW             = user32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW             = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW               = user32.NewProc("CallWindowProcW")
	procGetWindowRect                 = user32.NewProc("GetWindowRect")
	procIsZoomed                      = user32.NewProc("IsZoomed")
	procIsIconic                      = user32.NewProc("IsIconic")
	procIsWindowVisible               = user32.NewProc("IsWindowVisible")
	procRegisterWindowMessageW        = user32.NewProc("RegisterWindowMessageW")
	procShowWindow                    = user32.NewProc("ShowWindow")
	procEnumWindows                   = user32.NewProc("EnumWindows")
	procGetWindowTextW                = user32.NewProc("GetWindowTextW")
	procMessageBoxW                   = user32.NewProc("MessageBoxW")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procLoadImageW                    = user32.NewProc("LoadImageW")
	procGetModuleHandleW              = kernel32.NewProc("GetModuleHandleW")
	procGetCursorPos                  = user32.NewProc("GetCursorPos")
	procCreatePopupMenu               = user32.NewProc("CreatePopupMenu")
	procAppendMenuW                   = user32.NewProc("AppendMenuW")
	procTrackPopupMenu                = user32.NewProc("TrackPopupMenu")
	procDestroyMenu                   = user32.NewProc("DestroyMenu")
	procCreateActCtxW                 = kernel32.NewProc("CreateActCtxW")
	procActivateActCtx                = kernel32.NewProc("ActivateActCtx")
	procPostQuitMessage               = user32.NewProc("PostQuitMessage")
	procOpenProcess                   = kernel32.NewProc("OpenProcess")
	procQueryFullProcessImageNameW    = kernel32.NewProc("QueryFullProcessImageNameW")
	procCloseHandle                   = kernel32.NewProc("CloseHandle")
	procShellNotifyIcon               = shell32.NewProc("Shell_NotifyIconW")
	procSetForegroundW                = user32.NewProc("SetForegroundWindow")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetDpiForSystem               = user32.NewProc("GetDpiForSystem")
	procScreenToClient                = user32.NewProc("ScreenToClient")
	procGetClientRect                 = user32.NewProc("GetClientRect")
	procGetDpiForWindow               = user32.NewProc("GetDpiForWindow")
	procGetSystemMetricsForDpi        = user32.NewProc("GetSystemMetricsForDpi")
)

const (
	gwlpWndProc = ^uintptr(3) // GWLP_WNDPROC (-4)
	wmClose     = 0x0010
	wmSize      = 0x0005
	wmMove      = 0x0003
	// 拖动/缩放循环的进出（WM_ENTERSIZEMOVE / WM_EXITSIZEMOVE）：循环期间
	// WM_SIZE/WM_MOVE 每像素一对地来，几何写盘要收拢到循环结束时一次做完。
	wmEnterSizeMove = 0x0241
	wmExitSizeMove  = 0x0232
	wmApp           = 0x8000 // WM_APP：托盘图标回调用 WM_APP+1
	wmLbuttonup     = 0x0202
	wmRbuttonup     = 0x0205
	swHide          = 0
	swShowCurrent   = 5 // SW_SHOW：按当前大小/位置显示，隐藏前最大化过的不被还原
	// 托盘菜单项 ID（TPM_RETURNCMD 直接返回，不走 WM_COMMAND）
	trayMenuOpen = 1
	trayMenuQuit = 2
	// 真无边框：整个窗口都归页面，这样"窗口"和"界面"才是同一块东西 ——
	// 给系统标题栏染色做不到这一点（那条区域始终是系统画的、页面占不进去）。
	// 拖拽：把 HTCAPTION 交给 Windows。lParam 必须是光标的**屏幕**坐标，
	// 传 0 的话 Windows 算不出拖动起点。
	htCaption     = 2
	htBottomRight = 17 // HTBOTTOMRIGHT：右下角拉伸，与拖拽同一个机制
	// 无边框之后"哪块能拖"只能自己回答：窗口过程里接 WM_NCHITTEST，
	// 命中顶栏就回 HTCAPTION，Windows 便自己接管拖动与贴边分屏。
	wmNcHitTest       = 0x0084
	wmNcLButtonDblClk = 0x00A3
	// 可拉伸边框的八个方向：无边框窗口没有系统边框，得自己回答这些值，
	// 否则拖边缘就只会拖窗口（或什么都不发生）。
	htLeft       = 10
	htRight      = 11
	htTop        = 12
	htTopLeft    = 13
	htTopRight   = 14
	htBottom     = 15
	htBottomLeft = 16
	// htBottomRight = 17（上面已定义）
	// 边框厚度用的系统度量，与 Wails 内部 resizeBorderHitTest 完全同一套
	// （SM_CXSIZEFRAME + SM_CXPADDEDBORDER，按 DPI 换算），保证两条路径
	// 对"边缘多宽"的判断一致，不会出现差 2px 谁都不管的缝。
	smCxSizeFrame    = 32
	smCySizeFrame    = 33
	smCxPaddedBorder = 92
	// 顶栏拖拽区的**逻辑**尺寸（代码里按窗口 DPI 换算成物理像素）。
	// 36 = .titlebar 的高度；190 = 右上角那排按钮的最小保留宽度（主题键 30 +
	// 三个窗口键 32×3 + 间距与内边距约 64）。页面会把顶栏右侧实际交互区
	// （可点的状态胶囊 + 窗口键）的宽度报上来，见 SetTitleReserve；取两者较大值。
	// 这块必须留给页面：整条顶栏都回 HTCAPTION 的话，按钮的 mousedown 会被
	// 系统当成"拖窗口"吃掉，键就点不动了。
	dragBarPx     = 36
	dragReservePx = 190
	dragMinPx     = 60 // 顶栏至少留出的可拖宽度（窄窗靠左侧仍能拖窗口）
	// Win11 对没有标题栏的窗口默认给方角，这两个值把圆角要回来。
)

// titleReserve 是页面实测上报的顶栏右侧交互区宽度（逻辑像素）：状态胶囊与
// 窗口键都在这一块里。命中这里必须让给点击；其余顶栏仍回答 HTCAPTION。
// 写死的 190 只够罩住窗口三键，胶囊变成可点按钮后它们会落进拖拽区被吃掉。
var titleReserve atomic.Int32

// SetTitleReserve 记录页面报来的右侧交互区宽度。由 /api/window 的
// action=title-reserve 调用；负值归零、超大值封顶，避免坏数据吃掉整条顶栏。
func SetTitleReserve(px int) {
	if px < 0 {
		px = 0
	}
	if px > 4000 {
		px = 4000
	}
	titleReserve.Store(int32(px))
}

type rect struct {
	Left, Top, Right, Bottom int32
}

var origWndProc uintptr
var sizeHook func(w, h int, max bool, x, y int)
var statePathUsed string // 完整路径（base 名版本曾把状态写到 CWD——11-01 修）
var closeAction string   // ""=每次问 / "quit" / "tray"（savedFile 里持久化）
// inWindow：这次运行是不是跑在独立窗口里（false = 回落到浏览器）。
// 前端靠它判断哪些控件是「只跟窗口有关」的 —— 见 InWindow 的注释。
var inWindow bool

// InWindow 报告当前是否跑在独立窗口里。
// 浏览器回落时是 false，这时：关标签页不等于退出程序（服务还在后台跑），
// 设置页的「退出后台程序」就是唯一的退出入口，必须显示；反过来在窗口模式下
// 关窗口就是退出，那颗键纯属多余，该藏起来。
func InWindow() bool { return inWindow }

// quitHook 宿主接的退出收尾（= /api/quit 同款）。
// ⚠ 带 mode 参数是必需的：/api/quit 让人选「保留 / 删除未完成素材」，而
// Alt+F4、任务栏关闭这些**不经过网页**的路，以前被硬编码成 delete —— 在途
// 任务的 .part 会被无条件删掉，人连选择的机会都没有（11-01 审查发现）。
// 现在原生路一律走 keep（安全侧）：想删就走网页那个框，那里有得选。
var quitHook func(mode string)
var mainHWND uintptr // 托盘回调要用
var trayAdded bool
var taskbarCreatedMsg uintptr // RegisterWindowMessageW("TaskbarCreated")

// trayMu 串起 add/remove：EnterTray 走 HTTP goroutine、摘图标走 UI 线程，
// 裸 bool 双写会托盘双加/漏删（11-29 功能审计）。
var trayMu sync.Mutex

// Wails 的应用与窗口：窗口控制（最小化/最大化/关闭）走它的 API，
// 而托盘、几何记忆、× 语义仍走 hwnd 上的 Win32 子类化。
var wailsApp *application.App
var wailsWin *application.WebviewWindow
var hookedWindow bool // 子类化只挂一次（两条路径都可能触发）

// hookWindow 挂上子类化：WM_SIZE/WM_MOVE 记忆、WM_CLOSE 的 × 语义、托盘回调，
// 以及无边框之后唯一可靠的拖拽来源（WM_NCHITTEST → HTCAPTION）。
func hookWindow(hwnd uintptr, statePath string) {
	if hwnd == 0 || hookedWindow {
		return
	}
	hookedWindow = true
	subclass(hwnd, statePath)
	// 托盘图标从启动就常驻，不再等点 × 收进托盘才出现；收托盘/恢复窗口都不再增删
	// 图标，只有真正退出（startQuit）才摘除。addTrayIcon 自带去重，重复调用无副作用。
	addTrayIcon(hwnd)
}

// waitForWindow 等窗口真正建出来再挂钩子。Wails 懒创建，Run() 又阻塞主线程，
// 所以只能在后台轮询 —— 按窗口标题找（Wails 会把它设成 Options.Name/Title），
// 并用属主进程校验，避免误命中同名的资源管理器窗口。
func waitForWindow(opts Options, x, y int, max bool) {
	for i := 0; i < 200; i++ { // 200 × 150ms ≈ 30 秒
		if h := findWindowByPrefix(opts.Title); h != 0 {
			hookWindow(h, opts.StatePath)
			if x != 0 || y != 0 {
				s := windowScale(h)
				wailsWin.SetPosition(physicalToLogical(x, s), physicalToLogical(y, s))
			}
			if max {
				wailsWin.Maximise()
			}
			log.Printf("窗口已就绪（第 %d 次轮询）：托盘 / 几何记忆 / × 语义 / 顶栏拖拽已挂上", i+1)
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	log.Printf("等了 30 秒仍没找到窗口：托盘 / 几何记忆 / × 语义 / 顶栏拖拽会失效（窗口本身照常可用）")
}

// subclass 把窗口过程换成我们的：WM_CLOSE → ×语义（首次弹确认框：退出/托盘
// +「以后都这样」勾选；记住后按偏好走）；WM_SIZE/WM_MOVE → 记忆位置大小；
// WM_APP+1 → 托盘图标点击。其余消息全部链回原过程，行为与未子类化一致。
func subclass(hwnd uintptr, statePath string) {
	statePathUsed = statePath
	mainHWND = hwnd
	orig, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlpWndProc)
	origWndProc = orig
	// TaskbarCreated：explorer.exe 重启后系统会清空所有托盘图标，且不会通知
	// 我们的回调。托盘常驻后必须接住这条广播消息重新添加，否则图标就此消失
	// （trayAdded 还停在 true，enterTray 也补不回来）。
	if taskbarCreatedMsg == 0 {
		if p, err := syscall.UTF16PtrFromString("TaskbarCreated"); err == nil {
			r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(p)))
			taskbarCreatedMsg = r
		}
	}
	cb := syscall.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
		if taskbarCreatedMsg != 0 && msg == taskbarCreatedMsg {
			resetTrayIcon(hwnd)
			return 0
		}
		switch msg {
		case wmNcHitTest:
			// 无边框窗口没有系统标题栏，得由我们自己告诉 Windows"这块就是
			// 标题栏"。回答 HTCAPTION 之后，拖动、拖动时的贴边分屏预览、
			// 双击最大化全都是系统行为，不是用 JS 算出来的。
			//
			// 这一层不依赖 Wails 的非客户区支持（CSS 的 --wails-draggable
			// 那条路径 11-01 实测没生效，窗口拖不动），是 Win32 层的兜底与
			// 正解 —— 两种机制同时存在也不冲突：这里只管顶栏那一条。
			var pt struct{ X, Y int32 }
			pt.X = int32(int16(uint16(lp & 0xFFFF)))
			pt.Y = int32(int16(uint16(lp >> 16)))
			procScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
			var cr rect
			procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr)))
			// 按钮区优先于拉伸边框：否则 × 上沿几像素落进拉伸带，
			// 点关闭变成拉窗口（这段注释原先写在边框判定**后面**，代码却先判边框）。
			if inButtonZone(pt.X, pt.Y, cr.Right, windowScale(hwnd)) {
				break
			}
			// 顺序不能反：先判可拉伸边框，再判顶栏拖动。
			// 反过来的话顶栏那 36px 会把窗口顶边整条吃成 HTCAPTION，
			// 结果就是"能拖但顶边拉不动"（11-01 实测）。
			// 最大化/全屏时不做拉伸 —— 与 Wails 内部的处理保持一致。
			z, _, _ := procIsZoomed.Call(hwnd)
			if z == 0 {
				if h := hitResizeBorder(hwnd, pt.X, pt.Y, cr.Right, cr.Bottom); h != 0 {
					return h
				}
			}
			if hitDragBar(pt.X, pt.Y, cr.Right, windowScale(hwnd)) {
				return htCaption
			}
		case wmNcLButtonDblClk:
			// 双击顶栏最大化/还原：Windows 窗口的肌肉记忆，不补会觉得少点什么。
			if wp == htCaption {
				ToggleMaximize()
				return 0
			}
		case wmClose:
			handleClose(hwnd)
			return 0
		case wmApp + 1: // 托盘图标回调
			switch lp {
			case wmLbuttonup:
				restoreFromTray(hwnd)
			case wmRbuttonup:
				showTrayMenu(hwnd)
			}
			return 0
		case wmSize, wmMove, wmEnterSizeMove, wmExitSizeMove:
			// 几何消息统一交给 geomMsg 折算写盘节奏（拖动循环内不写，循环结束
			// 一次收尾）；消费掉之后仍链回原过程，行为与未子类化一致。
			geomMsg(msg, hwnd, sizeHook)
		}
		r, _, _ := procCallWindowProcW.Call(origWndProc, hwnd, msg, wp, lp)
		return r
	})
	procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, cb)
	sizeHook = func(w, h int, max bool, x, y int) {
		// 闸门见 shouldSaveGeometry：收进托盘 / 最小化时的隐藏态矩形一律不记。
		if !shouldSaveGeometry(w, h, x, y) {
			return
		}
		saveStateFile(statePathUsed, w, h, x, y, max)
	}
}

// shouldSaveGeometry 判断一次 WM_SIZE/WM_MOVE 读到的矩形值不值得进 state 文件。
// ⚠ 收进托盘 / 最小化时，Windows 会把窗口挪到 (-32000,-32000) 并缩到最小。
// 这种尺寸要是被记下来，下次启动就照它恢复 —— 开出来是巴掌大一块
// （11-01 实测：state 里真的存进了 237×39 / -32000）。
// 所以：坐标在屏幕外、或尺寸明显小于最小窗口，一律不记。
//
// 抽成独立函数是为了让这条规则能被单独测到：原先它写在 sizeHook 闭包里，
// 而闭包只有真正挂上窗口之后才存在，测试碰不到。判定逻辑一字未改。
func shouldSaveGeometry(w, h, x, y int) bool {
	return !(x <= -10000 || y <= -10000 || w < 200 || h < 150)
}

// geomGate 收拢窗口拖动/缩放循环（WM_ENTERSIZEMOVE … WM_EXITSIZEMOVE）里的几何
// 写盘节奏。循环里 WM_SIZE/WM_MOVE 每像素一对地来，以前每条都读矩形写一次盘 ——
// 拖一次窗口就是几百次 WriteFileAtomic。现在循环内一律跳过，循环结束时读
// **当前**矩形落盘恰好一次（天然带上循环期间的最终几何与最大化终态）。
//
// ⚠ 只在窗口过程线程读写，不加锁：Windows 消息泵单线程，这几条消息不会并发
// 进入窗口过程；别的线程碰不到这把闸（测试也是串行驱动它）。
type geomGate struct{ inLoop bool }

// winGeom 是包里唯一的一把闸：一个窗口一个消息泵，不存在第二份。
var winGeom geomGate

func (g *geomGate) enter() { g.inLoop = true }

// move 报告这次 WM_SIZE/WM_MOVE 该不该走即时写：拖动循环内 false。
func (g *geomGate) move() bool { return !g.inLoop }

// exit 结束拖动循环，返回"要补一次落盘"（循环确实进行过才要）。
func (g *geomGate) exit() bool {
	was := g.inLoop
	g.inLoop = false
	return was
}

// geomRectOf 是"读当前矩形 + 最大化状态"的缝：窗口过程走真实的 readRect +
// IsZoomed，测试换桩钉终值。抽它是因为无窗口会话里 readRect(0) 只会回零值，
// "exit 那次带终值"这条不换桩就没法验。
var geomRectOf = func(hwnd uintptr) (w, h, x, y int, max bool) {
	w, h, x, y = readRect(hwnd)
	z, _, _ := procIsZoomed.Call(hwnd)
	return w, h, x, y, z != 0
}

// geomMsg 把一条几何消息折算成几何记忆的落盘动作，窗口过程与测试共用同一条
// 路径：enter 后循环内的 WM_SIZE/WM_MOVE 跳过；exit 时读当前矩形调一次 hook；
// 循环外的 WM_SIZE/WM_MOVE 照旧即时调。其余消息返回 false，调用方无感。
// hook 里面 shouldSaveGeometry 的闸与 stateMu/WriteFileAtomic 的双写者纪律原样
// （它们都在 sizeHook/saveStateFile 那一层，这里不重复设闸）。
func geomMsg(msg uintptr, hwnd uintptr, hook func(w, h int, max bool, x, y int)) bool {
	switch msg {
	case wmEnterSizeMove:
		winGeom.enter()
		return false
	case wmExitSizeMove:
		if !winGeom.exit() {
			return false
		}
	case wmSize, wmMove:
		if !winGeom.move() {
			return false
		}
	default:
		return false
	}
	if hook == nil {
		return false
	}
	w, h, x, y, max := geomRectOf(hwnd)
	hook(w, h, max, x, y)
	return true
}

// hitDragBar 判断一个客户区坐标落在不落在"可拖的顶栏"上。
//
// 右上角那块必须排除：那里是页面画的状态胶囊与主题/最小化/最大化/关闭。这块
// 若也回答 HTCAPTION，鼠标按下会被系统当成拖窗口，页面的 click 永远收不到 ——
// 表现为"按钮点不动"。保留宽度取 dragReservePx 与页面上报值（titleReserve）的
// 较大者，覆盖整块可点区域。
//
// 窗口特别窄时保留区不能吃掉整条顶栏，否则彻底拖不动了：最多让到只剩
// dragMinPx 可拖（左侧品牌区）。
func hitDragBar(x, y, clientW int32, scale float64) bool {
	if x < 0 || y < 0 || clientW <= 0 {
		return false
	}
	if y >= int32(logicalToPhysical(dragBarPx, scale)) {
		return false
	}
	reservePx := dragReservePx
	if v := int(titleReserve.Load()); v > reservePx {
		reservePx = v
	}
	reserve := int32(logicalToPhysical(reservePx, scale))
	if max := clientW - int32(logicalToPhysical(dragMinPx, scale)); reserve > max {
		reserve = max
	}
	if reserve < 0 {
		reserve = 0
	}
	return x < clientW-reserve
}

// hitResizeBorder 判断坐标落在不落在可拉伸的边框/角落上，返回对应的 HT*。
//
// 无边框窗口没有系统画的边框，这八个方向必须自己回答，否则拖边缘只会被当成
// 拖窗口（或毫无反应）。Wails 内部其实有同款实现（resizeBorderHitTest），
// 但它在窗口过程链里排在我们**之后** —— 我们一旦抢答 HTCAPTION，它就永远
// 没机会执行。所以这里按同一套算法自己算一遍。
func hitResizeBorder(hwnd uintptr, x, y, w, h int32) uintptr {
	bx, by := borderPx(hwnd)
	left := x < bx
	right := x >= w-bx
	top := y < by
	bottom := y >= h-by
	switch {
	case top && left:
		return htTopLeft
	case top && right:
		return htTopRight
	case bottom && left:
		return htBottomLeft
	case bottom && right:
		return htBottomRight
	case top:
		return htTop
	case bottom:
		return htBottom
	case left:
		return htLeft
	case right:
		return htRight
	}
	return 0
}

// borderPx 可拉伸边框的厚度（物理像素）。与 Wails 内部完全同一套算法
// （SM_CXSIZEFRAME + SM_CXPADDEDBORDER，按窗口 DPI 换算），96 DPI 下是 8。
func borderPx(hwnd uintptr) (int32, int32) {
	var dpi uint32
	if d, _, _ := procGetDpiForWindow.Call(hwnd); d > 0 {
		dpi = uint32(d)
	}
	bx := int32(metricForDpi(smCxSizeFrame, dpi) + metricForDpi(smCxPaddedBorder, dpi))
	by := int32(metricForDpi(smCySizeFrame, dpi) + metricForDpi(smCxPaddedBorder, dpi))
	if bx < 1 {
		bx = 1
	}
	if by < 1 {
		by = 1
	}
	return bx, by
}

// metricForDpi 按 DPI 取系统度量；老系统没有 GetSystemMetricsForDpi 就回落
// GetSystemMetrics（进程已声明 DPI 感知，返回的也是本 DPI 下的值）。
func metricForDpi(idx int, dpi uint32) int {
	if dpi > 0 {
		if r, _, _ := procGetSystemMetricsForDpi.Call(uintptr(idx), uintptr(dpi)); r > 0 {
			return int(r)
		}
	}
	r, _, _ := procGetSystemMetrics.Call(uintptr(idx))
	return int(r)
}

// inButtonZone 右上角那排窗口键（主题 / 最小化 / 最大化 / 关闭）占的位置。
// 落在这里就一个都不返回、链回原窗口过程，让 WebView 正常收到点击 ——
// 否则那几颗键的按下会被当成拖窗口，点了没反应。
func inButtonZone(x, y, clientW int32, scale float64) bool {
	// 与 hitDragBar 恰为互补：同一个保留区算式，那边答「可拖」这边答「落在按钮区」。
	// 手写两份迟早漂移（11-29 审查 D10），收成一行取反。
	return !hitDragBar(x, y, clientW, scale)
}

// windowScale 取这个窗口所在显示器的缩放倍数（物理/逻辑）。
// GetDpiForWindow 在 Win10 1607+ 才有，取不到就退回系统 DPI。
func windowScale(hwnd uintptr) float64 {
	if hwnd != 0 {
		if dpi, _, _ := procGetDpiForWindow.Call(hwnd); dpi > 0 {
			return float64(dpi) / 96
		}
	}
	return systemScale()
}

// 最小化 / 最大化改走 Wails 的窗口 API：它比自己发 WM_SYSCOMMAND 更稳，
// 而且 Frameless 下窗口状态由 Wails 管，绕过它容易和它的状态机打架。
func Minimize() {
	if wailsWin != nil {
		wailsWin.Minimise()
	}
}

func ToggleMaximize() {
	if wailsWin == nil {
		return
	}
	if wailsWin.IsMaximised() {
		wailsWin.Restore()
		return
	}
	wailsWin.Maximise()
}

// EnterTray 把窗口收进托盘（页面确认框里选「最小化到托盘」时调）。
func EnterTray() {
	if mainHWND == 0 {
		return
	}
	enterTray(mainHWND)
}

// setCloseAction / getCloseAction 是 `closeAction` 的读写口。这个变量有三条路碰它：
// 设置页 /api/close-action（HTTP 线程）、窗口 ×（UI 线程）、启动时读盘（可能
// 和已在跑的 HTTP 并发）。以前三处都是裸读写，而 saveStateFile 在锁内读它并
// marshal 进 json —— 锁外的写和锁内的读凑到一起就是数据竞争（这台机器没 gcc，
// -race 跑不了，只能靠把口收到一起）。
// ⚠ 已经在 stateMu 里面的地方（saveCloseAction / saveStateFile）继续直接读，
// 别再调这两个函数 —— sync.Mutex 不可重入，会自己锁死自己。
func setCloseAction(v string) {
	stateMu.Lock()
	closeAction = v
	stateMu.Unlock()
}

func getCloseAction() string {
	stateMu.Lock()
	defer stateMu.Unlock()
	return closeAction
}

// RememberClose 把退出偏好写进 window-state.json。同步给后端是为了让
// Alt+F4 / 系统菜单关窗口时也按同一个选择走 —— 那条路不经过网页。
//
// 三个值：""（或 "ask"）=每次问 / "quit" / "tray"。
// ⚠ "ask" 这条必须有：确认框里那个「以后都这样」一旦勾上，框就不再弹，而
// 框本身是当时唯一的修改入口 —— 等于把自己锁死在偏好里（11-01 他发现的）。
// 设置页那个滑动选择器走的也是这里，所以清空这条路必须通。
func RememberClose(v string) {
	prev := getCloseAction()
	switch v {
	case "quit", "tray":
		setCloseAction(v)
	case "", "ask":
		setCloseAction("")
	default:
		return // 未知值一律零副作用，连盘都不写
	}
	// 写不进盘时把内存回滚到旧值：/api/window 的 remember 分支回包是 ok:true，
	// 回显又取 getCloseAction()，内存若停在新值就成了「显示已保存、重启丢失」。
	// 回滚后回显的是仍旧生效的旧值，页面看得出没改成。
	if err := saveCloseAction(); err != nil {
		setCloseAction(prev)
		log.Printf("退出偏好写不进盘，已保持原值 %q：%v", prev, err)
	}
}

// CloseAction 报告当前的退出偏好（""=每次问 / "quit" / "tray"）。
// 设置页要用它把滑动选择器摆到正确的档位；窗口没开时（浏览器模式）从 state
// 文件现读，保证"设置页看到的"与"实际生效的"永远是同一个值。
func CloseAction() string {
	if v := getCloseAction(); v != "" {
		return v
	}
	return loadCloseAction(statePathOr())
}

// statePathOr 窗口几何文件的路径。窗口没开时（浏览器打开、或设置页先于窗口
// 渲染）statePathUsed 还是空的，这时按约定位置兜底，别把状态写去 CWD。
func statePathOr() string {
	if statePathUsed != "" {
		return statePathUsed
	}
	return filepath.Join(config.DataDir(), "window-state.json")
}

// SyncTheme 页面切深浅时调一下：窗口底色要跟着换。
// 这不是装饰 —— 拖边调整大小、或者 WebView 还没铺满的那一瞬间，露出来的
// 就是这层底色。留默认的黑，那道边就是黑的。
func SyncTheme(dark bool) {
	if wailsWin == nil {
		return
	}
	wailsWin.SetBackgroundColour(windowBg(dark))
}

// windowBg 必须给**页面主色** --bg，不是渐变的端点色。
//
// 拖边调整大小、或者 WebView 还没铺满的那一瞬间，露出来的就是这层底色。
// 用渐变起点的白 #ffffff，露出来的就是一道白边 —— 11-01 实测拖窗口时四周
// 一圈白，非常扎眼。Windows 这层只能填纯色，所以页面那头也配合着把渐变
// 起点从纯白收到 #f8f5ff（见 style.css 的 --bg-grad），两边色差就几乎看不
// 出来了。深色不作渐变，直接用 --bg。
func windowBg(dark bool) application.RGBA {
	if dark {
		return application.NewRGB(0x17, 0x13, 0x1f) // #17131f = 深色 --bg
	}
	return application.NewRGB(0xdb, 0xd2, 0xe9) // #dbd2e9 = 浅色 --bg
}

// systemScale 返回系统 DPI 相对 96 的倍数。本程序是 DPI 感知的（包 init 里
// SetProcessDpiAwarenessContext），窗口尺寸按物理像素给 —— 不乘这个系数，
// 在 125%/150% 缩放的屏上开出来就会明显偏小。
func systemScale() float64 {
	dpi, _, _ := procGetDpiForSystem.Call()
	if dpi == 0 {
		dpi = 96
	}
	s := float64(dpi) / 96
	if s < 1 {
		s = 1
	}
	return s
}

// ---------- × 的语义：退出 / 托盘 / 记住偏好 ----------

func handleClose(hwnd uintptr) {
	act := getCloseAction()
	if act == "" {
		// 没记住偏好 → 先让**网页**弹那个确认框：原生对话框不跟主题走，而且
		// 它给不出「保留素材 / 删除素材」这道选择（项目里早就定了这条原则：
		// 弹出来的都得一体化）。网页没接住才退回原生那条。
		if askFromPage() {
			return
		}
		quit, remember, ok := askCloseDialog(hwnd)
		if !ok { // Esc / 取消 = 留在原地
			return
		}
		if remember { // 没勾就每次都问（用户口径：不勾=每次弹窗）
			RememberClose(map[bool]string{true: "quit", false: "tray"}[quit])
		}
		if quit {
			// 原生这条路走 keep：这里没有"删素材"的选项，绝不能替人决定删。
			startQuit("keep")
			return
		}
		enterTray(hwnd)
		return
	}
	if act == "quit" {
		startQuit("keep")
		return
	}
	enterTray(hwnd)
}

// pageCloseReady 由前端在 __nagiAskClose 定义完成后通过 GET /api/close-action
// 置位。Wails 的 ExecJS 不返回执行结果且页面未就绪时只会把脚本入队，若这里
// 无条件返回 true，冷启动立刻点 × / Alt+F4 就会既没弹框也不走原生兜底。
var pageCloseReady atomic.Bool

// MarkClosePageReady 报告网页确认框已接管 × 的询问。
func MarkClosePageReady() { pageCloseReady.Store(true) }

// askFromPage 让网页弹 × 确认框，返回是否交给网页了。
// 网页那条路能给出「保留素材 / 删除素材」，原生对话框给不出 —— 所以优先它。
func askFromPage() bool {
	if wailsWin == nil || !pageCloseReady.Load() {
		return false
	}
	wailsWin.ExecJS("if (window.__nagiAskClose) window.__nagiAskClose();")
	return true
}

func startQuit(mode string) {
	showWindow(mainHWND, swHide)
	removeTrayIcon()
	if quitHook != nil {
		guard.Go("退出钩子", func() { quitHook(mode) })
		return
	}
	// 没接钩子的兜底：直接结束消息泵（正常路径永远走 quitHook=完整收尾）
	procPostQuitMessage.Call(0)
}

func enterTray(hwnd uintptr) {
	showWindow(hwnd, swHide)
	// 图标启动时常驻，这里再调一次只是兜底（trayAdded 去重，不会出现第二个）。
	addTrayIcon(hwnd)
}

// trayRestoreCmd 决定点托盘图标（或菜单「打开 nagi」）时该怎么把窗口带回来：
// 最小化（IsIconic）→ SW_RESTORE；隐藏（收进托盘）→ SW_SHOWNORMAL；
// 已经可见（普通或最大化）→ 0，什么都不动、只置前。不能对已可见窗口一律发
// SW_SHOWNORMAL：那会把最大化的窗口还原成普通大小。
func trayRestoreCmd(visible, iconic bool) int {
	if iconic {
		return 9 // SW_RESTORE
	}
	if !visible {
		// SW_SHOW 按当前大小/位置显示：收托盘前是最大化窗口的，回来仍保持最大化。
		return swShowCurrent
	}
	return 0
}

// restoreFromTray 把窗口带回前台。托盘图标常驻，所以这里不再删图标；
// 只有真正退出（startQuit）才摘除。
func restoreFromTray(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	iconic, _, _ := procIsIconic.Call(hwnd)
	if cmd := trayRestoreCmd(vis != 0, iconic != 0); cmd != 0 {
		showWindow(hwnd, cmd)
	}
	setForeground(hwnd)
}

func loadCloseAction(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var s savedFile
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	if s.CloseAction != "quit" && s.CloseAction != "tray" {
		return ""
	}
	return s.CloseAction
}

func saveCloseAction() error {
	// 只更新 close_action，其余字段原样保留（几何数据是另一条路在写的）
	stateMu.Lock()
	defer stateMu.Unlock()
	// 走 statePathOr 而不是 statePathUsed：后者只在**真找到窗口**时才填。
	// 浏览器模式（没 WebView2、或 -no-open）里设置页也能改这个偏好，写空路径
	// 等于静默不存 —— 表现是他选了「收托盘」，重启又变回「每次问」。
	path := statePathOr()
	raw, err := os.ReadFile(path)
	var s savedFile
	if err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	s.CloseAction = closeAction // 锁内直读，别再绕 getCloseAction（Mutex 不可重入）
	out, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(path, out, 0o644)
}

// stateMu 盖住这个文件的**两个**写者：几何记忆走 sizeHook（UI 线程），退出偏好
// 走 /api/window 的 remember（HTTP 线程）。没有这把锁，刚设好"收托盘"再拖一下
// 窗口，后写的就把前写的抹掉了 —— 表现是退出偏好自己变回"每次问"。
// 原子写是同一条道理：整块覆盖中途崩了，下次读到的是半截 JSON，两个字段一起没。
// `closeAction` 这个变量本身也归它盖：见 setCloseAction / getCloseAction。
var stateMu sync.Mutex

// ---------- 状态读写（W3） ----------

func restoreState(path string) (w, h, x, y int, max bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var s savedFile
	if json.Unmarshal(raw, &s) != nil {
		return
	}
	return s.Width, s.Height, s.X, s.Y, s.Max
}

func saveStateFile(path string, w, h, x, y int, max bool) {
	if path == "" || w <= 0 {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	if dir := filepath.Dir(path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	raw, err := json.Marshal(savedFile{Width: w, Height: h, X: x, Y: y, Max: max, CloseAction: closeAction})
	if err == nil {
		_ = config.WriteFileAtomic(path, raw, 0o644)
	}
}

func readRect(hwnd uintptr) (w, h, x, y int) {
	var r rect
	if ok, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
		return
	}
	return int(r.Right - r.Left), int(r.Bottom - r.Top), int(r.Left), int(r.Top)
}

func showWindow(hwnd uintptr, cmd int) {
	procShowWindow.Call(hwnd, uintptr(cmd))
}

// findWindowByPrefix 按标题前缀找顶层窗口（含隐藏的——W5 要求唤起 × 收起的窗）。
// 之前用 FindWindowW 整串精确匹配，但 WebView2 起来后窗口标题会被 document.title
// 覆盖成「nagi · 声优节目素材获取」，"nagi" 永远配不中，唤起悄悄退化成开浏览器。
// 现在枚举顶层窗口做前缀匹配：窗口标题都以 "nagi" 开头（11-01 起只有一份
// nagi.exe，nagi1/nagi2 两个窗口变体已撤）。
// 光按标题还不够：文件管理器里开着的「nagi」文件夹窗口标题也叫 nagi，会把它
// 误当成本体唤起（11-01 实测：双击新 exe 后只见资源管理器到前台）。所以再加
// 一道属主校验——窗口的进程映像必须也是 nagi*.exe，别的同名标题一律放过。
func findWindowByPrefix(prefix string) uintptr {
	var found uintptr
	cb := syscall.NewCallback(func(h, _ uintptr) uintptr {
		buf := make([]uint16, 256)
		n, _, _ := procGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n == 0 || !strings.HasPrefix(syscall.UTF16ToString(buf[:n]), prefix) {
			return 1
		}
		if !windowOwnedBynagi(h) {
			return 1
		}
		found = h
		return 0 // 停止枚举
	})
	procEnumWindows.Call(cb, 0)
	return found
}

// windowOwnedBynagi 查窗口属主进程的映像名是不是 nagi 开头（现在只有 nagi.exe）。
var procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")

func windowOwnedBynagi(hwnd uintptr) bool {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return false
	}
	const processQueryLimitedInformation = 0x1000
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return false
	}
	defer procCloseHandle.Call(h)
	var buf [syscall.MAX_PATH]uint16
	size := uint32(len(buf))
	procQueryFullProcessImageNameW.Call(h, 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return false
	}
	exe := syscall.UTF16ToString(buf[:size])
	return strings.HasPrefix(strings.ToLower(filepath.Base(exe)), "nagi")
}

func setForeground(hwnd uintptr) {
	procSetForegroundW.Call(hwnd)
}

// firstNonZero a 非 0 取 a，否则退回默认 b。
func firstNonZero(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

// ---------- 物理像素 ↔ 逻辑单位 ----------
//
// Wails 的 Width/Height 收的是**逻辑**单位（它的 windows 实现里自己按显示器
// DPI 乘过一次），而 GetWindowRect 读到的永远是**物理**像素。两边必须显式换算：
// 漏除就是双重放大（11-01 实测"窗口开出来大得离谱"），漏乘就是在缩放屏上开出来
// 明显偏小。抽成这一对函数，是为了让换算本身能被单独测到 —— 它埋在 Open 的
// 一段注释里太久，改错过两回。

// physicalToLogical 把物理像素换算成逻辑单位（恢复记忆尺寸时用它）。
func physicalToLogical(px int, scale float64) int { return int(float64(px) / scale) }

// logicalToPhysical 把逻辑单位换算成物理像素（算边框厚度 / 拖拽区大小时用它）。
func logicalToPhysical(lp int, scale float64) int { return int(float64(lp) * scale) }

// ---------- × 确认框（原生任务对话框）与托盘 ----------

const closeDialogXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <dependency><dependentAssembly>
    <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0"
      processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
  </dependentAssembly></dependency>
</assembly>`

// TaskDialogIndirect 需要 comctl32 v6；Go 程序没有内嵌 manifest，直接加载只会
// 拿到 5.82（进程里找不到该导出）。写一份 manifest 到数据目录，CreateActCtxW
// 激活之后再加载 comctl32 —— 失败也不影响别的：askCloseDialog 会退回 MessageBox。
func activateComCtl6() {
	mpath := filepath.Join(filepath.Dir(statePathUsed), "comctl6.manifest")
	if err := os.WriteFile(mpath, []byte(closeDialogXML), 0o644); err != nil {
		return
	}
	src, _ := syscall.UTF16PtrFromString(mpath)
	type actctxW struct {
		CbSize, DwFlags                                  uint32
		Source                                           *uint16
		AssemblyDirectory, ResourceName, ApplicationName *uint16
		Module                                           uintptr
		ProcessorArchitecture, LangID                    uint32
	}
	ac := actctxW{CbSize: 56, Source: src}
	h, _, _ := procCreateActCtxW.Call(uintptr(unsafe.Pointer(&ac)))
	if h == 0 || h == ^uintptr(0) {
		return
	}
	var cookie uintptr
	procActivateActCtx.Call(h, uintptr(unsafe.Pointer(&cookie)))
}

var (
	comctl32               = syscall.NewLazyDLL("comctl32.dll")
	procTaskDialogIndirect = comctl32.NewProc("TaskDialogIndirect")
	tdOnce                 sync.Once
	tdAvailable            bool
)

func ensureTaskDialog() {
	tdOnce.Do(func() {
		activateComCtl6()
		// FindProc 会触发加载：激活上下文必须先就位（activateComCtl6 在前面）
		tdAvailable = comctl32.NewProc("TaskDialogIndirect").Find() == nil
	})
}

// 任务对话框的配置结构（x64 布局，下划线是显式对齐垫）。
type taskDialogButton struct {
	ID   int32
	_    [4]byte
	Text *uint16
}

// 字段顺序逐一对齐 commctrl.h 的 TASKDIALOGCONFIG（x64），顺序与官方头文件
// 一字不差——错一位 TaskDialogIndirect 就只回 E_INVALIDARG，然后静默退回
// MessageBox。两个 icon 是 union 位（HICON 或 PCWSTR），这里都按 uintptr 收。
type taskDialogConfig struct {
	CbSize               uint32
	_                    uint32
	HwndParent           uintptr
	HInstance            uintptr
	Flags                uint32
	CommonButtons        uint32
	Title                *uint16
	MainIcon             uintptr // union hMainIcon/pszMainIcon；TD_WARNING_ICON=0xFFFF
	MainInstruction      *uint16
	Content              *uint16
	CButtons             uint32
	_                    uint32
	Buttons              *taskDialogButton
	DefaultButton        int32
	_                    uint32
	CRadioButtons        uint32
	_                    uint32
	RadioButtons         *taskDialogButton
	DefaultRadioButton   int32
	_                    uint32
	VerificationText     *uint16
	ExpandedInformation  *uint16
	ExpandedControlText  *uint16
	CollapsedControlText *uint16
	FooterIcon           uintptr // union hFooterIcon/pszFooterIcon
	Footer               *uint16
	Callback             uintptr
	CallbackData         uintptr
	CxWidth              uint32
	_                    uint32
}

// askCloseDialog 弹 × 确认框。返回 (是否真退出, 是否记住偏好, 是否做了选择)。
// 任务对话框不可用时退回 MessageBox（是=退出 否=托盘 取消=不动，无记住项）。
func askCloseDialog(hwnd uintptr) (quit, remember, ok bool) {
	ensureTaskDialog()
	if tdAvailable {
		btnQuit, _ := syscall.UTF16PtrFromString("退出 nagi\n停掉在跑的任务，保留未完成片段")
		btnTray, _ := syscall.UTF16PtrFromString("最小化到托盘\n窗口收进右下角，任务照跑")
		instr, _ := syscall.UTF16PtrFromString("关闭 nagi？")
		content, _ := syscall.UTF16PtrFromString("可以真退出，也可以先收到托盘。")
		verify, _ := syscall.UTF16PtrFromString("以后都这样，不再询问")
		btns := []taskDialogButton{{ID: 100, Text: btnQuit}, {ID: 101, Text: btnTray}}
		var btn, verified int32
		cfg := taskDialogConfig{
			HwndParent: hwnd,
			Flags:      0x0010 | 0x0008, // TDF_USE_COMMAND_LINKS | TDF_ALLOW_DIALOG_CANCELLATION
			MainIcon:   0xFFFF,          // TD_WARNING_ICON
			// 按钮改成两行命令链接：上面一行加粗标题、下面一行灰字说明（\n 分隔）
			MainInstruction: instr, Content: content,
			CButtons: 2, Buttons: &btns[0], DefaultButton: 101, // 默认托盘（安全侧）
			VerificationText: verify,
		}
		// cbSize 按结构体实际大小填（x64 是 184）：写死数字一旦对不上就是
		// E_INVALIDARG，而且只会静默退回 MessageBox，很难查。
		cfg.CbSize = uint32(unsafe.Sizeof(cfg))
		// 第 4 个参数是「记住偏好」勾选框的返回值，不是结构体字段。
		hr, _, _ := procTaskDialogIndirect.Call(uintptr(unsafe.Pointer(&cfg)),
			uintptr(unsafe.Pointer(&btn)), 0, uintptr(unsafe.Pointer(&verified)))
		runtime.KeepAlive(btns)
		if hr == 0 { // S_OK；btn==0 是 Esc/关闭
			if btn == 100 {
				return true, verified != 0, true
			}
			if btn == 101 {
				return false, verified != 0, true
			}
			return false, false, false
		}
	}
	msg, _ := syscall.UTF16PtrFromString("退出 nagi？\n\n是＝退出（停止任务）\n否＝最小化到托盘\n取消＝留在原地")
	ttile, _ := syscall.UTF16PtrFromString("nagi")
	r, _, _ := procMessageBoxW.Call(hwnd, uintptr(unsafe.Pointer(msg)), uintptr(unsafe.Pointer(ttile)), 3|0x30) // MB_YESNOCANCEL|MB_ICONWARNING
	switch r {
	case 6:
		return true, false, true
	case 7:
		return false, false, true
	}
	return false, false, false
}

// ---------- 托盘 ----------

type notifyIconData struct {
	CbSize           uint32
	_                uint32
	HWnd             uintptr
	UID, UFlags      uint32
	UCallbackMessage uint32
	_                uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

func addTrayIcon(hwnd uintptr) {
	trayMu.Lock()
	defer trayMu.Unlock()
	if trayAdded {
		return
	}
	sm, _, _ := procGetSystemMetrics.Call(49) // SM_CXSMICON
	hmod, _, _ := procGetModuleHandleW.Call(0)
	hicon, _, _ := procLoadImageW.Call(hmod, 1, 1, sm, sm, 0x40) // IMAGE_ICON|LR_DEFAULTSIZE
	nid := notifyIconData{HWnd: hwnd, UID: 1,
		UFlags:           1 | 2 | 4, // NIF_MESSAGE|NIF_ICON|NIF_TIP
		UCallbackMessage: wmApp + 1, HIcon: hicon}
	tip, _ := syscall.UTF16FromString("nagi")
	copy(nid.SzTip[:], tip)
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	if r, _, _ := procShellNotifyIcon.Call(0 /*NIM_ADD*/, uintptr(unsafe.Pointer(&nid))); r != 0 {
		trayAdded = true
	}
}

func removeTrayIcon() {
	trayMu.Lock()
	defer trayMu.Unlock()
	if !trayAdded {
		return
	}
	nid := notifyIconData{HWnd: mainHWND, UID: 1}
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	procShellNotifyIcon.Call(2 /*NIM_DELETE*/, uintptr(unsafe.Pointer(&nid)))
	trayAdded = false
}

// resetTrayIcon 在 explorer.exe 重启（TaskbarCreated）后清掉内存里的“已添加”
// 标记再重新挂图标；旧图标随旧任务栏一起消失了，这里不删只加。
func resetTrayIcon(hwnd uintptr) {
	trayMu.Lock()
	trayAdded = false
	trayMu.Unlock()
	addTrayIcon(hwnd)
}

func showTrayMenu(hwnd uintptr) {
	var pt struct{ X, Y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	openLbl, _ := syscall.UTF16PtrFromString("打开 nagi")
	quitLbl, _ := syscall.UTF16PtrFromString("退出")
	procAppendMenuW.Call(menu, 0, trayMenuOpen, uintptr(unsafe.Pointer(openLbl)))
	procAppendMenuW.Call(menu, 0, trayMenuQuit, uintptr(unsafe.Pointer(quitLbl)))
	procSetForegroundW.Call(hwnd)                       // TrackPopupMenu 不先置前台点外面收不掉
	id, _, _ := procTrackPopupMenu.Call(menu, 2|0x0100, /*TPM_RIGHTBUTTON|TPM_RETURNCMD*/
		uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
	procDestroyMenu.Call(menu)
	switch id {
	case trayMenuOpen:
		restoreFromTray(hwnd)
	case trayMenuQuit:
		startQuit("keep")
	}
}
