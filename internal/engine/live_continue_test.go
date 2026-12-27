package engine

import (
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 「保存这一段 + 继续录制」在 10-29 重定稿之后只剩一条硬规矩：
//
//	「从头录制」只在**首次入队**生效，续录与「再录一段」一律从现在起录。
//
// 为什么不再往回够几秒：能对齐切口的只有播出时间轴，而我们手上只有"各段文件时长
// 累加"这条轴 —— 它只在第一段真的从开播录时才和播出轴重合。实时录 10 分钟后按
// 「继续录制」，回拨会把起点算到开播后 9:55，于是把从没录过的一小时重下一遍。
// 整套回拨 + 段账本因此撤掉（交接文档 §7.4），下面三个测试就是防止它被"修"回来。

func hasArg(args []string, a string) bool {
	for _, v := range args {
		if v == a {
			return true
		}
	}
	return false
}

const dvrURL = "https://www.youtube.com/watch?v=abc"

func liveTask(e *Engine, url string, fromStart bool) {
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", URL: url, FromStart: fromStart,
		Meta: model.Meta{ExternalID: "-lc", Live: true}}
	e.mu.Unlock()
}

// 续录（fromStart=false）在 dvr 站点上什么回溯参数都不许下发。
// 把 10-29 撤掉的回拨改回去，这一条立刻红。
func TestLiveContinueSendsNoRewindFlags(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	e := New(func() config.Settings { return s })
	liveTask(e, dvrURL, false)

	args := e.buildArgs("t", dvrURL, "best", false, false, s)
	if hasArg(args, "--live-from-start") {
		t.Errorf("续录不该回到开播：%v", args)
	}
	if hasArg(args, "--download-sections") {
		t.Errorf("续录不该带裁剪窗口：%v", args)
	}
}

// 「从头录制」只认 fromStart 这一个开关，而且只有 dvr 站点配得上它。
func TestFromStartOnlyForDvrSites(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	e := New(func() config.Settings { return s })
	liveTask(e, dvrURL, true)
	args := e.buildArgs("t", dvrURL, "best", false, true, s)
	if !hasArg(args, "--live-from-start") {
		t.Errorf("dvr 站点从头录必须带 --live-from-start：%v", args)
	}
	// 从头录是"整场都要"，任何裁剪窗口都是把它改成"从这里起"。
	if hasArg(args, "--download-sections") {
		t.Errorf("从头录不该带裁剪窗口：%v", args)
	}

	liveOnly := "https://live.nicovideo.jp/watch/lv123"
	liveTask(e, liveOnly, true)
	args = e.buildArgs("t", liveOnly, "best", false, true, s)
	if hasArg(args, "--live-from-start") || hasArg(args, "--download-sections") {
		t.Errorf("live-only 站点根本不能回溯，给了就是假选项：%v", args)
	}
}

// 需处理（need_attention）是「素材保住了，只等人决定」：不许被当成可重试的
// 失败态，否则卡片上会同时出现实心「重试」和「继续录制」。
func TestNeedAttentionIsNotRetryable(t *testing.T) {
	if retryable(&Task{Status: "need_attention"}) {
		t.Error("需处理不该走重试路径 —— 那张卡片的正事是接着录")
	}
}

// 自动切片的判据：五条里任何一条不成立都不该切。
//
// 这里用只读的 dueSplits 而不是 markSplits —— 后者会真的去保存并开下一段，那需要
// 一个活着的子进程，拿它测判据会白等 90 秒超时。
func TestDueSplitsPicksOnlyRecordingsPastTheLine(t *testing.T) {
	tempRoot(t)
	// 别让认领动作真去拉协程：autoSplit 会等 90 秒的保存超时，测试早跑完了，
	// 那个僵尸协程只会把写入落到别人脚下。换成计数桩，顺便验它被叫了一次。
	calls := 0
	old := splitStarter
	splitStarter = func(_ *Engine, id string) { calls++ }
	t.Cleanup(func() { splitStarter = old })

	e := New(func() config.Settings { return config.Defaults() })
	e.mu.Lock()
	e.tasks["due"] = &Task{ID: "due", Status: "running", RecordedSec: 2400,
		Meta: model.Meta{Live: true}}
	e.tasks["early"] = &Task{ID: "early", Status: "running", RecordedSec: 2399,
		Meta: model.Meta{Live: true}}
	e.tasks["vod"] = &Task{ID: "vod", Status: "running", RecordedSec: 9999}
	e.tasks["queued"] = &Task{ID: "queued", Status: "queued", RecordedSec: 9999,
		Meta: model.Meta{Live: true}}
	e.tasks["saving"] = &Task{ID: "saving", Status: "running", RecordedSec: 9999,
		Meta: model.Meta{Live: true}}
	e.finishing["saving"] = true
	e.mu.Unlock()

	got := e.dueSplits(2400)
	if len(got) != 1 || got[0] != "due" {
		t.Errorf("只有到点的那条直播该被挑出来，实际 %v", got)
	}
	// 认领之后同一条不许再被挑第二次，否则下一次心跳会开出平行的一路。
	if claimed := e.markSplits(2400); len(claimed) != 1 || claimed[0] != "due" {
		t.Errorf("markSplits 该认领 due 这一条，实际 %v", claimed)
	}
	if again := e.dueSplits(2400); len(again) != 0 {
		t.Errorf("已经认领过的不该再认领一次，实际 %v", again)
	}
	if calls != 1 {
		t.Errorf("认领了 1 条就该交给协程 1 次，实际 %d 次", calls)
	}
}

// RequeueLive 的三种拒绝：不是直播、同一场已经在录、任务不存在。
// 判空必须留着 —— TaskByID 返回 nil 指针，漏判就是 nil 解引用带走整个进程。
func TestRequeueLiveRefusals(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.mu.Lock()
	e.tasks["vod"] = &Task{ID: "vod", URL: "https://www.bilibili.com/video/BV1xx",
		Preset: "best", Selector: "bv*+ba/b"}
	e.tasks["rec"] = &Task{ID: "rec", Status: "running", URL: "https://live.bilibili.com/12345",
		Meta: model.Meta{Live: true, ExternalID: "-12345", Title: "在录的"}}
	e.mu.Unlock()

	if _, ok, why := e.RequeueLive("vod"); ok || why != "只有直播能这样接着录" {
		t.Errorf("点播不该走续录，实际 ok=%v why=%q", ok, why)
	}
	if _, ok, why := e.RequeueLive("nosuch"); ok || why == "" {
		t.Errorf("任务不存在要明确回话，实际 ok=%v why=%q", ok, why)
	}
	// 同一场正在录 → LiveCollision 拦住，不能开出平行的一路抢同一个文件名。
	e.mu.Lock()
	e.tasks["done"] = &Task{ID: "done", Status: "finished", URL: "https://live.bilibili.com/12345",
		Preset: "best", Meta: model.Meta{
			Live: true, ExternalID: "-12345", Title: "同一场",
			Platform: "哔哩哔哩", Published: "2026-12-27", Thumbnail: "https://example.com/t.jpg",
			LiveCap: "live", LiveStat: "is_live", SourceURL: "https://live.bilibili.com/12345",
			Duration: "1 分 0 秒", DurationSec: 60,
		}}
	e.mu.Unlock()
	if _, ok, why := e.RequeueLive("done"); ok || !strings.Contains(why, "正在录制中") {
		t.Errorf("同一场在录时该拒绝，实际 ok=%v why=%q", ok, why)
	}

	// 已经结束的那场可以接下一段。
	e.mu.Lock()
	delete(e.tasks, "rec")
	e.mu.Unlock()
	nt, ok, why := e.RequeueLive("done")
	if !ok {
		t.Fatalf("续录失败：%s", why)
	}
	if nt.Status != "queued" {
		t.Errorf("新任务该在队列里，实际 %s", nt.Status)
	}
	if nt.URL != "https://live.bilibili.com/12345" || nt.Preset != "best" {
		t.Errorf("新任务没继承原来的链接/画质：%+v", nt)
	}
	if !nt.Meta.Live || nt.Meta.ExternalID != "-12345" {
		t.Errorf("新任务的 Meta 丢了直播身份或 id，LiveCollision 会认不出：%+v", nt.Meta)
	}
	// 续录出来的第二段（-p2）要和第一段在队列/素材库里一样：平台、封面、发布日与
	// 回看能力不能因为重建 preview 时漏传而变空。
	if nt.Meta.Platform != "哔哩哔哩" || nt.Meta.Published != "2026-12-27" ||
		nt.Meta.Thumbnail == "" || nt.Meta.LiveCap != "live" ||
		nt.Meta.LiveStat != "is_live" || nt.Meta.DurationSec != 60 ||
		nt.Meta.SourceURL != "https://live.bilibili.com/12345" {
		t.Errorf("续录任务丢了首段元数据：%+v", nt.Meta)
	}
	if nt.FromStart {
		t.Error("续录必须是从现在起录 —— 「从头录制」只在首次入队生效")
	}
}

// 自动切片保存失败时的一句话必须说实话：链条断在这里，任务停在错误卡上，
// 没有任何"继续录"可言。直插一条非 running 任务，Finish 立刻回 false，
// FinishAndWait 秒回 not_running —— 这一支不许触发 90 秒的保存等待。
func TestAutoSplitSaveFailureSaysTheTaskStopped(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", Status: "finished", Meta: model.Meta{Live: true}}
	e.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		e.autoSplit("t")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("autoSplit 卡住了：非 running 任务不该走进保存等待")
	}

	logged := strings.Join(e.TaskByID("t").Log, "\n")
	if !strings.Contains(logged, "这一段没能保存（not_running）") {
		t.Errorf("该有一句「这一段没能保存（not_running）」，实际：%s", logged)
	}
	if strings.Contains(logged, "继续录下去") {
		t.Errorf("保存都失败了还在说「继续录下去」：%s", logged)
	}
}
