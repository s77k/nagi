package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 这几条测的是 yt-dlp 通路（spawn）与 ffmpeg 直下通路（spawnFFmpeg）合并出来的
// 那台共用的子进程机械：登记 → 逐行 → 日志/数字分流 → 摘除。
//
// 为什么值得单独钉住：两条通路各自跑通了很多次，但真正会出错的是它们**共用**的
// 那半截 —— 少了登记，「取消」「结束并保存」找不到进程，只能干等 ffmpeg 自己退；
// 少了摘除，重开同一条任务会把上一个进程指针盖掉；日志分流写反，直播卡片展开就是
// 满屏 key=value。这三种都不是报错，是静默给一个不对劲的样子。

func childTask(e *Engine, id string) {
	e.mu.Lock()
	e.tasks[id] = &Task{ID: id, Status: "running", Meta: model.Meta{}, StageSpans: map[string]float64{}}
	e.mu.Unlock()
}

// 进度行要变成数字，但不能变成日志；正常日志两样都要保住。
func TestSharedPumpSplitsProgressFromLog(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "pump1"
	childTask(e, id)

	rc, errs, tail := e.spawnFFmpeg(id, []string{"cmd.exe", "/c",
		"echo out_time_ms=2000000 & echo total_size=987654 & echo progress=continue & echo frame=   12 fps=0.0 q=-1.0 size=       0kB"})
	if rc != 0 {
		t.Fatalf("假 ffmpeg 应正常退出，rc=%d errs=%v", rc, errs)
	}
	got := e.TaskByID(id)
	if got.RecordedSec != 2 {
		t.Errorf("out_time_ms 应换算成 2 秒，实际 %v", got.RecordedSec)
	}
	if got.BytesDone != 987654 {
		t.Errorf("total_size 应进 BytesDone，实际 %d", got.BytesDone)
	}
	for _, junk := range []string{"out_time_ms=", "total_size=", "progress="} {
		for _, line := range tail {
			if strings.HasPrefix(line, junk) {
				t.Fatalf("进度行漏进日志了（卡片展开就是一满屏 key=value）：%q", line)
			}
		}
	}
	if len(tail) != 1 || !strings.HasPrefix(tail[0], "frame=") {
		t.Fatalf("frame= 那行是正常日志，必须留下，实际 tail=%q", tail)
	}
}

// yt-dlp 那条通路的 tail 上限是 400 行，而且留的是**最新**的 400 行。
// 方向写反（留最旧的）在盘上完全看不出来，只有卡片一展开才露馅，所以钉在这里。
func TestSpawnTailKeepsTheNewestLines(t *testing.T) {
	tempRoot(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "log.txt")
	var b strings.Builder
	for i := 1; i <= 450; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	b.WriteString("[download] Destination: a.f140.m4a\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	e := newEngine()
	const id = "pump2"
	childTask(e, id)

	rc, errs, tail, current := e.spawn(id, []string{"cmd.exe", "/c", "type", path}, quietSettings())
	if rc != 0 {
		t.Fatalf("type 应正常退出，rc=%d errs=%v", rc, errs)
	}
	if len(tail) != 400 {
		t.Fatalf("tail 应被压到 400 行，实际 %d", len(tail))
	}
	if tail[0] != "line 52" || tail[399] != "[download] Destination: a.f140.m4a" {
		t.Errorf("留下的应是最新 400 行，实际首=%q 尾=%q", tail[0], tail[399])
	}
	// 逐行解析器仍然吃到每一行：这行会把文件名记进 current。
	if len(current) == 0 {
		t.Errorf("[download] Destination 没进 current，说明逐行解析没跑在这条通路上")
	}
}

// 进程必须"跑着的时候在名册上、退场的时候从名册上消失"。这条测的是取消：
// 用户按停止之后 20 秒的等待一秒都不该有。
func TestCancelKillsTheChildAndDeregistersIt(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "pump3"
	childTask(e, id)

	type result struct {
		rc   int
		tail []string
	}
	done := make(chan result, 1)
	go func() {
		rc, _, tail := e.spawnFFmpeg(id, []string{"cmd.exe", "/c",
			"echo started & ping -n 20 127.0.0.1 >nul & echo finished"})
		done <- result{rc, tail}
	}()

	deadline := time.Now().Add(8 * time.Second)
	for {
		e.mu.Lock()
		registered := e.procs[id]
		e.mu.Unlock()
		if registered != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("进程一直没登记进 e.procs —— 「取消」和「结束并保存」都找不到它")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !e.Cancel(id) {
		t.Fatal("Cancel 没受理这条任务")
	}
	select {
	case r := <-done:
		if r.rc == 0 {
			t.Errorf("被杀掉的子进程不该报成功退出，rc=%d", r.rc)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("取消之后子进程还在跑：killTree 没被执行（那条 ping 要 20 秒）")
	}

	e.mu.Lock()
	left := e.procs[id]
	e.mu.Unlock()
	if left != nil {
		t.Errorf("子进程退出后还挂在 e.procs 上，重开同 id 会盖掉指针")
	}
}

// 空命令这句话是界面能看到的，合并时从两份实现里收成一份，措辞不许变。
func TestStartChildRejectsEmptyArgs(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "pump4"
	childTask(e, id)

	if _, err := e.startChild(id, nil, config.ChildEnv()); err == nil || err.Error() != "空命令" {
		t.Errorf("空命令应原话回「空命令」，实际 %v", err)
	}
	rc, errs, tail := e.spawnFFmpeg(id, nil)
	if rc != 127 || len(errs) != 1 || errs[0] != "空命令" || tail != nil {
		t.Errorf("rc=%d errs=%q tail=%q，应为 127 + 空命令 + 无日志", rc, errs, tail)
	}
	yrc, yerrs, ytail, ycur := e.spawn(id, nil, quietSettings())
	if yrc != 127 || len(yerrs) != 1 || yerrs[0] != "空命令" || ytail != nil || ycur != nil {
		t.Errorf("yt-dlp 通路对空命令的返回应与 ffmpeg 通路一致：%d %q %q %q", yrc, yerrs, ytail, ycur)
	}
}

// 停止信号抢在起进程之前时，一个字节都不许起 —— 那段窗口里 e.procs 还没有它，
// killTree 无从下手。用"根本不存在的程序"当饵：闸没生效的话报错会是"找不到文件"，
// 生效了才是「已停止」，两者分得干干净净，不落盘、不联网。
func TestStartChildRefusesAfterStop(t *testing.T) {
	tempRoot(t)
	const id = "pump7"

	e := newEngine()
	childTask(e, id)
	if !e.Cancel(id) {
		t.Fatal("Cancel 没受理这条任务")
	}
	if _, err := e.startChild(id, []string{"肯定没有这个程序.exe"}, config.ChildEnv()); err == nil ||
		!strings.Contains(err.Error(), "已停止") {
		t.Errorf("取消之后 startChild 应直接拒：%v", err)
	}
	if rc, errs, _ := e.spawnFFmpeg(id, []string{"肯定没有这个程序.exe"}); rc != 127 ||
		len(errs) != 1 || !strings.Contains(errs[0], "已停止") {
		t.Errorf("取消后 spawnFFmpeg 应回 127 + 已停止，实际 rc=%d errs=%q", rc, errs)
	}

	// 「结束并保存」是另一种停止，闸口也一样。
	e2 := newEngine()
	childTask(e2, "pump8")
	if !e2.Finish("pump8") {
		t.Fatal("Finish 没受理这条任务")
	}
	if _, err := e2.startChild("pump8", []string{"肯定没有这个程序.exe"}, config.ChildEnv()); err == nil ||
		!strings.Contains(err.Error(), "已停止") {
		t.Errorf("结束并保存之后 startChild 应直接拒：%v", err)
	}
}

// 一条只有 \r 没有 \n 的 chunk 必须拆成多次交付。这是"已录时长越走越慢"那个老 bug
// 的根（进度行用 \r 重画，一次 ReadString 能带回十几条），所以直接喂字节给
// pumpChild，不经过子进程 —— 想要多少条就多少条，落点精确。
func TestPumpSplitsCarriageReturnsAndKeepsTheNewest(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "pump5"
	childTask(e, id)

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		// 三条只用 \r 隔开，末尾才来一个 \n —— ffmpeg/yt-dlp 刷进度就是这个样子。
		pw.WriteString("out_time_ms=1000000\rout_time_ms=2000000\rout_time_ms=3000000\n")
		pw.Close()
	}()

	var seen []string
	tail := e.pumpChild(id, &child{cmd: exec.Command("cmd.exe"), pr: pr}, 300,
		func(string) bool { return false }, func(line string) { seen = append(seen, line) })
	if len(seen) != 3 {
		t.Fatalf("一次读里的 3 条 \\r 进度要拆成 3 次交付，实际 %d 次：%q", len(seen), seen)
	}
	if seen[2] != "out_time_ms=3000000" {
		t.Errorf("最后交付的应是最新那条时钟，实际 %q", seen[2])
	}
	// 顺带钉住"不进日志的行照样交给解析器"：分轨直播的秒数与字节数全靠它。
	if len(tail) != 0 {
		t.Errorf("keep 全 false 时 tail 应是空的，实际 %q", tail)
	}
}

// 停止（isFinishing）必须在**下一行**就生效，而且那一刻已经收到的行不能再交给
// 解析器 —— 「结束并保存」抢的就是这一刻，晚一行的话 salvage 看到的 .part 会多出
// 几百毫秒没人负责的内容。
func TestPumpStopsAtOnceWhenStopping(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "pump6"
	childTask(e, id)

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		pw.WriteString("第一行\n第二行\n第三行\n")
		pw.Close()
	}()
	// 立起"结束并保存"标志：pump 读到第一行就该收手。
	if !e.Finish(id) {
		t.Fatal("Finish 没受理这条任务")
	}

	var seen []string
	tail := e.pumpChild(id, &child{cmd: exec.Command("cmd.exe"), pr: pr}, 300,
		func(string) bool { return true }, func(line string) { seen = append(seen, line) })
	if len(seen) != 0 {
		t.Errorf("已经按下停止了，解析器不该再收到任何一行：%q", seen)
	}
	if len(tail) == 0 {
		t.Errorf("停止前那一行仍要留在日志里（界面靠它说最后发生了什么）")
	}
}
