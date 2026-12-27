package server

import (
	"path/filepath"
	"testing"

	"nagi/internal/cleanup"
	"nagi/internal/config"
)

// 「打开所在文件夹」的范围必须在两侧都对：项目根（老成品都在 media\ 下）与
// 产物目录（他的产物在 D:\素材，项目外）。11-03 之前只认后者，点库里的老条目
// 会弹"只能打开项目内的目录" —— 而项目根本身其实也不在白名单里。
func TestOpenRootsCoversProjectAndOutput(t *testing.T) {
	st := config.Defaults()
	st.OutputDir = `D:\素材`
	roots := openRoots(st)

	inProject := filepath.Join(config.Root, "media", "纯视频", "a.mp4")
	if !cleanup.Allowed(inProject, roots) {
		t.Errorf("项目内的成品打不开：%s（roots=%v）", inProject, roots)
	}
	if !cleanup.Allowed(config.Root, roots) {
		t.Errorf("项目根自己打不开：%s", config.Root)
	}
	if !cleanup.Allowed(`D:\素材\图\a.jpg`, roots) {
		t.Errorf("产物目录里的文件打不开")
	}
	// 范围仍然有边界：系统目录、别的盘的随便一个路径都不许打开。
	for _, bad := range []string{`C:\Windows\System32`, `D:\随便一个地方`, `\\server\share`} {
		if cleanup.Allowed(bad, roots) {
			t.Errorf("项目外的路径被放行了：%s", bad)
		}
	}
}
