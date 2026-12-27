package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// TestMain 把整个包的默认项目根挪进临时目录：忘记调 tempRoot 的测试（或者像
// 自动切片那种在测试结束后才跑完的协程）只会写进这里，写不到源码树。
// 各测试自己的 tempRoot 照旧覆盖它，跑完一起删。
//
// 这条不是洁癖：internal/engine/data/tasks.json 真的出现过一次并被提交进库，
// 而 .gitignore 里不锚定的 `data/` 会把这类泄漏一直藏着。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nagi-engine-root")
	if err != nil {
		panic(err)
	}
	config.SetRoot(dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func tempRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	config.EnsureDirs()
	return dir
}

func newEngine() *Engine {
	s := config.Defaults()
	return New(func() config.Settings { return s })
}

func TestRunTaskStopsOnInvalidOutputDir(t *testing.T) {
	root := tempRoot(t)
	s := quietSettings()
	s.OutputDir = filepath.Join(root, "file")
	s.BrowserFallback = "off"
	s.YtdlpCmd = []string{filepath.Join(root, "missing.exe")}
	if err := os.WriteFile(s.OutputDir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e := New(func() config.Settings { return s })
	e.tasks["bad"] = &Task{ID: "bad", Status: "queued", URL: "https://example.org/x", Attempt: 1, MaxAttempts: 1, StageSpans: map[string]float64{}}
	e.runTask("bad")
	if got := e.TaskByID("bad"); got.Status != "error" || got.ErrorCode != "output_dir" || got.FinishedAt == "" {
		t.Fatalf("未在启动前报告保存目录错误：%s %s", got.Status, got.ErrorCode)
	}
}

func TestDropArchiveLinesRemovesMatchingIDOnly(t *testing.T) {
	tempRoot(t)
	path := config.ArchiveFile()
	body := "youtube FHa-jM4jjws\nyoutube abcdefghijk\nyoutube sm9\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写台账失败：%v", err)
	}

	if n := dropArchiveLines("FHa-jM4jjws"); n != 1 {
		t.Fatalf("应删掉 1 行，实际 %d", n)
	}
	raw, _ := os.ReadFile(path)
	got := string(raw)
	if strings.Contains(got, "FHa-jM4jjws") {
		t.Fatalf("目标行没删掉：%q", got)
	}
	if !strings.Contains(got, "abcdefghijk") || !strings.Contains(got, "sm9") {
		t.Fatalf("误删了别的行：%q", got)
	}
}

func TestDropArchiveLinesMatchesLastFieldOnly(t *testing.T) {
	tempRoot(t)
	path := config.ArchiveFile()
	// "sm9" 出现在行尾才算命中，避免把同名前缀的行一起干掉。
	if err := os.WriteFile(path, []byte("youtube sm9\nyoutube sm99\n"), 0o644); err != nil {
		t.Fatalf("写台账失败：%v", err)
	}
	if n := dropArchiveLines("sm9"); n != 1 {
		t.Fatalf("应只删 1 行，实际 %d", n)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("台账文件不该被删：%v", err)
	}
}

func TestDropArchiveLinesNoopOnMissingFileOrEmptyID(t *testing.T) {
	tempRoot(t)
	if n := dropArchiveLines(""); n != 0 {
		t.Fatalf("空编号应直接返回 0，实际 %d", n)
	}
	if n := dropArchiveLines("whatever"); n != 0 {
		t.Fatalf("台账不存在时应返回 0，实际 %d", n)
	}
}

func TestRetryRequeuesFailedTask(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	task := e.Add("https://example.com/watch?v=abc", "best", "", false, false, nil)
	e.update(task.ID, func(t *Task) { t.Status = "error" })

	if ok, _ := e.Retry(task.ID); !ok {
		t.Fatal("失败任务应能重试")
	}
	got := e.TaskByID(task.ID)
	if got.Status != "queued" {
		t.Fatalf("重试后状态应为 queued，实际 %s", got.Status)
	}
	if got.Attempt != 2 {
		t.Fatalf("尝试次数应累加到 2，实际 %d", got.Attempt)
	}
}

func TestRetryRefusesFinishedOrRunning(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	done := e.Add("https://example.com/watch?v=done", "best", "", false, false, nil)
	e.update(done.ID, func(t *Task) { t.Status = "finished" })
	if ok, _ := e.Retry(done.ID); ok {
		t.Fatal("已完成的任务不该被重试")
	}

	live := e.Add("https://example.com/watch?v=live", "best", "", false, false, nil)
	e.update(live.ID, func(t *Task) { t.Status = "running" })
	if ok, _ := e.Retry(live.ID); ok {
		t.Fatal("正在下载的任务不该被重试")
	}
}

// 手动重试走 UI 按钮，刻意不受上限约束 —— 上限只用来防止自动重试
// 无限循环。用户主动点重试，说明他判断这次值得再试一次。
func TestRetryByHandIsAlwaysAllowed(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	task := e.Add("https://example.com/watch?v=hand", "best", "", false, false, nil)

	for i := 1; i <= 3; i++ {
		e.update(task.ID, func(t *Task) { t.Status = "error" })
		if ok, _ := e.Retry(task.ID); !ok {
			t.Fatalf("第 %d 次手动重试应被允许", i)
		}
		if got := e.TaskByID(task.ID); got.Attempt != i+1 {
			t.Fatalf("第 %d 次重试后 attempt 应为 %d，实际 %d", i, i+1, got.Attempt)
		}
	}
}

// 自动重试必须受上限约束，否则一条永久失效的链接会一直占着工作线程。
func TestAutoRetryStopsAtMaxAttempts(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	task := e.Add("https://example.com/watch?v=auto", "best", "", false, false, nil)

	if !e.retryAttempt(task.ID, "raw", "下载失败", "") {
		t.Fatal("首次失败后应允许自动重试一次")
	}
	if got := e.TaskByID(task.ID); got.Attempt != 2 {
		t.Fatalf("自动重试后 attempt 应为 2，实际 %d", got.Attempt)
	}
	if e.retryAttempt(task.ID, "raw", "下载失败", "") {
		t.Fatal("达到上限后不该继续自动重试")
	}
	if got := e.TaskByID(task.ID); got.Attempt != 2 {
		t.Fatalf("被拒绝后 attempt 不该继续累加，实际 %d", got.Attempt)
	}
}

// 取消落在 runTask 那次 isCancelled 检查之后、自动重试之前的窗口里时，
// 自动重试不能带着取消旗把任务改回 queued：下一轮 runTask 开头认旗早退，
// 任务就永远停在「排队中」而没有进程（队列空转、after-finish 也永不触发）。
func TestAutoRetryRefusesCancelledTask(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.tasks["x"] = &Task{ID: "x", Status: "canceled", Attempt: 1, MaxAttempts: 3}
	e.cancelled["x"] = true
	if e.retryAttempt("x", "network", "断了", "") {
		t.Fatal("带着取消旗的任务不该被自动重试")
	}
	got := e.TaskByID("x")
	if got.Status != "canceled" || got.Attempt != 1 {
		t.Errorf("被拒绝后状态/次数都不该动：status=%q attempt=%d", got.Status, got.Attempt)
	}
	e.mu.Lock()
	flag := e.cancelled["x"]
	e.mu.Unlock()
	if !flag {
		t.Error("取消旗不该被自动重试悄悄吃掉")
	}
}

func TestRetryClearsErrorState(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	task := e.Add("https://example.com/watch?v=clean", "best", "", false, false, nil)
	e.update(task.ID, func(t *Task) {
		t.Status = "error"
		t.ErrorCode = "forbidden"
		t.ErrorText = "被拒绝"
		t.FinishedAt = nowS()
	})
	_, _ = e.Retry(task.ID)
	got := e.TaskByID(task.ID)
	if got.ErrorCode != "" || got.ErrorText != "" || got.FinishedAt != "" {
		t.Fatalf("重试应清空上一次的失败信息：%+v", got)
	}
	if got.Status != "queued" || got.StageKey != "queued" {
		t.Fatalf("重试后应回到排队状态：%+v", got)
	}
}

func TestReorderPushesToFront(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	a := e.Add("https://example.com/a", "best", "", false, false, nil)
	b := e.Add("https://example.com/b", "best", "", false, false, nil)

	e.Reorder([]string{a.ID, b.ID})
	ids := []string{}
	for _, t := range e.Snapshot() {
		ids = append(ids, t.ID)
	}
	// Snapshot 是 order 降序（最新在前），Reorder 按逆序赋 order，
	// 所以列表第一个就是被拖到顶端的 a。
	if ids[0] != a.ID {
		t.Fatalf("拖拽后 a 应排到最前，实际顺序 %v", ids)
	}
}

func TestPruneListKeepsActiveTasks(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	queued := e.Add("https://example.com/q", "best", "", false, false, nil)
	done := e.Add("https://example.com/d", "best", "", false, false, nil)
	e.update(done.ID, func(t *Task) { t.Status = "finished" })
	failed := e.Add("https://example.com/f", "best", "", false, false, nil)
	e.update(failed.ID, func(t *Task) { t.Status = "error" })

	removed, kept := e.PruneList()
	if removed != 2 || kept != 1 {
		t.Fatalf("清除结果不对：removed=%d kept=%d", removed, kept)
	}
	if e.TaskByID(queued.ID) == nil {
		t.Fatal("排队中的任务不该被清掉")
	}
}

func TestClearListKeepsRunningTask(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	live := e.Add("https://example.com/live", "best", "", false, false, nil)
	e.update(live.ID, func(t *Task) { t.Status = "running" })
	old := e.Add("https://example.com/old", "best", "", false, false, nil)
	e.update(old.ID, func(t *Task) { t.Status = "canceled" })

	removed, kept := e.ClearList()
	if removed != 1 || kept != 1 {
		t.Fatalf("清空结果不对：removed=%d kept=%d", removed, kept)
	}
	if e.TaskByID(live.ID) == nil {
		t.Fatal("正在下载的任务不该被清掉")
	}
}

// Stats 只剩 paused 一个字段（11-02）。这条测试钉的是"它确实反映暂停状态"，
// 以及**不再假装会数队列** —— 以前那五个桶漏了 need_attention/interrupted/canceled
// 三种状态，与列表之和永远对不上，而前端一个都不读。
func TestStatsOnlyReportsPaused(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.Add("https://example.com/a", "best", "", false, false, nil)
	b := e.Add("https://example.com/b", "best", "", false, false, nil)
	e.update(b.ID, func(t *Task) { t.Status = "error" })

	if e.Stats().Paused {
		t.Fatal("没暂停却报了 paused")
	}
	e.SetPaused(true)
	if !e.Stats().Paused {
		t.Fatal("暂停了却没报 paused")
	}
	e.SetPaused(false)
	if e.Stats().Paused {
		t.Fatal("恢复后还挂着 paused")
	}
}

func TestSetPausedToggles(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	if e.Paused() {
		t.Fatal("默认不该是暂停状态")
	}
	e.SetPaused(true)
	if !e.Paused() {
		t.Fatal("SetPaused(true) 之后应为暂停")
	}
	e.SetPaused(false)
	if e.Paused() {
		t.Fatal("SetPaused(false) 之后应恢复")
	}
}

func TestSetConcurrencyClamps(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	if got := e.SetConcurrency(99); got != maxWorkers {
		t.Fatalf("上限应夹到 %d，实际 %d", maxWorkers, got)
	}
	if got := e.SetConcurrency(0); got != 1 {
		t.Fatalf("下限应夹到 1，实际 %d", got)
	}
}

func TestBuildArgsWiresTemplateLimitAndRetries(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	s := config.Defaults()
	s.NameTemplate = "%(uploader)s - %(title)s.%(ext)s"
	s.LimitRate = "5M"
	s.RetryLimit = "3"

	args := e.buildArgs("id", "https://example.com/x", "bv*+ba/b", false, false, s)
	joined := strings.Join(args, " ")
	for _, want := range []string{"-f", "bv*+ba/b", "--limit-rate", "5M", "--retries", "3", "--fragment-retries", "3"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("参数里缺少 %q：%s", want, joined)
		}
	}
	if !strings.HasSuffix(joined, "https://example.com/x") {
		t.Fatalf("URL 必须是最后一个参数：%s", joined)
	}
}

// 从开头录制只在站点真能做得到时才下发 --live-from-start。niconico 的直播
// 提取器把 chasePlay 写死成 False，加了也是白加，还会让人以为前面漏掉的
// 部分能补上——所以这里必须是不加。
func TestBuildArgsLiveFromStartOnlyWhereSupported(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	s := config.Defaults()

	cases := []struct {
		name, url string
		fromStart bool
		wantFlag  bool
	}{
		{"youtube 要回溯", "https://www.youtube.com/watch?v=abc", true, true},
		{"youtube 不选就不加", "https://www.youtube.com/watch?v=abc", false, false},
		{"twitch 要回溯", "https://www.twitch.tv/someone", true, true},
		{"niconico 加了也不给", "https://live.nicovideo.jp/watch/lv351628819", true, false},
		{"bilibili 加了也不给", "https://live.bilibili.com/12345", true, false},
		{"X 加了也不给", "https://x.com/i/broadcasts/1abc", true, false},
	}
	for _, c := range cases {
		joined := strings.Join(e.buildArgs("id", c.url, "b", false, c.fromStart, s), " ")
		got := strings.Contains(joined, "--live-from-start")
		if got != c.wantFlag {
			t.Fatalf("%s：want --live-from-start=%v，实际 %v（%s）", c.name, c.wantFlag, got, joined)
		}
	}
}

func TestBuildArgsFallsBackToSafeTemplate(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	s := config.Defaults()
	s.NameTemplate = "../../escape.mp4"

	args := e.buildArgs("id", "https://example.com/x", "b", false, false, s)
	for _, a := range args {
		if strings.Contains(a, "..") {
			t.Fatalf("不安全模板漏进了命令行：%s", a)
		}
	}
	if !strings.Contains(strings.Join(args, " "), config.DefaultNameTemplate) {
		t.Fatalf("应回退到默认模板：%v", args)
	}
}

func TestBuildArgsEmbedsSidecarsWhenEnabled(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	s := config.Defaults()
	s.EmbedSubs = true
	s.EmbedThumb = true
	s.EmbedMeta = true
	s.WriteSubs = true
	s.SubLangs = "ja,en"

	joined := strings.Join(e.buildArgs("id", "https://example.com/x", "b", false, false, s), " ")
	for _, want := range []string{"--sub-langs", "ja,en", "--write-subs", "--embed-subs",
		"--embed-thumbnail", "--embed-metadata"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("边车参数缺失 %q：%s", want, joined)
		}
	}
}

func TestBuildArgsAddsAutoSubsFlag(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	s := config.Defaults()
	s.AutoSubs = true
	s.SubLangs = "ja,ko"

	joined := strings.Join(e.buildArgs("id", "https://example.com/x", "b", false, false, s), " ")
	if !strings.Contains(joined, "--write-auto-subs") {
		t.Fatalf("开启机器字幕后应带上 --write-auto-subs：%s", joined)
	}
	if !strings.Contains(joined, "--sub-langs ja,ko") {
		t.Fatalf("语言列表未生效：%s", joined)
	}

	s.AutoSubs = false
	joined = strings.Join(e.buildArgs("id", "https://example.com/x", "b", false, false, s), " ")
	if strings.Contains(joined, "--write-auto-subs") {
		t.Fatalf("关闭后不应再出现 --write-auto-subs：%s", joined)
	}
}

func TestOverallAcrossFormats(t *testing.T) {
	tk := &Task{FmtTotal: 2, FmtIndex: 1}
	if got := overall(tk, 0.5); got != 75 {
		t.Fatalf("第二条格式下到一半应为 75%%，实际 %v", got)
	}
}

func TestOverallClampsFraction(t *testing.T) {
	tk := &Task{FmtTotal: 1, FmtIndex: 0}
	if got := overall(tk, 5); got != 100 {
		t.Fatalf("超过 1 的进度应夹到 100%%，实际 %v", got)
	}
	if got := overall(tk, -1); got != 0 {
		t.Fatalf("负数进度应夹到 0%%，实际 %v", got)
	}
}

// N1：直播断线后自动重试会拿同一个输出名重开下载器，而磁盘上已经有几十分钟
// 的 .part —— 要么覆盖它，要么在没人看着的时候把缺口越拖越大。停在 error，
// 由人决定要不要接上。
// 10-29 改口径：直播**允许**自动重试，但只有"什么都没保存下来"才走到这里。
//
// 以前一刀切禁掉，理由是"自动重开会覆盖已录的 .part"和"没人看着把缺口越拖越大"。
// 两条都不成立了：每片名字唯一（标题-pN）覆盖不了别人的东西；而断连且录到了东西的
// 那条路在 autoSaveDroppedLive 就把素材收走、停在 需处理 由人决定，能落到
// retryAttempt 的只剩"一个字节都没写下"的失败。次数仍由 MaxAttempts 兜着。
func TestLiveTasksRetryWhenNothingSaved(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.tasks["live"] = &Task{ID: "live", Status: "running", Attempt: 1, MaxAttempts: 3,
		Meta: model.Meta{Live: true}}
	e.tasks["vod"] = &Task{ID: "vod", Status: "running", Attempt: 1, MaxAttempts: 3}
	e.tasks["spent"] = &Task{ID: "spent", Status: "running", Attempt: 3, MaxAttempts: 3,
		Meta: model.Meta{Live: true}}
	if !e.retryAttempt("live", "network", "断了", "") {
		t.Errorf("直播在什么都没保存下来时应当自动重试，不然一整场就得手点")
	}
	if !e.retryAttempt("vod", "network", "断了", "") {
		t.Errorf("视频的自动重试不该被牵连")
	}
	if e.retryAttempt("spent", "network", "断了", "") {
		t.Error("次数用完了还重试 = 把 worker 永久占在一条死流上")
	}
}

// N8：同一场直播开两个任务，等于双倍流量 + 两个下载器抢同一个文件名。
// 已经结束的不再拦 —— 重录一场直播是合理需求，撞名由 freePath 处理。
func TestLiveCollisionRefusesDoubleRecording(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.tasks["a"] = &Task{ID: "a", Status: "running", Meta: model.Meta{Live: true, ExternalID: "-abc"}}

	if _, ok := e.LiveCollision(map[string]any{"is_live": true, "id": "-abc"}); !ok {
		t.Errorf("同一场直播在录时应拒绝第二个任务")
	}
	if _, ok := e.LiveCollision(map[string]any{"is_live": false, "id": "-abc"}); ok {
		t.Errorf("视频入队不该被直播规则拦")
	}
	if _, ok := e.LiveCollision(map[string]any{"is_live": true, "id": "-xyz"}); ok {
		t.Errorf("不同直播不该互相拦")
	}
	if _, ok := e.LiveCollision(map[string]any{"is_live": true}); ok {
		t.Errorf("没有 id 时不该拦，否则正常入队都进不去")
	}

	e.mu.Lock()
	e.tasks["a"].Status = "finished"
	e.mu.Unlock()
	if _, ok := e.LiveCollision(map[string]any{"is_live": true, "id": "-abc"}); ok {
		t.Errorf("上一段已结束后应当允许再录")
	}
}

// TestFinishResetsRetryStreak 钉住 engine.go 与 run.go 注释里那句「成功一次即清零」。
// 以前 noteSuccess 定义了却没人调：攒够 3 次失败后，往后每一次自动重试都要等
// 9～60 秒，且永远退不回去。变异体：把 run.go finish() 里那句 e.noteSuccess()
// 拿掉，这支必须红。
func TestFinishResetsRetryStreak(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	s := config.Defaults()
	out := config.OutputPath(s)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(out, "成品.mp4")
	if err := os.WriteFile(dest, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	e.mu.Lock()
	// skipped=true 让 finish 走轻量成功路（跳过改名/时长校验/重复登记），
	// 只保留「任务成功收尾」这一件事。
	e.tasks["a"] = &Task{ID: "a", Status: "running", skipped: true,
		StageSpans: map[string]float64{}}
	e.errStreak = 5
	e.mu.Unlock()

	e.finish("a", s, []string{dest})

	e.mu.Lock()
	got := e.errStreak
	e.mu.Unlock()
	if got != 0 {
		t.Fatalf("成功收尾后连败计数应清零，实际 %d（下一次重试仍要白等）", got)
	}
}
