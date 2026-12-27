package engine

import (
	"testing"
	"time"

	"nagi/internal/model"
)

// 11-17 审查抓到的窄窗口竞态：finishSaved 先 clearFinishing、再（隔一次
// retitleUntitled）把 status 设为 finished。轮询若落在这中间，旧代码第一分支
// 见到标志已清就 reportOf，而 status 还是 running ⇒ OK=false、错误字段全空，
// 误报"没能保存这一段"。修复后同第二分支一样要求状态已落地，否则继续轮询。
func TestWaitForFinishWaitsForStatusToLand(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.tasks["w"] = &Task{ID: "w", Status: "running", Dest: "out.mp4", Meta: model.Meta{Live: true}}

	// finishing 标志未设（已被消费），模拟 clearFinishing 之后的窗口。
	// 300ms 后才把状态落地成 finished。
	if e.isFinishing("w") {
		t.Fatal("前置：finishing 应为未设置")
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		e.mu.Lock()
		e.tasks["w"].Status = "finished"
		e.mu.Unlock()
	}()

	rep := e.waitForFinish("w", 3*time.Second)
	if !rep.OK {
		t.Fatalf("应等到状态落地后报告成功，却误报失败：%+v", rep)
	}
}

// 状态已经是终态、且标志已清时，必须立刻回报，不能白等满整个窗口。
func TestWaitForFinishReturnsImmediatelyWhenLanded(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.tasks["d"] = &Task{ID: "d", Status: "finished", Dest: "out.mp4"}

	start := time.Now()
	rep := e.waitForFinish("d", 3*time.Second)
	if !rep.OK {
		t.Fatalf("应报告成功：%+v", rep)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("状态已落地应立即回报，实际等了 %v", elapsed)
	}
}
