package server

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// FfmpegExe 兜底回归：FfmpegExe 没有自带/手填路径时兜底返回裸名 "ffmpeg"。拿它去
// os.Rename，".bak" 会落在当前工作目录 —— 更新"成功"，PATH 上那个没换。
// 所以动手之前必须解成绝对路径；解不出来就拒绝。
func TestResolveLivePathNeverReturnsRelative(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "ffmpeg.exe")
	if err := os.WriteFile(exe, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, ok := resolveLivePath(exe); !ok || got != exe {
		t.Errorf("绝对路径应原样返回：%q %v", got, ok)
	}

	// 裸名但 PATH 上有（cmd 在 Windows 上一定有）→ 必须解成绝对路径。
	name := "sh"
	if runtime.GOOS == "windows" {
		name = "cmd.exe"
	}
	if got, ok := resolveLivePath(name); !ok || !filepath.IsAbs(got) {
		t.Errorf("PATH 上的裸名应解成绝对路径：%q %v", got, ok)
	}

	// PATH 上没有的裸名：宁可 false，也不许把相对路径交出去。
	if got, ok := resolveLivePath("nagi-no-such-tool-12345.exe"); ok {
		t.Errorf("不存在的裸名不该放行：%q", got)
	}
	// 目录不算可执行文件。
	if _, ok := resolveLivePath(dir); ok {
		t.Error("目录不该被当成在用的可执行文件")
	}
	if _, ok := resolveLivePath(""); ok {
		t.Error("空路径不该放行")
	}
}
