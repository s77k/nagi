//go:build !windows

package cleanup

import "testing"

// 非 Windows 上没法用句柄共享位模拟占用：POSIX 里即便文件被打开也能 unlink，
// 只有父目录权限能挡住删除，而那和"Chrome 正锁着缓存"不是同一回事。
// 这条用例在有实现的平台上跑，其他平台降级为"其余照删"。
func tryLockFile(t *testing.T, path string) bool {
	t.Helper()
	return false
}
