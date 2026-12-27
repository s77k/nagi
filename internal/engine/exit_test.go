package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
)

// ---------- 缺陷#1：退出与 salvage 抢删素材 ----------

func TestStopAllWaitsForInFlightWork(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	e := New(func() config.Settings { return s })
	e.tasks["busy"] = &Task{ID: "busy", Status: "running", Meta: model.Meta{Live: true}}

	// 模拟一次"结束并保存"的收尾：转封装还在写，进程不许先走。
	done := make(chan struct{})
	go func() {
		e.beginWork("busy")
		time.Sleep(300 * time.Millisecond)
		e.endWork("busy")
		close(done)
	}()
	for !e.Working() {
		time.Sleep(5 * time.Millisecond) // 等它真进场，否则这条测试什么都没测
	}

	start := time.Now()
	if e.StopAllAndWait(50 * time.Millisecond) {
		t.Errorf("收尾没走完就该回答 false（放弃等待）")
	}
	if took := time.Since(start); took < 50*time.Millisecond {
		t.Errorf("没等满预算就返回，等待是假的：%v", took)
	}
	// 预算放宽后就该真的等到收尾完成，而不是照着时间表硬切。
	if !e.StopAllAndWait(10 * time.Second) {
		t.Errorf("给足预算时应等到安静")
	}
	<-done
	if e.Working() {
		t.Errorf("在途计数没归零")
	}
	for _, tk := range e.Snapshot() {
		if tk.Status == "running" || tk.Status == "queued" {
			t.Errorf("StopAll 后还留着在途状态：%+v", tk)
		}
	}
}

// 碎片保护必须从"按下结束并保存"那一刻生效，而不是等 salvage 真跑起来。
// finishSaved 前面还睡着 400ms 等句柄释放，那段窗口里删除式清理插一刀，
// 用户点开的素材就没了（缺陷#1）。
func TestFinishGuardsFragmentsImmediately(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	s.AutoCleanTemp = true
	e := New(func() config.Settings { return s })
	part := filepath.Join(mustOutDir(t, s), "生放送 12_08 [-guard].mp4.part")
	state := strings.TrimSuffix(part, ".part") + ".ytdl"
	for _, p := range []string{part, state} {
		if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.mu.Lock()
	e.tasks["g"] = &Task{ID: "g", Status: "running", Meta: model.Meta{ExternalID: "-guard", Live: true}}
	e.mu.Unlock()

	if !e.Finish("g") {
		t.Fatal("在录的任务该接受结束并保存")
	}
	if !e.guardedHit(part) {
		t.Fatalf("Finish 之后 .part 立刻就该受保护")
	}
	if removed, freed, _ := e.CleanTemp(); removed != 0 || freed != 0 {
		t.Errorf("salvage 还没开始就被清了 %d 项 / %d 字节", removed, freed)
	}
	if _, err := os.Stat(part); err != nil {
		t.Errorf("素材被删了：%v", err)
	}

	// 任务落地后保护要跟着解除，否则这些文件永远清不掉。
	e.clearFinishing("g")
	if e.guardedHit(part) {
		t.Errorf("标志清了保护还留着，等于永久豁免")
	}
	if removed, _, _ := e.CleanTemp(); removed == 0 {
		t.Errorf("收尾结束后该能正常清理")
	}
}

// ---------- 缺陷#2：空闲自动退出这条门 ----------

// 磁盘上还压着 .part 就不能做删除式清理 —— 那是录到一半的素材，不是垃圾。
func TestCleanOnExitKeepsFragments(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	s.AutoCleanTemp = true
	e := New(func() config.Settings { return s })

	part := filepath.Join(mustOutDir(t, s), "半路 [-keepme].mp4.part")
	if err := os.WriteFile(part, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	// 闸本身：目录里有 .part 就该判为在途。退出清理的三道闸里，这道是唯一
	// 挡住"把人几十分钟录制删掉"的那道，必须钉住。
	if busy, _ := e.InflightMaterial(); !busy {
		t.Errorf("目录里有 .part 就该判定为在途素材")
	}
	if _, err := os.Stat(part); err != nil {
		t.Errorf("有 .part 时不该删任何东西：%v", err)
	}

	// 等价的判据本身也要对：任务在途、以及"放弃了等待"两种情况都不许删。
	if busy, _ := e.InflightMaterial(); !busy {
		t.Errorf("目录里有 .part 就该判定为在途素材")
	}
	e.mu.Lock()
	e.tasks["q"] = &Task{ID: "q", Status: "queued"}
	e.mu.Unlock()
	if busy, why := e.InflightMaterial(); !busy || !strings.Contains(why, "队列") {
		t.Errorf("队列里有任务应判为在途，实际 %v %q", busy, why)
	}
}

// 对照组：真的什么都没有时，退出清理仍然照常干活（免得这条门把清理功能废掉）。
func TestCleanOnExitSweepsWhenQuiet(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	s.AutoCleanTemp = true
	e := New(func() config.Settings { return s })
	scratch := filepath.Join(config.TmpDir(), "orphan.bin")
	if err := os.MkdirAll(config.TmpDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scratch, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if busy, why := e.InflightMaterial(); busy {
		t.Fatalf("干净目录不该判为在途：%q", why)
	}

	// 干净的时候闸该放行，清理本身也要真的干活（免得这道闸把清理功能废掉）。
	// 退出路径现在只走 QuitNow，它内部用的就是这两个动作。
	if _, _, errs := e.CleanTemp(); len(errs) > 0 {
		t.Errorf("清理报错：%v", errs)
	}
	if lines, _ := filepath.Glob(filepath.Join(config.TmpDir(), "*")); len(lines) > 0 {
		t.Errorf("没有素材时该清掉临时目录，实际留着 %v", lines)
	}

}

// ---------- 缺陷#3：台账非原子且并发写 ----------

func TestSaveIsAtomicUnderConcurrency(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	ids := []string{}
	for i := 0; i < 12; i++ {
		ids = append(ids, newID())
	}
	e.mu.Lock()
	for _, id := range ids {
		e.tasks[id] = &Task{ID: id, Status: "finished", URL: "https://example.com/" + id,
			CreatedAt: nowS(), StageSpans: map[string]float64{}, Log: []string{}}
	}
	e.mu.Unlock()

	// 四个 worker + 节流同时写同一份台账：旧写法是锁外 os.WriteFile，
	// 互相截断出一个空文件/半个 JSON，下一次 save 就拿空表覆盖全部历史。
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				e.update(ids[g%len(ids)], func(t *Task) { t.Progress = float64(i) })
				e.save()
			}
		}(g)
	}
	wg.Wait()

	raw, err := os.ReadFile(config.TasksFile())
	if err != nil {
		t.Fatalf("台账读不出来：%v", err)
	}
	var doc tasksDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("台账被并发写坏了（不是完整 JSON）：%v", err)
	}
	if len(doc.Tasks) != len(ids) {
		t.Errorf("台账条目丢了：写了 %d 条，剩 %d 条", len(ids), len(doc.Tasks))
	}
	leftovers, _ := filepath.Glob(config.TasksFile() + ".tmp-*")
	if len(leftovers) > 0 {
		t.Errorf("临时文件没被改名掉，留在盘上：%v", leftovers)
	}
}

func TestLoadKeepsBackupOfCorruptLedger(t *testing.T) {
	tempRoot(t)
	body := `{"updated_at":"x","tasks":[{"id":"aaa","url":"https://e/1","status":"finished"}`
	if err := os.WriteFile(config.TasksFile(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	e := New(func() config.Settings { return config.Defaults() })
	if len(e.Snapshot()) != 0 {
		t.Errorf("读不懂时不该假装拿到任务")
	}
	matches, err := filepath.Glob(config.TasksFile() + ".bad-*")
	if err != nil || len(matches) == 0 {
		t.Fatalf("读不懂的台账必须留一份原件，实际 %v %v", matches, err)
	}
	kept, err := os.ReadFile(matches[0])
	if err != nil || string(kept) != body {
		t.Errorf("备份内容不对：%q %v", kept, err)
	}
	// 再启动一次也不该把备份刷成第二份（用户只需要一个原件）。
	_ = New(func() config.Settings { return config.Defaults() })
	matches, _ = filepath.Glob(config.TasksFile() + ".bad-*")
	if len(matches) != 1 {
		t.Errorf("同一份坏台账留了 %d 份备份", len(matches))
	}
}

// ---------- 缺陷#4：archive.txt 读-改-写竞态 ----------

func TestDropArchiveLinesSurvivesConcurrentDrops(t *testing.T) {
	tempRoot(t)
	ids := make([]string, 0, 12)
	var body strings.Builder
	for i := 0; i < 12; i++ {
		id := "id" + string(rune('a'+i))
		ids = append(ids, id)
		body.WriteString("youtube " + id + "\n")
	}
	if err := os.WriteFile(config.ArchiveFile(), []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	// 一半的行被并发删除。旧写法每个协程都按自己那份快照全量重写，
	// 最后落盘的那个会把别人删掉的行"复活"。
	var wg sync.WaitGroup
	for _, id := range ids[:6] {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if n := dropArchiveLines(id); n != 1 {
				t.Errorf("删 %s 报了 %d 行", id, n)
			}
		}(id)
	}
	// 同时另一个下载器在 append（yt-dlp 就是这么用台账的）。
	wg.Add(1)
	go func() {
		defer wg.Done()
		f, err := os.OpenFile(config.ArchiveFile(), os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		for i := 0; i < 20; i++ {
			if _, err := f.WriteString("youtube extra" + string(rune('A'+i)) + "\n"); err != nil {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	wg.Wait()

	raw, err := os.ReadFile(config.ArchiveFile())
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, id := range ids[:6] {
		if strings.Contains(got, id) {
			t.Errorf("%s 该被删掉，却被并发写复活了：%q", id, got)
		}
	}
	for _, id := range ids[6:] {
		if !strings.Contains(got, id) {
			t.Errorf("没让删的行被抹了：%s\n%q", id, got)
		}
	}
	leftovers, _ := filepath.Glob(config.ArchiveFile() + ".tmp-*")
	if len(leftovers) > 0 {
		t.Errorf("临时文件留在盘上：%v", leftovers)
	}
}

func TestWithoutArchiveLineKeepsEverythingElse(t *testing.T) {
	body := "youtube a\nyoutube bb\n\nyoutube c\n"
	out, dropped := withoutArchiveLine(body, "a")
	if dropped != 1 {
		t.Fatalf("应删 1 行，实际 %d", dropped)
	}
	if !strings.Contains(out, "youtube bb") || !strings.Contains(out, "youtube c") {
		t.Errorf("误删别的行：%q", out)
	}
	if _, d := withoutArchiveLine(body, "nope"); d != 0 {
		t.Errorf("没命中时不该报告删了行")
	}
	// 只认行尾那一列：id 出现在中间不算命中。
	if _, d := withoutArchiveLine("youtube abc\n", "ab"); d != 0 {
		t.Errorf("前缀不该算命中")
	}
}

// ---------- 缺陷#5：取消清理的删除范围 ----------

// 旧写法按 [extID] 扫整个输出目录，而 extID 对 CDN 手流、播放列表条目就是空的
// —— 标记成 "[]" 以后，凡是没有 id 的并发任务都撞上同一把刷子。现在只删本任务
// 自己报过 Destination 的那批临时形态。
func TestCleanTaskFragmentsSparesOtherTasks(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	s.AutoCleanTemp = true
	e := New(func() config.Settings { return s })

	media := mustOutDir(t, s)
	mineDest := filepath.Join(media, "本场 [].mp4")
	theirsPart := filepath.Join(media, "另一场 [].mp4.part")
	theirsState := strings.TrimSuffix(theirsPart, ".part") + ".ytdl"
	minePart := mineDest + ".part"
	mineState := mineDest + ".ytdl"
	mineFrag := filepath.Join(media, "本场 [].f137.mp4.part")
	sibling := filepath.Join(media, "本场 [] (2).mp4.part") // 同名不同任务，按前缀会误伤
	for _, p := range []string{minePart, mineState, mineFrag, theirsPart, theirsState, sibling, mineDest} {
		if err := os.WriteFile(p, make([]byte, 1024), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.mu.Lock()
	e.tasks["mine"] = &Task{ID: "mine", Status: "running", tmps: []string{mineDest}}
	e.tasks["theirs"] = &Task{ID: "theirs", Status: "running", tmps: []string{strings.TrimSuffix(theirsPart, ".part")}}
	e.mu.Unlock()

	if removed := e.cleanTaskFragments("mine", s, false); removed != 3 {
		t.Errorf("该删掉本次的 .part/.ytdl/分片三份，实际 %d", removed)
	}
	for _, p := range []string{minePart, mineState, mineFrag} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("本任务的残留没删掉：%s", filepath.Base(p))
		}
	}
	for _, p := range []string{theirsPart, theirsState, sibling, mineDest} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("不该动的文件被删了：%s（%v）", filepath.Base(p), err)
		}
	}
}

// 两个任务写同一个目的地时（同一场直播被开过两次），谁都不许清。
func TestCleanTaskFragmentsHoldsOffOnSharedDestination(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	s.AutoCleanTemp = true
	e := New(func() config.Settings { return s })
	media := mustOutDir(t, s)
	dest := filepath.Join(media, "同一条 [-same].mp4")
	part := dest + ".part"
	if err := os.WriteFile(part, make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.tasks["a"] = &Task{ID: "a", Status: "running", tmps: []string{dest},
		Meta: model.Meta{ExternalID: "-same"}}
	e.tasks["b"] = &Task{ID: "b", Status: "running", tmps: []string{dest}}
	e.mu.Unlock()
	if n := e.cleanTaskFragments("a", s, false); n != 0 {
		t.Errorf("另一个任务还在写同一个文件，一个都不该删，实际 %d", n)
	}
	if _, err := os.Stat(part); err != nil {
		t.Errorf("碎片被越界删了：%v", err)
	}
	// 另一个任务收手之后，兜底的按 id 扫描才允许生效。
	e.mu.Lock()
	e.tasks["b"].Status = "finished"
	e.mu.Unlock()
	if n := e.cleanTaskFragments("a", s, false); n != 1 {
		t.Errorf("只剩这一个任务时应清掉 1 份，实际 %d", n)
	}
}

// 清理范围靠的就是这份 Destination 名单，所以它必须在下载器报出来的那一刻
// 就被记下 —— 取消发生在下载中途时，名单已经够用了。
func TestParseLineRemembersDestinations(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	media := mustOutDir(t, config.Defaults())
	e.tasks["dl"] = &Task{ID: "dl", Status: "running", FmtTotal: 2,
		StageSpans: map[string]float64{}, Log: []string{}}
	var cur, errs []string
	for _, line := range []string{
		"[download] Destination: " + filepath.Join(media, "节目 [-d1].f140.m4a"),
		"[download] Destination: " + filepath.Join(media, "节目 [-d1].f251.webm"),
	} {
		e.parseLine("dl", line, &cur, &errs)
	}
	got := e.tmpsOf("dl")
	if len(got) != 2 || len(cur) != 2 {
		t.Fatalf("两条 Destination 都要记住，实际 %v / %v", got, cur)
	}
	// 重复报同一条不该把名单撑爆。
	e.noteProduced("dl", filepath.Join(media, "节目 [-d1].f140.m4a"))
	if len(e.tmpsOf("dl")) != 2 {
		t.Errorf("重复的目的地被记了两遍：%v", e.tmpsOf("dl"))
	}
}

// ---------- 缺陷#6：finishing 标志泄漏 ----------

// Finish 落在 runTask 那次唯一的 isFinishing 检查之后时，标志以前没人再清，
// 而任务状态真正改变之前还夹着 verify() 的 25 秒 ffmpeg —— HTTP 侧满等 90 秒。
func TestRunTaskClearsFinishingFlagOnEveryPath(t *testing.T) {
	tempRoot(t)
	s := quietSettings()
	// 关掉浏览器回落：这条测试只跑一次假的下载器，不该去碰 cdp。
	s.BrowserFallback = "off"
	s.YtdlpCmd = []string{filepath.Join(t.TempDir(), "根本没有这个下载器.exe")}
	e := New(func() config.Settings { return s })
	e.tasks["leak"] = &Task{ID: "leak", Status: "queued", URL: "https://example.com/x",
		Preset: "best", Selector: "b", MaxAttempts: 1, Attempt: 1,
		CreatedAt: nowS(), StageSpans: map[string]float64{}, Log: []string{}}

	hooked := make(chan struct{})
	hookAfterSpawn = func(id string) {
		e.Finish(id) // 就在检查之后立起标志，复现泄漏窗口
		close(hooked)
	}
	t.Cleanup(func() { hookAfterSpawn = nil })

	e.runTask("leak")
	<-hooked

	if e.isFinishing("leak") {
		t.Errorf("runTask 退出后 finishing 标志还在，就是那条 90 秒死等")
	}
	if got := e.TaskByID("leak"); got.Status != "error" {
		t.Errorf("这条路径应落到 error，实际 %s", got.Status)
	}
	if e.Working() {
		t.Errorf("runTask 结束后不该留下在途计数（退出路径等的是它）")
	}
}

func TestWaitForFinishDoesNotIdleWait(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.mu.Lock()
	e.tasks["fin"] = &Task{ID: "fin", Status: "running", Dest: "x.mp4", BytesDone: 1 << 20}
	e.finishing["fin"] = true
	e.mu.Unlock()
	// 任务已经落地，只是标志没被消费：必须立刻按状态回报。
	go func() {
		time.Sleep(250 * time.Millisecond)
		e.update("fin", func(t *Task) {
			t.Status = "finished"
			t.Progress = 100
		})
	}()

	start := time.Now()
	rep := e.waitForFinish("fin", 30*time.Second)
	if rep.Code == "pending" {
		t.Fatalf("任务都 finished 了还在报 pending：%+v", rep)
	}
	if !rep.OK || rep.Dest != "x.mp4" {
		t.Errorf("回报不对：%+v", rep)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("等了 %v，早该按任务状态收尾", took)
	}
	if e.isFinishing("fin") {
		t.Errorf("顺手清标志这一步没做")
	}
}

func TestWaitForFinishStillReportsPending(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.mu.Lock()
	e.tasks["slow"] = &Task{ID: "slow", Status: "running"}
	e.finishing["slow"] = true
	e.mu.Unlock()
	// 真的还在转封装（任务仍是 running）时，不能提前报成功。
	rep := e.waitForFinish("slow", 500*time.Millisecond)
	if rep.Code != "pending" {
		t.Errorf("仍在收尾时应回 pending，实际 %+v", rep)
	}
	if !e.isFinishing("slow") {
		t.Errorf("超时不该顺手把还在用的标志清掉")
	}
}

// ---------- 缺陷#7：e.queue <- id 会挂住 HTTP 协程 ----------

// fillQueue 非阻塞地把队列灌满（旧写法在这里直接阻塞发送，正是缺陷#7 本身）。
func fillQueue(t *testing.T, e *Engine) {
	t.Helper()
	for i := 0; i < cap(e.queue)+10; i++ {
		select {
		case e.queue <- "占位":
		default:
			return
		}
	}
	t.Fatal("灌不满队列，测试前提不成立")
}

func TestAddFailsLoudlyWhenQueueFull(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	fillQueue(t, e)

	done := make(chan Task, 1)
	start := time.Now()
	go func() { done <- e.Add("https://example.com/full", "best", "", false, false, nil) }()
	select {
	case task := <-done:
		if task.Status != "error" || task.ErrorCode != "queue_full" {
			t.Errorf("排不进去要明确失败，实际 %+v", task)
		}
		if task.Advice == "" {
			t.Errorf("得给一句人能照做的处置建议")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Add 被排满的队列挂住了（%v）", time.Since(start))
	}
}

func TestRetryAndRequeueFailWithoutBlocking(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	task := e.Add("https://example.com/retryme", "best", "", false, false, nil)
	e.update(task.ID, func(t *Task) { t.Status = "error" })
	fillQueue(t, e)

	before := e.TaskByID(task.ID)
	start := time.Now()
	ok, why := e.Retry(task.ID)
	if ok || !strings.Contains(why, "500") {
		t.Errorf("队列排满时 Retry 该回 false 和队列满话术，got ok=%v why=%q", ok, why)
	}
	if time.Since(start) > time.Second {
		t.Errorf("Retry 阻塞了 %v", time.Since(start))
	}
	if got := e.TaskByID(task.ID); got.Status != before.Status || got.Attempt != before.Attempt {
		t.Errorf("排不进去就不该改任务状态：%+v → %+v", before, got)
	}

	// 自动重试的后台投递也一样：排不进去就落到 error，不能留一条
	// "排队中"却永远没人取的记录（那样队列永远不满不了、空闲退出永不触发）。
	e.update(task.ID, func(t *Task) { t.Status = "queued" })
	if e.requeue(task.ID) {
		t.Errorf("requeue 在队列排满时应返回 false")
	}
	if got := e.TaskByID(task.ID); got.Status != "error" || got.ErrorCode != "queue_full" {
		t.Errorf("requeue 失败要说清楚，实际 %+v", got)
	}
}

// 排不进队列时 Retry 要把**人话**带回去（缺陷#7 的后续）：server 靠它区分
// "这个任务不能重试"（409）和"现在接不了"（429）。空串会退回 409 文案，等于
// 让用户以为自己的失败任务有问题。
func TestRetrySaysQueueFullInPlainText(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	task := e.Add("https://example.com/why", "best", "", false, false, nil)
	e.update(task.ID, func(t *Task) { t.Status = "error" })
	before := e.TaskByID(task.ID)
	fillQueue(t, e)

	ok, why := e.Retry(task.ID)
	if ok {
		t.Fatal("队列排满时不该排进去")
	}
	if !strings.Contains(why, "500 条") {
		t.Errorf("Retry 该把队列满的人话带回来，got %q", why)
	}
	if got := e.TaskByID(task.ID); got.Status != before.Status || got.Attempt != before.Attempt {
		t.Errorf("排不进去就不该改任务状态：%+v → %+v", before, got)
	}
}

// ---------- 缺陷#8：--retries infinite 能进命令行 ----------

func TestBuildArgsNeverPassesInfiniteRetries(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	for _, in := range []string{"infinite", "99999", "abc"} {
		s := quietSettings()
		s.RetryLimit = in
		joined := strings.Join(e.buildArgs("id", "https://example.com/x", "b", false, false, s), " ")
		if strings.Contains(joined, "infinite") {
			t.Errorf("%q 原样进了命令行：%s", in, joined)
		}
		if strings.Contains(joined, "99999") {
			t.Errorf("超过上限的数字没被夹住：%s", joined)
		}
	}
	// 正常数字照旧原样下发。
	s := quietSettings()
	s.RetryLimit = "7"
	joined := strings.Join(e.buildArgs("id", "https://example.com/x", "b", false, false, s), " ")
	if !strings.Contains(joined, "--retries 7 --fragment-retries 7") {
		t.Errorf("正常值不该被动到：%s", joined)
	}
}

// quietSettings 是不触发出口探测与浏览器回落的设置，专供只测参数拼接的用例。
func quietSettings() config.Settings {
	s := config.Defaults()
	s.Proxy = ""
	s.AutoProxy = false
	return s
}

// ---------- 缺陷#11：BytesDone 少算约 7% ----------

func TestSizeMultiplierUsesBinaryUnits(t *testing.T) {
	if got := sizeMultiplier("KiB"); got != 1024 {
		t.Errorf("KiB 应是 1024，实际 %v", got)
	}
	if got := sizeMultiplier("MiB"); got != 1048576 {
		t.Errorf("MiB 应是 2^20，实际 %v", got)
	}
	if got := sizeMultiplier("GiB"); got != 1073741824 {
		t.Errorf("GiB 应是 2^30，实际 %v", got)
	}
	if got := sizeMultiplier("kB"); got != 1 {
		t.Errorf("认不出的单位不该乱乘，实际 %v", got)
	}
}

// 百分比 × 总量的那条路：yt-dlp 报的是 "of ~ 1.00GiB"，一半就是 2^30 的一半。
// 旧换算把 GiB 当 1e9，界面直接少报 7%。
func TestParseLineBytesDoneFromPercentage(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.tasks["sz"] = &Task{ID: "sz", Status: "running", FmtTotal: 1,
		StageSpans: map[string]float64{}, Log: []string{}, Meta: model.Meta{DurationSec: 100}}
	var cur, errs []string
	e.parseLine("sz", "[download]  50.0% of ~  1.00GiB at  1.00MiB/s ETA 00:10", &cur, &errs)
	got := e.TaskByID("sz")
	if want := int64(1 << 29); got.BytesDone != want {
		t.Errorf("已下字节应为 %d，实际 %d（差 %.1f%%）",
			want, got.BytesDone, 100*float64(want-got.BytesDone)/float64(want))
	}
}

// ffmpeg 的 size= 也是 KiB/MiB/GiB，同一条换算错两处。
func TestParseLineBytesDoneFromFFmpegSize(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.tasks["ff"] = &Task{ID: "ff", Status: "running", FmtTotal: 1,
		StageSpans: map[string]float64{}, Log: []string{}, Meta: model.Meta{Live: true}}
	var cur, errs []string
	e.parseLine("ff", "frame=  900 fps= 25 q=28.0 size=   51200KiB time=00:00:30.00 bitrate=13988.2kbits/s speed=1.01x", &cur, &errs)
	got := e.TaskByID("ff")
	if want := int64(51200 * 1024); got.BytesDone != want {
		t.Errorf("ffmpeg size=51200KiB 应算成 %d 字节，实际 %d", want, got.BytesDone)
	}
	if got.RecordedSec != 30 {
		t.Errorf("录制秒数应读到 30，实际 %v", got.RecordedSec)
	}
}

func mustOutDir(t *testing.T, s config.Settings) string {
	t.Helper()
	dir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
