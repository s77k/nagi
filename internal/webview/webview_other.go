//go:build !windows

package webview

// 非 Windows 只有一种交付形态（§2 硬约束），保留可编译性：永远回落浏览器。

type Options struct {
	URL       string
	Title     string
	DataPath  string
	StatePath string
	MinWidth  int
	MinHeight int
	OnQuit    func(mode string) // 非 Windows 永远回落浏览器，用不上，只为与 Windows 版同构
}

func Available() bool           { return false }
func Open(Options) bool         { return false }
func FocusExisting(string) bool { return false }

// 窗口相关的调用只在 Windows 有实体；非 Windows 永远回落浏览器（§2 硬约束），
// 这些空实现只为让 server 包跨平台编译得过。
func SyncTheme(bool) {}

// 窗口控制只在 Windows 有实体；非 Windows 永远回落浏览器（§2 硬约束），
// 这几个空实现只为让 server 包跨平台编译得过。
func Minimize()            {}
func ToggleMaximize()      {}
func EnterTray()           {}
func RememberClose(string) {}
func SetTitleReserve(int)  {}
func MarkClosePageReady()  {}
func CloseAction() string  { return "" }
func InWindow() bool       { return false }

// PickFolder 在非 Windows 没有实体：直接回"没选"，让界面把话说明白，
// 手填路径那条输入框一直都在。
func PickFolder() (string, bool) { return "", false }
