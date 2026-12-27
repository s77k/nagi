package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// stubVolume 把卷可达判定换成固定答案：真判要碰真实盘符，而"这台机器上有没有一个
// 不存在的盘符"不是测试该依赖的环境事实（A–Z 全在时旧写法只能 Skip）。
func stubVolume(t *testing.T, fn func(p string) bool) {
	t.Helper()
	old := volumeReachableFn
	volumeReachableFn = fn
	t.Cleanup(func() { volumeReachableFn = old })
}

// 盘不可达 ≠ 素材没了。出处记录是素材库唯一数据源，删掉就只剩 tasks.json 里
// 还没被裁剪的那几百条能补，任务一旦被裁剪，标题/来源/平台/取用时间永久丢失。
func TestSweepKeepsRecordsOnOfflineVolume(t *testing.T) {
	tempRoot(t)
	out := `Z:\素材\纯视频\节目 [zz1]\节目.mp4`
	body, _ := json.Marshal(map[string]any{"output": out, "title": "拔了盘的"})
	p := filepath.Join(config.ProvenanceDir(), "zz1.json")
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	stubVolume(t, func(s string) bool { return !strings.HasPrefix(strings.ToUpper(s), "Z:") })

	res := dropStaleRecords()
	if res.Removed != 0 {
		t.Fatalf("卷不可达不等于素材没了：删了 %d 条出处记录", res.Removed)
	}
	if res.Unreachable != 1 {
		t.Fatalf("应记 1 条暂时不可访问，实际 %d", res.Unreachable)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("记录被删掉了 —— 拔一次盘，素材库就永久丢一条")
	}
}

// 队列卡片同理：断流自动保存的 need_attention 卡片删了就没法「继续录」了。
func TestSweepKeepsQueueCardsOnOfflineVolume(t *testing.T) {
	tempRoot(t)
	dest := `Z:\素材\直播录制\节目 [lv1]\节目.mp4`
	stubVolume(t, func(s string) bool { return !strings.HasPrefix(strings.ToUpper(s), "Z:") })

	e := newEngine()
	e.mu.Lock()
	e.tasks["off"] = &Task{ID: "off", Status: "finished", Dest: dest, Meta: model.Meta{Title: "拔了盘的"}}
	e.mu.Unlock()

	res := e.dropStaleTasks()
	if res.Removed != 0 {
		t.Fatalf("卷不可达不等于素材没了：删了 %d 张队列卡片", res.Removed)
	}
	if res.Unreachable != 1 {
		t.Fatalf("应记 1 张暂时不可访问，实际 %d", res.Unreachable)
	}
	e.mu.Lock()
	_, ok := e.tasks["off"]
	e.mu.Unlock()
	if !ok {
		t.Fatal("卡片被删掉了")
	}
}

// 保存目录整个不可达时，整轮对账必须跳过并说明原因，一条记录都不许动。
func TestSweepSkipsWhenOutputDirIsUnreachable(t *testing.T) {
	dir := tempRoot(t)
	s := config.Defaults()
	gone := filepath.Join(dir, "media", "纯视频", "节目 [zz2]", "节目.mp4")
	body, _ := json.Marshal(map[string]any{"output": gone, "title": "整盘离线"})
	p := filepath.Join(config.ProvenanceDir(), "zz2.json")
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	// 整卷都不可达：闸门必须先拦住，后面一条都不许走到删除那一步。
	stubVolume(t, func(string) bool { return false })

	e := New(func() config.Settings { return s })
	rep := e.SweepStale()
	if rep.Skipped == "" {
		t.Fatal("保存目录不可达时应整轮跳过并说明原因")
	}
	if rep.Records != 0 || rep.Tasks != 0 {
		t.Fatalf("保存目录不可达时必须整轮跳过，实际删了记录 %d 条、卡片 %d 张", rep.Records, rep.Tasks)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("记录被删掉了")
	}
}

// 反向保护：闸门不能把正常对账也一起拦掉。卷可达、成品真被删掉时必须照删不误，
// 否则素材库里会永远堆着点不开的幽灵卡片。
func TestSweepStillDropsWhenVolumeIsReachable(t *testing.T) {
	dir := tempRoot(t)
	gone := filepath.Join(dir, "media", "纯视频", "节目 [zz3]", "节目.mp4")
	body, _ := json.Marshal(map[string]any{"output": gone, "title": "真删了"})
	p := filepath.Join(config.ProvenanceDir(), "zz3.json")
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}

	e := newEngine()
	rep := e.SweepStale()
	if rep.Skipped != "" {
		t.Fatalf("保存目录可达，不该跳过：%s", rep.Skipped)
	}
	if rep.Records != 1 {
		t.Fatalf("成品真没了应删 1 条记录，实际 %d", rep.Records)
	}
	if rep.Unreachable != 0 {
		t.Fatalf("卷可达时不该有不可访问计数，实际 %d", rep.Unreachable)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("成品确实没了，记录却还留着")
	}
}

// 真实现也要钉一下（上面几支都走测试缝）：临时目录所在的卷可达；机器上若存在
// 不存在的盘符，那条路径必须判不可达。
func TestVolumeReachableUsesRealDrives(t *testing.T) {
	if !volumeReachable(t.TempDir()) {
		t.Error("临时目录所在的卷应该可达")
	}
	for c := 'A'; c <= 'Z'; c++ {
		root := string(c) + `:\`
		if _, err := os.Stat(root); err != nil {
			if volumeReachable(root + "x.mp4") {
				t.Errorf("盘符 %s 不存在，却判成可达", root)
			}
			return
		}
	}
	t.Skip("A–Z 盘符全在这台机器上，造不出「卷不可达」")
}
