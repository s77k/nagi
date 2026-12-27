//go:build windows

package cleanup

import (
	"syscall"
	"testing"
)

// tryLockFile 用 Windows 的共享位把文件真的锁住：只给 FILE_SHARE_READ，不给
// FILE_SHARE_DELETE，和 Chrome 正在读写缓存文件时是同一回事。
// 只读属性挡不住删除，别用它冒充占用。
func tryLockFile(t *testing.T, path string) bool {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("路径转 UTF16 失败：%v", err)
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Logf("模拟占用失败，本轮不断言 skipped：%v", err)
		return false
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
	return true
}
