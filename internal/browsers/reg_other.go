//go:build !windows

package browsers

// 非 Windows 上没有注册表可问；这台程序的目标平台是 Windows，这里只是让
// 代码能编译过去，候选路径退回"猜安装位置 + PATH"。
func regScan() map[string]string { return map[string]string{} }
