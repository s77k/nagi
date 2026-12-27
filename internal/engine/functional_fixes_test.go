package engine

import (
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
	"nagi/internal/naming"
)

// 11-29 功能审计批的回归钉子。四条缺陷同一个形状：界面/注释承诺了一件事，
// 代码做的是另一件事，且旧测试只钉旧布局/旧口径，变异体逃得过去。

// 拖拽重排承诺「改下载顺序」。旧实现 Reorder 只改 order（展示序），worker 照
// channel FIFO 认领 —— 下载顺序永远不变。现在认领按 runSeq，重排写负值插队。
func TestReorderChangesExecutionOrder(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	a := e.Add("https://example.com/a", "best", "", false, false, nil)
	b := e.Add("https://example.com/b", "best", "", false, false, nil)
	c := e.Add("https://example.com/c", "best", "", false, false, nil)

	e.mu.Lock()
	next := e.pickQueuedLocked()
	e.mu.Unlock()
	if next != a.ID {
		t.Fatalf("默认应 FIFO 先跑最早入队的 %s，实际 %s", a.ID, next)
	}

	e.Reorder([]string{c.ID, a.ID})
	e.mu.Lock()
	next = e.pickQueuedLocked()
	e.mu.Unlock()
	if next != c.ID {
		t.Fatalf("拖到顶的 %s 应下一个跑，实际 %s", c.ID, next)
	}

	// 模拟 c 已开跑：下一个应是插队第二的 a，而不是没动过的 b。
	e.mu.Lock()
	e.tasks[c.ID].Status = "running"
	next = e.pickQueuedLocked()
	e.mu.Unlock()
	if next != a.ID {
		t.Fatalf("c 在跑后应轮到插队的 %s，实际 %s", a.ID, next)
	}

	e.mu.Lock()
	e.tasks[a.ID].Status = "running"
	next = e.pickQueuedLocked()
	e.mu.Unlock()
	if next != b.ID {
		t.Fatalf("插队两条跑完后应回到默认 FIFO 的 %s，实际 %s", b.ID, next)
	}
}

// 「停止，删掉半成品」是人亲手点的删除，不该被 auto_clean_temp 开关闸成一句
// 「没有需要清理的残留」。开关只管取消/失败后的自动清理。
func TestCancelCleanIgnoresAutoCleanTemp(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	s.AutoCleanTemp = false
	e := New(func() config.Settings { return s })

	media := mustOutDir(t, s)
	dest := filepath.Join(media, "手动停 [].mp4")
	part := dest + ".part"
	if err := os.WriteFile(part, make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.tasks["mine"] = &Task{ID: "mine", Status: "running", tmps: []string{dest}}
	e.mu.Unlock()

	if removed := e.CancelClean("mine"); removed == 0 {
		t.Fatal("显式「停止，删掉半成品」在 auto_clean_temp=false 时一个没删")
	}
	if _, err := os.Stat(part); err == nil {
		t.Fatal("半成品还在盘上")
	}
}

// 碎片保护牌的 marker 在一条目一文件夹布局里落在**目录名**上。旧判据只比文件名
// 与路径前缀，两条都不命中 —— 收尾中的素材会被删除式清理扫走（缺陷#1 防线回归）。
func TestGuardedHitMatchesDirectoryMarker(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.protectFragments([]string{naming.Marker("lv123")})
	p := filepath.Join(config.Root, "media", "直播录制", "ニコニコ", "节目 [lv123]", "节目 [lv123].mp4.part")
	if !e.guardedHit(p) {
		t.Fatal("目录名带 marker 的在途碎片没被保护牌认出来")
	}
	if e.guardedHit(filepath.Join(config.Root, "media", "别的 [lv999]", "x.part")) {
		t.Fatal("保护牌认错了别场的碎片")
	}
}

// 通道结论不带进重试轮：Via 留着会让降级闸 viaOf=="" 永不再开，
// provenance 也会把 yt-dlp 重试成功的成品记成浏览器通道。
func TestRetryClearsVia(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", Status: "error", Via: "browser", Attempt: 1, MaxAttempts: 3}
	e.mu.Unlock()
	if ok, _ := e.Retry("t"); !ok {
		t.Fatal("重试应被接受")
	}
	if got := e.TaskByID("t"); got == nil || got.Via != "" {
		t.Fatalf("重试后 Via 应归零，实际 %q", got.Via)
	}
}
