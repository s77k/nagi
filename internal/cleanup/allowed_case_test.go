package cleanup

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Windows 上同一个目录可以写成两种大小写。老出处记录里存的正是大写 W
// （D:\Work\Nagi），按字节比会把自己项目里的目录判成"项目外"，
// 「打开所在文件夹」只回一句"只能打开项目内的目录"（10-30 实测）。
func TestAllowedFoldsCaseOnWindows(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "media", "节目 [id]")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if !Allowed(sub, []string{dir}) {
		t.Fatal("同一种写法的路径都被拒了，测试前提不成立")
	}
	if runtime.GOOS != "windows" {
		t.Skip("只有 Windows 的路径不区分大小写")
	}
	if !Allowed(strings.ToUpper(sub), []string{dir}) {
		t.Errorf("换了大写写法就被判成项目外：%s", strings.ToUpper(sub))
	}
	if !Allowed(dir, []string{strings.ToUpper(dir)}) {
		t.Error("根自身换大小写也不认")
	}
}

// 折叠大小写不能顺手放宽边界：同前缀的邻居目录仍然必须在门外。
func TestAllowedStillRejectsSiblingWithSamePrefix(t *testing.T) {
	dir := t.TempDir()
	neighbour := filepath.Join(dir, "..", filepath.Base(dir)+"X", "a.mp4")
	if Allowed(neighbour, []string{dir}) {
		t.Errorf("同前缀的邻居被放进来了：%s", neighbour)
	}
	if Allowed(filepath.Join(dir, "..", "elsewhere", "a.mp4"), []string{dir}) {
		t.Error("项目外的路径被放进来了")
	}
}
