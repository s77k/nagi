package engine

import "testing"

// 图片集卡片借的是 Task：三条路径（建卡 / 记进度 / 收尾）任何一条漏了，队列里
// 就会是一张永远 0% 或者永远"进行中"的卡。
func TestImageSetLifecycle(t *testing.T) {
	tempRoot(t)
	e := newEngine()

	task := e.AddImageSet("https://example.com/p/1", "一组图", "instagram", 20, `D:\素材\图\instagram\x`)
	if task.Kind != "images" || task.Status != "running" || task.ImagesTotal != 20 {
		t.Fatalf("建卡不对：%+v", task)
	}
	e.ImageSetProgress(task.ID, 5, 1_000_000)
	got := e.TaskByID(task.ID)
	if got.ImagesDone != 5 || got.Progress != 25 || got.BytesDone != 1_000_000 {
		t.Fatalf("进度不对：done=%d pct=%v bytes=%d", got.ImagesDone, got.Progress, got.BytesDone)
	}
	e.EndImageSet(task.ID, "finished", "", "")
	got = e.TaskByID(task.ID)
	if got.Status != "finished" || got.Progress != 100 || got.FinishedAt == "" {
		t.Fatalf("收尾不对：%+v", got)
	}
}

// 取消之后每张开始前要能看见（图片没有子进程可杀，全靠这个闸）。
func TestImageSetCancelIsVisibleToTheLoop(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	task := e.AddImageSet("https://example.com/p/2", "图", "twitter", 3, `D:\x`)
	if e.Stopped(task.ID) {
		t.Fatal("刚建就不该是取消态")
	}
	if !e.Cancel(task.ID) {
		t.Fatal("Cancel 没受理图片任务")
	}
	if !e.Stopped(task.ID) {
		t.Fatal("取消后 Stopped 仍为 false —— 剩下的图会被继续下")
	}
	// 最后一张在途时取消，skipped 可能为零，迟到的完成回调不能把取消改回成功。
	e.ImageSetProgress(task.ID, 3, 1200)
	final := e.EndImageSet(task.ID, "finished", "", "")
	if got := e.TaskByID(task.ID); final != "canceled" || got.Status != final || got.ImagesDone != 3 {
		t.Fatalf("取消状态与回包不一致: %s %+v", final, got)
	}
}

// 删除"正在跑"的图片集时，取消标志必须留到下载循环看见为止：以前 RemoveTask
// 无条件删标志，HTTP 侧每张图前的 Stopped 检查永远看不见删除，整组图照下，
// 最后还落一份指向不存在任务的幽灵 provenance 记录。
func TestImageSetRemoveIsVisibleToTheLoop(t *testing.T) {
	tempRoot(t)
	e := newEngine()

	// 图片集是 running 态：RemoveTask 置位后标志要活着，行本身删掉。
	task := e.AddImageSet("https://example.com/p/3", "图", "instagram", 5, `D:\x`)
	if !e.RemoveTask(task.ID) {
		t.Fatal("RemoveTask 没受理图片任务")
	}
	if got := e.TaskByID(task.ID); got != nil {
		t.Fatalf("行没删掉：%+v", got)
	}
	if !e.Stopped(task.ID) {
		t.Fatal("删除后 Stopped 仍为 false —— 下载循环看不见，剩下的图会被继续下")
	}
	// 行已经没了，收尾路径要把标志一并收掉（EndImageSet 的卫生项），不留永世滞留。
	e.EndImageSet(task.ID, "canceled", "", "")
	if e.Stopped(task.ID) {
		t.Fatal("收尾之后取消标志还滞留 —— EndImageSet 的卫生删除没生效")
	}

	// queued 变体：标志置位后由 runTask 入口守卫消费掉（deleted 时连带清标志）。
	queued := e.Add("https://example.com/v/1", "best", "", false, false, nil)
	if queued.Status != "queued" {
		t.Fatalf("应当还在排队：%s", queued.Status)
	}
	if !e.RemoveTask(queued.ID) {
		t.Fatal("RemoveTask 没受理排队任务")
	}
	if !e.Stopped(queued.ID) {
		t.Fatal("删除排队任务后 Stopped 仍为 false —— 守卫不会兜底清标志")
	}
	e.runTask(queued.ID)
	if e.Stopped(queued.ID) {
		t.Fatal("runTask 守卫消费之后标志还在 —— 会滞留到下一条同 id 任务（理论）或永世不清")
	}
}

// 图片集没有可「结束并保存」的子进程：Finish 必须拒绝（原实现会白立一个
// finishing 标志，没有消费者，滞留到卡片被删——11-22 审查 P2）。
func TestFinishRejectsImageSets(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.tasks["img"] = &Task{ID: "img", Status: "running", Kind: "images"}
	if e.Finish("img") {
		t.Error("图片集该被 Finish 拒绝")
	}
	if e.isFinishing("img") {
		t.Error("拒绝时不得立 finishing 标志")
	}
}
