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
	"nagi/internal/textutil"
)

func TestFFmpegMuxer(t *testing.T) {
	cases := map[string]string{
		"a/b/x.mp4": "mp4", "x.m4a": "mp4", "x.mov": "mp4",
		"x.mkv": "matroska", "x.webm": "webm", "x.MP4": "mp4",
		"x.ts": "mpegts", "x.txt": "", "x": "",
	}
	for in, want := range cases {
		if got := ffmpegMuxer(in); got != want {
			t.Errorf("ffmpegMuxer(%q) = %q, want %q", in, got, want)
		}
	}
}

// A live HLS capture lands as mpegts while yt-dlp's chosen name says .mp4. The
// salvage must notice that mismatch instead of shipping a lying extension.
func TestContainerMatches(t *testing.T) {
	cases := []struct {
		format, target string
		want           bool
	}{
		{"mpegts", "x.mp4", false},
		{"mp4", "x.mp4", true},
		{"mov,mp4,m4a,3gp", "x.mp4", true},
		{"matroska,webm", "x.mkv", true},
		{"matroska,webm", "x.mp4", false},
		{"mpegts", "x.ts", true},
	}
	for _, c := range cases {
		if got := containerMatches(c.format, c.target); got != c.want {
			t.Errorf("containerMatches(%q, %q) = %v, want %v", c.format, c.target, got, c.want)
		}
	}
}

func TestIsPartialFile(t *testing.T) {
	yes := []string{"x.mp4.part", "x.mkv.part", "x.f140.m4a.part", "x.ts.part"}
	no := []string{"x.mp4", "x.mp4.info.json", "x.webp", "x.ytdl", "x.mp4.part-Frag3", "notes.txt"}
	for _, p := range yes {
		if !isPartialFile(p) {
			t.Errorf("%s 应算半成品", p)
		}
	}
	for _, p := range no {
		if isPartialFile(p) {
			t.Errorf("%s 不该算半成品", p)
		}
	}
}

// The scan is keyed on the bracketed external id, and must not pick up another
// link's files or the resume state.
func TestPartialFilesFindsOnlyThisLink(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	want := filepath.Join(dir, "media", "节目 2026-10-28 12_25 [-abc].mp4.part")
	other := filepath.Join(dir, "media", "别的 2026-10-28 [-xyz].mp4.part")
	// .ytdl 与 .part 同名不同后缀，是 yt-dlp 真实的续传形态。
	state := strings.TrimSuffix(want, ".part") + ".ytdl"
	done := strings.TrimSuffix(want, ".part")
	for _, p := range []string{want, other, state, done} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := partialFiles(config.Defaults(), "-abc", nil)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("只该找到本链接的 .part，实际 %v", got)
	}
	dropResumeFiles([]string{want}, nil)
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Errorf(".ytdl 应被清掉")
	}
	if _, err := os.Stat(want); err != nil {
		t.Errorf("清理 .ytdl 不该动到 .part：%v", err)
	}
}

// 缺陷#5：删除范围必须是"本次这个任务真正产生的文件"。旧写法拿 [extID] 扫整个
// 输出目录，而 extID 对 CDN 手流、播放列表条目这些链接就是空的 —— 于是标记是
// "[]"，凡是没有 id 的并发任务都撞上同一把刷子。删掉别人的 .ytdl 意味着下次
// --continue 从头重录，删掉 .part 就是直接吃掉几十分钟素材。
func TestDropResumeFilesSparesConcurrentTask(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	media := filepath.Join(dir, "media")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(media, "本场 [].mp4.part")
	mineState := filepath.Join(media, "本场 [].mp4.ytdl")
	theirs := filepath.Join(media, "另一场 [].mp4.part")
	theirsState := filepath.Join(media, "另一场 [].mp4.ytdl")
	for _, p := range []string{mine, mineState, theirs, theirsState} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 只交给它本次这一段的路径，等价于 salvage 里拿到的 candidates。
	dropResumeFiles([]string{mine}, []string{strings.TrimSuffix(mine, ".part")})

	if _, err := os.Stat(mineState); !os.IsNotExist(err) {
		t.Errorf("本次片段的 .ytdl 应被清掉")
	}
	for _, p := range []string{theirs, theirsState} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("并发任务的文件被越界删了：%s（%v）", filepath.Base(p), err)
		}
	}
}

// 同一条 extID 上，salvage 全程都不能被删除式清理追上（缺陷#1 的素材侧）。
// 这里跑的是真 ffmpeg：转封装还在写 .nagi-remux.mp4 时叫停 CleanTemp，
// 断言它一个字节都没删掉，且 salvage 最后照常交出成品。
func TestCleanTempSparesSalvageInProgress(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() {
		config.SetRoot(old)
	})

	part := makeNamedTruncatedTS(t, dir, "收尾中 [-wclean].mp4.part")
	// 续传状态一并放进去：它也在保护范围内。
	state := strings.TrimSuffix(part, ".part") + ".ytdl"
	if err := os.WriteFile(state, []byte("[YDL]"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := config.Defaults()
	s.FfmpegPath = repoFFmpeg(t)
	e := New(func() config.Settings { return s })
	e.tasks["wc"] = &Task{ID: "wc", Status: "running",
		Meta: model.Meta{ExternalID: "-wclean", Live: true, Title: "收尾中"}}

	type result struct {
		rep FinishReport
	}
	done := make(chan result, 1)
	go func() {
		r := result{rep: e.salvage("wc", s, nil)}
		done <- r
	}()

	// 等 salvage 真的进场（保护位与在途计数都是它自己登记的）。
	deadline := time.Now().Add(10 * time.Second)
	for !e.Working() {
		if time.Now().After(deadline) {
			t.Fatal("salvage 没登记在途计数")
		}
		time.Sleep(10 * time.Millisecond)
	}
	removed, freed, errs := e.CleanTemp()
	if removed != 0 || freed != 0 {
		t.Errorf("salvage 期间 CleanTemp 删了 %d 项 / %d 字节，一项都不许动（%v）", removed, freed, errs)
	}

	res := <-done
	if !res.rep.OK {
		t.Fatalf("salvage 被清理打断了：%+v", res.rep)
	}
	if st, err := os.Stat(res.rep.Dest); err != nil || st.Size() < 64*1024 {
		t.Errorf("成品没保住：%v %v", err, st)
	}
	if e.Working() {
		t.Errorf("salvage 结束后在途计数要归零")
	}
	if e.guardedHit(part) || e.guardedHit(res.rep.Dest) {
		t.Errorf("salvage 结束后保护位要释放，否则这些文件永远清不掉")
	}
}

// 对照：没有在途 salvage 时，同样的 .part 是会被 CleanTemp 删掉的。
// 配上上一条测试，才说明"跳过"是真保护而不是扫描没找到东西。
func TestCleanTempDeletesUnprotectedFragment(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	part := filepath.Join(dir, "media", "无人在录 [-nobody].mp4.part")
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	s := config.Defaults()
	e := New(func() config.Settings { return s })
	if removed, _, _ := e.CleanTemp(); removed == 0 {
		t.Fatalf("没人认领的 .part 应被删掉")
	}
	if _, err := os.Stat(part); err == nil {
		t.Errorf("CleanTemp 没删掉孤立 .part")
	}
}

// ffmpeg writes file names in the console codepage, so its stderr arrives as
// bytes that are not valid UTF-8 and would render as a run of replacement
// characters inside a Chinese sentence.
func TestReadable(t *testing.T) {
	if got := readable("Error opening 节目\r\nlast line ok"); got != "last line ok" {
		t.Errorf("应只留最后一行，实际 %q", got)
	}
	junk := "path " + string([]byte{0xff, 0xfe, 0x00}) + " tail"
	got := readable(junk)
	if strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("不该留下替换字符：%q", got)
	}
	if !strings.Contains(got, "path") || !strings.Contains(got, "tail") {
		t.Errorf("可读部分被吃掉了：%q", got)
	}
}

func TestClock(t *testing.T) {
	cases := map[float64]string{
		0: "0:00", 45: "0:45", 129: "2:09", 3599: "59:59", 3661: "1:01:01", -5: "0:00",
	}
	for in, want := range cases {
		if got := clock(in); got != want {
			t.Errorf("clock(%v) = %s, want %s", in, got, want)
		}
	}
}

// repoFFmpeg locates the bundled ffmpeg from the test's package directory so the
// salvage test can run without depending on PATH.
func repoFFmpeg(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "bin", "ffmpeg.exe"))
	if err != nil {
		t.Skip(err.Error())
	}
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		t.Skip("没有随仓 ffmpeg，跳过转封装测试")
	}
	return p
}

// makeDamagedTS 用随仓的 ffmpeg 现场造一段 MPEG-TS，然后**掐掉末尾 25%** ——
// 这就是录像机被 kill 时留在盘上的样子：最后一个分片只写了一半。
//
// 以前这条测试依赖一个外部样本 D:/work/fixture/sample.part。那份样本在 10-28 的
// 全盘清理里没了，于是测试每天都在"跳过"，全绿里其实掺着一个从没跑过的用例。
func makeDamagedTS(t *testing.T, path string, seconds int) int64 {
	t.Helper()
	ff := repoFFmpeg(t)
	full := path + ".full"
	cmd := exec.Command(ff, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc=duration=%d:size=640x360:rate=25", seconds),
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", seconds),
		"-c:v", "libx264", "-preset", "ultrafast", "-b:v", "600k", "-g", "50",
		"-c:a", "aac", "-b:a", "96k", "-f", "mpegts", full)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(full)
		t.Skipf("本机 ffmpeg 造不出长样本：%v %s", err, textutil.Clip(string(out), 160, ""))
	}
	st, err := os.Stat(full)
	if err != nil || st.Size() < 1<<20 {
		_ = os.Remove(full)
		t.Skipf("造出来的样本太小，不像真实录像：%+v %v", st, err)
	}
	keep := st.Size() * 3 / 4
	f, err := os.OpenFile(full, os.O_RDWR, 0o644)
	if err != nil {
		_ = os.Remove(full)
		t.Fatal(err)
	}
	if err := f.Truncate(keep); err != nil {
		f.Close()
		_ = os.Remove(full)
		t.Fatal(err)
	}
	f.Close()
	if err := os.Rename(full, path); err != nil {
		_ = os.Remove(full)
		t.Fatal(err)
	}
	return keep
}

// TestSalvageOnDamagedLiveSample 走的是真正 ship 出去的那条路：一段被中途掐掉的
// 长 TS，躺在**完整的条目目录**里（直播录制/<站点>/<标题> [id]/），旁边还有 .ytdl
// 断点状态。
//
// 它比别的 salvage 用例多覆盖三件事：文件够长（尾部校验靠 `-ss` 前置才有恒定成本，
// 29 秒的短片验不出来）、尾巴是真损坏的（不是刚好完整的容器）、以及半成品在子目录里
// 递归扫描还找不找得到 —— 一条目一文件夹之后，最后这条是最容易悄悄坏掉的。
func TestSalvageOnDamagedLiveSample(t *testing.T) {
	dir := tempRoot(t)
	ff := repoFFmpeg(t)

	const id = "-cS62s3eW_s"
	title := "某直播 2026-10-28 12_08"
	item := filepath.Join(dir, "media", "直播录制", "youtube", title+" ["+id+"]")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(item, title+"-p1.mp4.part")
	state := filepath.Join(item, title+"-p1.mp4.ytdl")
	written := makeDamagedTS(t, part, 90)
	if err := os.WriteFile(state, []byte("[YDL-...]"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := config.Defaults()
	s.FfmpegPath = ff
	e := New(func() config.Settings { return s })
	e.tasks["t1"] = &Task{ID: "t1", Status: "running",
		Meta: model.Meta{ExternalID: id, Live: true, Title: title}}

	rep := e.salvage("t1", s, nil)
	if !rep.OK {
		t.Fatalf("salvage 失败：%+v", rep)
	}
	if !rep.Remuxed {
		t.Errorf("TS→MP4 应走转封装，实际按改名处理：%s", rep.Note)
	}
	if !strings.HasSuffix(strings.ToLower(rep.Dest), ".mp4") {
		t.Errorf("成品应是 .mp4，实际 %s", rep.Dest)
	}
	if filepath.Dir(rep.Dest) != item {
		t.Errorf("成品该留在原条目目录里，实际 %s（应在 %s）", rep.Dest, item)
	}
	st, err := os.Stat(rep.Dest)
	if err != nil {
		t.Fatalf("成品不存在：%v", err)
	}
	if st.Size() < written/2 {
		t.Errorf("成品比截断后的片段小太多：%d vs %d", st.Size(), written)
	}

	// 成品自己必须读得出一个合理的时长：源 90 秒、留下 3/4 的字节，容得下尾部
	// 回退让出的那点（每让 2 秒、最多 5 次）。读不出来或短得离谱，都说明转封装
	// 把可用的内容弄丢了。
	format, dur := probeWithFFmpeg(ff, rep.Dest)
	if dur <= 0 {
		t.Errorf("成品读不出时长（容器 %q），素材等于不可用：%s", format, rep.Dest)
	} else if dur < 45 || dur > 92 {
		t.Errorf("成品时长不合理：%v 秒（源 90 秒，只留了 3/4 字节）", dur)
	}
	// 断连自动保存之后卡片要显示"已录多久"，这个数由 salvage 报回来。
	if rep.Seconds > 0 && (rep.Seconds < 45 || rep.Seconds > 92) {
		t.Errorf("报回来的已录时长不合理：%v 秒", rep.Seconds)
	}
	for _, leftover := range []string{part, state} {
		if _, err := os.Stat(leftover); err == nil {
			t.Errorf("结束后不该再有临时文件：%s", filepath.Base(leftover))
		}
	}
	if strings.ContainsRune(rep.Note, '\ufffd') {
		t.Errorf("提示里混进了非法字符：%q", rep.Note)
	}
	t.Logf("salvage ok：%s | 容器 %s | 成品 %.1f MB / %.0f 秒 | 报回已录 %.0f 秒 | %s",
		filepath.Base(rep.Dest), format, float64(st.Size())/1e6, dur, rep.Seconds, rep.Note)
}

// freePath is shared by the completion rename and the salvage path; both must
// agree on the " (2)" convention or the two code paths drift apart.
func TestFreePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.mp4"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x (2).mp4"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := freePath(dir, "x.mp4", "mp4")
	if filepath.Base(got) != "x (3).mp4" {
		t.Errorf("应跳过已占用的 (2)，实际 %s", filepath.Base(got))
	}
	if freePath(dir, "brand-new.mp4", "mp4") != filepath.Join(dir, "brand-new.mp4") {
		t.Errorf("没撞名时不该改名")
	}
}

// A2: re-recording the same live stream produces an identical title+id name.
// The salvage must never replace the earlier finished file.
func TestSalvageDoesNotOverwriteExisting(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	media := filepath.Join(dir, "media")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(media, "节目 [-abc].mp4")
	original := []byte("FIRST RECORDING MUST SURVIVE")
	if err := os.WriteFile(first, original, 0o644); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(media, "节目 [-abc].mp4.part")
	// Above the 64 KB floor the salvage enforces for "is there real content here".
	if err := os.WriteFile(part, make([]byte, 128*1024), 0o644); err != nil {
		t.Fatal(err)
	}

	s := config.Defaults()
	e := New(func() config.Settings { return s })
	e.tasks["t1"] = &Task{ID: "t1", Status: "running", Meta: model.Meta{ExternalID: "-abc"}}

	rep := e.salvage("t1", s, nil)
	if !rep.OK {
		t.Fatalf("salvage 失败：%+v", rep)
	}
	if strings.EqualFold(rep.Dest, first) {
		t.Fatalf("覆盖了上一次的成品：%s", rep.Dest)
	}
	got, err := os.ReadFile(first)
	if err != nil || string(got) != string(original) {
		t.Errorf("原成品被改动：%q %v", got, err)
	}
	if !strings.Contains(filepath.Base(rep.Dest), "(2)") {
		t.Errorf("撞名应加 (2)，实际 %s", filepath.Base(rep.Dest))
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Errorf(".part 应已被转正，实际还在")
	}
}

// makeTruncatedTS writes a short MPEG-TS with ffmpeg and then cuts bytes off the
// end, which is exactly what a killed live recorder leaves behind: the last
// fragment half written. Returns the path to the fake ".part".
func makeTruncatedTS(t *testing.T, dir string) string {
	t.Helper()
	ff := repoFFmpeg(t)
	part := filepath.Join(dir, "media", "节目 [-wmtail].mp4.part")
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ff, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=30:size=640x360:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=30",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "50", "-c:a", "aac",
		"-f", "mpegts", part)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("本机 ffmpeg 造不出测试切片：%v %s", err, textutil.Clip(string(out), 160, ""))
	}
	st, err := os.Stat(part)
	if err != nil || st.Size() < 200*1024 {
		t.Skipf("测试切片过小：%+v %v", st, err)
	}
	// Cut the tail so the last video frame is half-written.
	f, err := os.OpenFile(part, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(st.Size() - 40*1024); err != nil {
		t.Fatal(err)
	}
	return part
}

// The watermark end to end: a truncated live capture must come out as a file
// whose tail decodes cleanly, having surrendered as few seconds as it can.
func TestSalvageRollsBackDamagedTail(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	part := makeTruncatedTS(t, dir)
	ffmpeg := repoFFmpeg(t)
	s := config.Defaults()
	s.FfmpegPath = ffmpeg
	e := New(func() config.Settings { return s })
	e.tasks["wm"] = &Task{ID: "wm", Status: "running",
		Meta: model.Meta{ExternalID: "-wmtail", Live: true, Title: "节目"}}

	rep := e.salvage("wm", s, nil)
	if !rep.OK {
		t.Fatalf("salvage 失败：%+v", rep)
	}
	if !rep.Remuxed {
		t.Errorf("应做封装转换，实际按改名处理：%s", rep.Note)
	}
	if rep.Seconds <= 0 || rep.Seconds >= 29.06 {
		t.Errorf("应裁掉受损尾部（源 29.06 秒），实际报 %v 秒", rep.Seconds)
	}
	// Only a couple of seconds should have been surrendered.
	if rep.Seconds < 29.06-12 {
		t.Errorf("回退过头，让出了 %.2f 秒", 29.06-rep.Seconds)
	}
	if !validateTail(ffmpeg, rep.Dest, rep.Seconds) {
		t.Errorf("成品尾部仍解不开：%s", rep.Dest)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Errorf("原 .part 应已被清走")
	}
	// 段账本已在 10-29 撤销（§7.4）：这里以前还断言"账本记下这一段 / 编码参数
	// 供合并判断"。尾部能否解开由上面的 validateTail 直接证明，不需要中间人。
}

// makeNamedTruncatedTS 与 makeTruncatedTS 一样，但文件名可控：需要同一 extID 下
// 并排放两个 .part 才能问到"两段到底怎么入账"。
func makeNamedTruncatedTS(t *testing.T, dir, name string) string {
	t.Helper()
	ff := repoFFmpeg(t)
	part := filepath.Join(dir, "media", name)
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ff, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=20:size=640x360:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=20",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "50", "-c:a", "aac",
		"-f", "mpegts", part)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("本机 ffmpeg 造不出测试切片：%v %s", err, textutil.Clip(string(out), 160, ""))
	}
	if st, err := os.Stat(part); err != nil || st.Size() < 200*1024 {
		t.Skipf("测试切片过小：%+v %v", st, err)
	}
	return part
}

// 两个 .part 并排结束时会发生什么，钉成可执行的事实。
//
// 10-29 之前这里断言的是"账本只记主段"（#59 的另一半）。段账本整套撤销之后，
// 剩下的真问题是：salvage 必须把两个半成品都转正、都要报出来，而且**不许再写
// 任何账本文件** —— 最后这条是对撤销决定的守卫，谁想复活账本会先在这里撞红。
func TestSalvageTwoPartsTurnsBothIntoFiles(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	p1 := makeNamedTruncatedTS(t, dir, "节目一 [-w2part].mp4.part")
	p2 := makeNamedTruncatedTS(t, dir, "节目二 [-w2part].mp4.part")

	s := config.Defaults()
	s.FfmpegPath = repoFFmpeg(t)
	e := New(func() config.Settings { return s })
	e.tasks["two"] = &Task{ID: "two", Status: "running",
		Meta: model.Meta{ExternalID: "-w2part", Live: true, Title: "节目"}}

	rep := e.salvage("two", s, nil)
	if !rep.OK {
		t.Fatalf("salvage 失败：%+v", rep)
	}
	for _, p := range []string{p1, p2} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s 应已被转正，不该还顶着 .part", filepath.Base(p))
		}
	}
	if rep.Salvaged != 2 {
		t.Errorf("两个半成品都该算 salvaged，实际 %d：%s", rep.Salvaged, rep.Note)
	}
	if st, err := os.Stat(rep.Dest); err != nil || st.IsDir() || st.Size() == 0 {
		t.Errorf("Dest 必须是一个真存在的成品：%q %v", rep.Dest, err)
	}
	if rep.Bytes <= 0 {
		t.Errorf("总字节该是两个文件之和，实际 %d", rep.Bytes)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "segments.json")); err == nil {
		t.Error("段账本已撤销，不该再有 data/segments.json")
	}
}

// makeTrack 造一条"只带一种媒体"的成品，文件名可控，用来模拟 yt-dlp 被中途
// 掐掉时留在盘上的分轨件（标题 [id].f140.mp4 = 画面，f251 = 声音）。
func makeTrack(t *testing.T, dir, name, kind string) string {
	t.Helper()
	ff := repoFFmpeg(t)
	out := filepath.Join(dir, "media", name)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"-y", "-hide_banner", "-loglevel", "error"}
	if kind == "v" {
		args = append(args, "-f", "lavfi", "-i", "testsrc=duration=12:size=640x360:rate=25",
			"-c:v", "libx264", "-preset", "ultrafast", "-g", "50", "-an", "-f", "mp4")
	} else {
		args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:duration=12",
			"-c:a", "aac", "-vn", "-f", "mp4")
	}
	args = append(args, out)
	if b, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
		t.Skipf("本机 ffmpeg 造不出分轨：%v %s", err, textutil.Clip(string(b), 160, ""))
	}
	return out
}

// 一次「结束并保存」留下视/音两条分轨时，必须并成一个 标题 [id].mp4，
// 并把两条源件清走。合并结果必须比单独的画面轨大 —— 这是"声音真的并进来了"
// 最省事的证据。
func TestSalvageMergesTwoTracks(t *testing.T) {
	dir := tempRoot(t)
	v := makeTrack(t, dir, "节目 [-mt].f140.mp4.part", "v")
	a := makeTrack(t, dir, "节目 [-mt].f251.mp4.part", "a")
	vBytes := sizeOf(v)
	if vBytes == 0 {
		t.Fatal("画面轨没造出来")
	}

	s := config.Defaults()
	s.FfmpegPath = repoFFmpeg(t)
	e := New(func() config.Settings { return s })
	e.mu.Lock()
	e.tasks["m"] = &Task{ID: "m", Status: "running",
		Meta: model.Meta{ExternalID: "-mt", Live: false, Title: "节目"}}
	e.mu.Unlock()

	rep := e.salvage("m", s, nil)
	if !rep.OK {
		t.Fatalf("salvage 失败：%+v", rep)
	}
	if rep.Salvaged != 1 {
		t.Fatalf("两条分轨该并成一个文件，实际报 %d 个：%s", rep.Salvaged, rep.Note)
	}
	if got := filepath.Base(rep.Dest); got != "节目 [-mt].mp4" {
		t.Errorf("合并产物该摘掉格式号，实际 %q（note：%s）", got, rep.Note)
	}
	for _, p := range []string{v, a} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s 合并后该被清走", filepath.Base(p))
		}
	}
	if sizeOf(rep.Dest) <= vBytes {
		t.Errorf("合并结果 %d 字节不大于画面轨 %d 字节，声音没并进去", sizeOf(rep.Dest), vBytes)
	}
	if _, dur := probeWithFFmpeg(s.FfmpegPath, rep.Dest); dur < 10 || dur > 14 {
		t.Errorf("合并后时长应还是约 12 秒，实际 %v", dur)
	}
}

// 合并失败时最怕的不是"没合上"，是**悄悄留下第二份文件还报成功**。
// 这条钉两件可达成的事：返回错误、两条源件一根都不许动。
// （"半成品不许留"那一支本地造不出确定性场景：现代 ffmpeg 对 opus/vorbis 进 mp4
// 都照收，试过两种输入都在开输出文件之前就退掉了。所以不写那条断言，也不留那段代码。）
//
// 让它注定失败的办法很省：把"ffmpeg"指到随仓的 **ffprobe.exe** 上 —— 那是个真实
// 存在的二进制，但它不认 -c copy 这套参数，所以必然非零退出，不用依赖任何外部状态。
func TestMergeSalvagedFailureKeepsBothSources(t *testing.T) {
	dir := tempRoot(t)
	v := makeTrack(t, dir, "节目 [-ms].f140.mp4.part", "v")
	a := makeTrack(t, dir, "节目 [-ms].f251.mp4.part", "a")

	wrong := filepath.Join(filepath.Dir(repoFFmpeg(t)), "ffprobe.exe")
	if _, err := os.Stat(wrong); err != nil {
		t.Skip("没有随仓 ffprobe，造不出注定的合并失败")
	}

	e := New(func() config.Settings { return config.Defaults() })
	segs := []savedPiece{{File: v, Dur: 12, Bytes: sizeOf(v)}, {File: a, Dur: 12, Bytes: sizeOf(a)}}
	if _, err := e.mergeSalvaged(wrong, segs); err == nil {
		t.Fatal("拿 ffprobe 当 ffmpeg 用，合并居然报成功")
	}
	for _, p := range []string{v, a} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("合并没成，源文件 %s 却被弄走了", filepath.Base(p))
		}
	}
}
