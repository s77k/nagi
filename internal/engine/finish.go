package engine

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/naming"
	"nagi/internal/proc"
	"nagi/internal/textutil"
)

// "结束并保存" —— stopping a recording early and keeping what was captured.
//
// A live stream has no total to report progress against, and killing yt-dlp
// leaves a `.part` behind that the normal cleanup path deletes. So this does the
// opposite of cleanup: stop the tree, find what was written, and turn it into a
// file the user can actually open.

// FinishReport is what the UI gets back after a stop-and-save.
type FinishReport struct {
	OK        bool    `json:"ok"`
	Dest      string  `json:"dest"`
	Bytes     int64   `json:"bytes"`
	Seconds   float64 `json:"seconds"`
	Remuxed   bool    `json:"remuxed"`
	Salvaged  int     `json:"salvaged"`
	Code      string  `json:"code"`
	ErrorText string  `json:"error"`
	Note      string  `json:"note"`
}

// Finish asks a running task to stop and keep its output. The actual salvage
// happens in runTask once the child process is confirmed dead, because that is
// the only point where the file handles have been released.
func (e *Engine) Finish(id string) bool {
	e.mu.Lock()
	t := e.tasks[id]
	if t == nil {
		e.mu.Unlock()
		return false
	}
	if t.Status == "queued" {
		// Nothing has been written yet, so there is nothing to keep. Dropping it
		// from the queue is what the user means here, not an error.
		e.mu.Unlock()
		return e.Cancel(id)
	}
	if t.Status != "running" {
		e.mu.Unlock()
		return false
	}
	// 图片集没有可「结束并保存」的子进程：下载循环只认 cancelled 标志，
	// finishing 对它没有消费者——原来会白立一个标志滞留到卡片被删（11-22
	// 审查）。这里拒绝，FinishAndWait 原样回「这个任务现在不在下载中」。
	if t.Kind == "images" {
		e.mu.Unlock()
		return false
	}
	// 标志与碎片保护一起立：finishSaved 还要先睡 400ms 等句柄释放，
	// 那段时间里的 .part 同样不许被删除式清理扫走（缺陷#1）。
	e.markFinishingLocked(id)
	cmd := e.procs[id]
	cp := publicCopy(t)
	e.mu.Unlock()

	if cmd != nil && cmd.Process != nil && cmd.ProcessState == nil {
		killTree(cmd)
	}
	e.update(id, func(t *Task) { t.Stage = "正在结束并保存" })
	e.emit(Event{Kind: "progress", Task: &cp})
	return true
}

func (e *Engine) isFinishing(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.finishing[id]
}

// FinishAndWait stops the task, waits for the worker to finish the salvage, and
// hands back the report. The wait is bounded on purpose: a long remux still
// reports through SSE, and the caller gets "still working" instead of hanging.
func (e *Engine) FinishAndWait(id string, wait time.Duration) FinishReport {
	if !e.Finish(id) {
		return FinishReport{Code: "not_running", ErrorText: "这个任务现在不在下载中"}
	}
	return e.waitForFinish(id, wait)
}

// waitForFinish polls two things, not one (缺陷#6): the flag being consumed, and
// the task having landed. Watching the flag alone meant a 90-second dead wait
// whenever Finish arrived after runTask's single check — the flag then stayed
// set through verify()'s ~25 s ffmpeg pass and beyond, while the task was
// already finished.
func (e *Engine) waitForFinish(id string, wait time.Duration) FinishReport {
	deadline := time.Now().Add(wait)
	for {
		time.Sleep(200 * time.Millisecond)
		if !e.isFinishing(id) {
			t := e.TaskByID(id)
			if t == nil {
				return FinishReport{Code: "gone", ErrorText: "任务已不在列表里"}
			}
			// 标志被消费不代表状态已落地：finishSaved 在 clearFinishingLocked
			// 之后、retitleUntitled + update(status=finished) 之前有一段窗口，
			// 此时 status 还是 running。这里若直接 reportOf 会以 OK=false、
			// 错误字段全空回一句"没能保存这一段"，而任务其实保存成功了（11-17
			// 审查抓到）。与下面那支同样要求"状态已是终态且没有收尾在跑"，
			// 不满足就继续轮询到 deadline。
			if t.Status != "running" && t.Status != "queued" && !e.workingFor(id) {
				return reportOf(t)
			}
		}
		if t := e.TaskByID(id); t != nil && t.Status != "running" && t.Status != "queued" && !e.workingFor(id) {
			// 任务已经落地、而且这个 id 上没有还在跑的收尾：标志只是没被消费掉，
			// 直接按状态回报。还在收尾时不许走到这里 —— 清了标志就等于把
			// 正在转封装的碎片重新交回删除式清理（缺陷#1）。
			e.clearFinishing(id)
			return reportOf(t)
		}
		if !time.Now().Before(deadline) {
			return FinishReport{OK: true, Code: "pending",
				Note: "还在转换封装，完成后列表会自动更新"}
		}
	}
}

func reportOf(t *Task) FinishReport {
	rep := FinishReport{
		OK: t.Status == "finished", Dest: t.Dest, Bytes: t.BytesDone,
		Seconds: t.RecordedSec, Note: t.VerifyNote,
	}
	if !rep.OK {
		rep.Code, rep.ErrorText, rep.Note = t.ErrorCode, t.ErrorText, t.Advice
	}
	return rep
}

// finishSaved is the runTask branch for a task the user stopped on purpose.
func (e *Engine) finishSaved(id string, s config.Settings, produced []string) {
	// Windows keeps the file locked briefly after the process is gone.
	time.Sleep(400 * time.Millisecond)

	rep := e.salvage(id, s, produced)
	e.mu.Lock()
	// 碎片保护随标志一起解除：从这里起这些文件不再是"正在收尾的素材"。
	e.clearFinishingLocked(id)
	delete(e.cancelled, id)
	e.mu.Unlock()

	if !rep.OK {
		e.update(id, func(t *Task) {
			t.Status = "error"
			t.Stage, t.StageKey = "", ""
			t.ErrorCode, t.ErrorText = rep.Code, rep.ErrorText
			t.Advice = rep.Note
			t.FinishedAt = nowS()
		})
		e.save()
		e.emitTask("failed", id)
		return
	}

	dest := e.retitleUntitled(id, rep.Dest)
	e.update(id, func(t *Task) {
		e.noteSuccess() // 手动结束并保存也算成功：连败退避从这里重新起算
		t.Status = "finished"
		t.Stage = "已保存（手动结束）"
		t.StageKey = "archive"
		t.Progress = 100
		t.Dest = dest
		t.BytesDone = rep.Bytes
		t.RecordedSec = rep.Seconds
		t.ETA = ""
		t.FinishedAt = nowS()
		t.Verified = nil
		t.VerifyNote = rep.Note
	})
	e.provenance(id, dest)
	e.save()
	e.emitTask("finished", id)
}

// The watermark. A killed recorder always leaves the last fragment half
// written, and shipping that means the first thing the user sees is a freeze or
// artefacts at the end of the file. Rather than guessing a fixed safety margin
// and throwing away good video on every recording, the tail is decoded and only
// rolled back if it actually fails.
const (
	tailCheckSeconds = 30.0 // how much of the end gets decoded
	rollbackStep     = 2.0  // seconds given up per retry
	rollbackMax      = 5    // at most 10 s surrendered
)

// segResult is one finished segment: where it landed, how long it is, and
// whether its tail decoded cleanly.
type segResult struct {
	Path  string
	Dur   float64
	Cut   bool
	Clean bool
	Note  string
}

// savedPiece 是 salvage 真正落到盘上的一个成品文件，只用来算总字节、最长时长和
// "这次保存了几个文件"。原先它还带 From/To/编解码/宽高，那是给段账本的"缺口 +
// 可无损合并"供数据的；那套随 10-29 的直播设计撤销（§7.4），所以这里连每个文件
// 一次的 probeStream 也省掉了。
type savedPiece struct {
	File  string
	Dur   float64
	Bytes int64
}

// runFFmpeg 起一次 ffmpeg，把 stdout 与 stderr 合起来拿回来，并同时回退出错误。
//
// 探测类的四个调用（容器与时长、首路视频的编码与尺寸、分辨率与帧率、尾部能否解开）
// 解析的其实是同一份 banner 输出，以前每家各写一遍"起进程 + 藏窗口 + 合流缓冲 +
// 超时"，四份几乎一样的管道代码各改各的就迟早分叉。
//
// proc.Hide 那一步不能省：主程序是 -H=windowsgui 的无控制台程序，漏一次就会闪黑框。
func runFFmpeg(exe string, timeout time.Duration, args ...string) (string, error) {
	if exe == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	proc.Hide(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return proc.DecodeText(buf.String()), err
}

// validateTail decodes the last stretch of a file and reports whether it came
// out clean. ffmpeg prints nothing at -v error when nothing complained, so any
// output means damage.
func validateTail(exe, path string, dur float64) bool {
	if exe == "" || dur <= 0 {
		return true // no way to check: do not block the save
	}
	from := dur - tailCheckSeconds
	if from < 0 {
		from = 0
	}
	// -ss before -i is a keyframe seek, so only the tail is decoded. Checking
	// the whole file costs ~2.3 s per 56 MB, which a rollback loop cannot afford
	// on a three-hour recording.
	// 这里连退出码一起看：跑挂了（含超时）即便什么都没打印也不能算"尾部干净"。
	out, err := runFFmpeg(exe, 60*time.Second, "-v", "error", "-ss", fmt.Sprintf("%.3f", from),
		"-i", path, "-f", "null", "-")
	if err != nil {
		return false
	}
	return strings.TrimSpace(out) == ""
}

// finalizeSegment repackages a truncated capture into target, rolling the
// length back a couple of seconds at a time until the tail decodes. If nothing
// comes out clean the file is still kept — a recording with a damaged last two
// seconds beats no recording.
func finalizeSegment(exe, part, target string, srcDur float64) segResult {
	limit := 0.0
	for attempt := 0; attempt <= rollbackMax; attempt++ {
		want := limit
		if want <= 0 {
			want = srcDur
		}
		if err := remuxCopy(exe, part, target, limit); err != nil {
			return segResult{Note: err.Error()}
		}
		if validateTail(exe, target, want) {
			return segResult{Path: target, Dur: round1(want), Cut: limit > 0, Clean: true}
		}
		if want <= rollbackStep {
			break
		}
		limit = round1(want - rollbackStep)
	}
	dur := limit
	if dur <= 0 {
		dur = srcDur
	}
	// 回滚到底也解不开：不再扔素材，把结局讲成人话——裁到能播的地方收尾，
	// 已录的内容都在（11-22 修改单 P0-2）。这句就是卡片上那句提示的正文。
	return segResult{Path: target, Dur: round1(dur), Cut: limit > 0, Clean: false,
		Note: "结束时的最后一段没能转封装——文件按能播放的部分收尾，已录的部分可正常播放"}
}

var (
	// ffmpeg 的 Duration: 行由 run.go 的 reFFDuration 统一认领（同一行，别存两份）。
	reFFInput       = regexp.MustCompile(`Input #\d+,\s*([A-Za-z0-9,_]+),`)
	reFFFrame       = regexp.MustCompile(`(\d{3,5})x(\d{3,5})`)
	reFFVideoStream = regexp.MustCompile(`(?m)^\s*Stream #[^\n]*:\s*Video:`)
	reFFAudioStream = regexp.MustCompile(`(?m)^\s*Stream #[^\n]*:\s*Audio:`)
)

var reFFFps = regexp.MustCompile(`(\d+(?:\.\d+)?)\s+fps`)

// productProbe 是对**成品本身**做一次 ffmpeg -i 读出来的事实。一次探测要把
// 三件事一起答出来（分辨率、有没有画面轨、有没有声音轨），因为收尾这一路
// 本来就在好几处读同一个文件，再各起一个进程就成了 §14.B 记的那笔糊涂账。
type productProbe struct {
	Height int
	FPS    float64
	Probed bool // ffmpeg 到底读出来了吗（读不出来不许瞎标）
	Video  int  // 画面轨条数
	Audio  int  // 声音轨条数
}

// probeProduct 读成品的分辨率、帧率与轨数，素材库用它显示「画质 1080p60」。
// 用 ffmpeg 而不是 ffprobe，理由同 probeWithFFmpeg：本程序本来就要 ffmpeg，
// 不该为了显示一个标签再依赖第二个二进制。
//
// Probed=false 是"压根没读出来"（ffmpeg 缺失或文件坏），必须老实退回，不能瞎标；
// true 且 Height=0 是"读出来了但没有画面尺寸"（电台类的常态，§16.2）。
// 10-29 定：这类文件按视频对待，不再单独标「纯音频」。
func probeProduct(exe, path string) productProbe {
	out, _ := runFFmpeg(exe, 20*time.Second, "-i", path)
	return parseProductProbe(out)
}

// parseProductProbe 从 ffmpeg -i 的那段 banner 里读出事实。单独拆出来是因为
// 这段解析必须有测试钉着（10-30 的无声产物就是"没人数过音频轨"漏掉的），
// 而拿真 ffmpeg 跑一遍才能测的话，测试就永远只覆盖"文件恰好存在"的那条路。
func parseProductProbe(out string) productProbe {
	p := productProbe{
		Probed: reFFInput.MatchString(out),
		Video:  len(reFFVideoStream.FindAllString(out, -1)),
		Audio:  len(reFFAudioStream.FindAllString(out, -1)),
	}
	if m := reFFFrame.FindStringSubmatch(out); m != nil {
		// 取短边当"多少 p"：横屏 1920x1080 → 1080p，竖屏 1080x1920 也是 1080p。
		// 只取第二个数会把竖屏 2160x3840 读成 3840，标签直接错一档。
		w, _ := strconv.Atoi(m[1])
		v, _ := strconv.Atoi(m[2])
		p.Height = shortSide(w, v)
	}
	if m := reFFFps.FindStringSubmatch(out); m != nil {
		p.FPS, _ = strconv.ParseFloat(m[1], 64)
	}
	return p
}

// trackSeconds 量**单条轨**的时长：只解复用、不解码（-c copy -f null），一小时的
// 片子也只要零点几秒。量不到就回 0（没这条轨 / 没有 ffmpeg / 进度行缺失），
// 由调用方决定"不知道"该怎么处理 —— 不许拿 0 当"零秒"用。
//
// 为什么要它：容器时长只等于最长那条轨。10-30 实测一条 trial 流交付了
// 6 秒画面 + 18 秒声音，播放器看着就是"音画不同步"，而卡片上什么都看不出来。
func trackSeconds(exe, path, spec string) float64 {
	if exe == "" || spec == "" {
		return 0
	}
	out, _ := runFFmpeg(exe, 90*time.Second, "-v", "error", "-i", path,
		"-map", spec, "-c", "copy", "-f", "null", "-progress", "pipe:1", "-nostats", "-")
	return lastProgressSeconds(out)
}

// lastProgressSeconds 取 -progress 输出里最大的 out_time_ms，换算成秒。
// ⚠ ffmpeg 这个键名叫 ms，装的其实是**微秒**（历史命名，10-30 用真文件量出
// 6000 "ms" 对应 6 秒）。spawnFFmpeg 的直播时钟一直按 1e6 除，这里必须一致。
func lastProgressSeconds(out string) float64 {
	maxMs := 0.0
	for _, m := range reFFOut.FindAllStringSubmatch(out, -1) {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > maxMs {
			maxMs = v
		}
	}
	return maxMs / 1e6
}

// shortSide 决定用哪条边来命名画质。横屏取高、竖屏取宽，都是"短的那条"。
func shortSide(w, v int) int {
	if w > 0 && v > 0 {
		if v < w {
			return v
		}
		return w
	}
	if v > 0 {
		return v
	}
	return w
}

// qualityLabel 写成通行写法：1080p60 / 4K60 / 720p30。
// 帧率取整是刻意的：29.97 就是 30、59.94 就是 60、23.976 就是 24，
// 大家约定俗成这么写，写 1080p29.97 反而没人认。
func qualityLabel(height int, fps float64) string {
	if height <= 0 {
		return ""
	}
	name := ""
	switch {
	case height >= 2160:
		name = "4K"
	case height >= 1440:
		name = "2K"
	default:
		name = strconv.Itoa(height) + "p"
	}
	if fps > 0 {
		return name + strconv.Itoa(int(fps+0.5))
	}
	return name
}

// probeWithFFmpeg reads the container name and duration of a half-written file.
// ffmpeg is used rather than ffprobe because the app already requires ffmpeg,
// so this cannot fail on a missing second binary.
func probeWithFFmpeg(exe, path string) (string, float64) {
	out, _ := runFFmpeg(exe, 25*time.Second, "-i", path)
	format := ""
	if m := reFFInput.FindStringSubmatch(out); m != nil {
		format = strings.ToLower(m[1])
	}
	secs := 0.0
	if m := reFFDuration.FindStringSubmatch(out); m != nil {
		h, _ := strconv.Atoi(m[1])
		mi, _ := strconv.Atoi(m[2])
		s, _ := strconv.ParseFloat(m[3], 64)
		secs = float64(h*3600+mi*60) + s
	}
	return format, round1(secs)
}

// salvage turns whatever is on disk into an openable file. Every `.part` for
// this link is handled: a live stream normally leaves exactly one, but a split
// video+audio download leaves two and both are worth keeping.
func (e *Engine) salvage(id string, s config.Settings, produced []string) FinishReport {
	extID := e.extIDOf(id)
	candidates := partialFiles(s, extID, produced)
	if len(candidates) == 0 {
		return FinishReport{
			Code: "no_partial", ErrorText: "没有找到已写下的片段",
			Note: "任务刚开始就被结束，或输出目录已被清理",
		}
	}
	// 从这一行起本任务的碎片归 salvage 所有：退出路径要等它，删除式清理要绕开它
	// （缺陷#1）。转封装一段几十分钟的 TS 能跑好几分钟，中间被 CleanTemp 插一刀
	// 就是既没了 .part 又没了 .nagi-remux.mp4。
	e.beginWork(id)
	defer e.endWork(id)
	tokens := salvageTokens(candidates, extID)
	e.protectFragments(tokens)
	defer e.releaseFragments(tokens)

	exe := config.FfmpegExe(s)
	dropResumeFiles(candidates, produced)

	// 直播的落地名要"主播-标题"（用户 10-30 定）。取不到主播名时 liveName 就等于
	// 原标题，下面那套覆盖变成恒等，不动任何其他行为。
	liveName := ""
	e.mu.Lock()
	if t := e.tasks[id]; t != nil && t.Meta.Live {
		liveName = liveDisplayName(true, t.Meta.Creator, t.Meta.Title)
	}
	e.mu.Unlock()

	var (
		segs     []savedPiece
		totalB   int64
		longest  float64
		remuxed  bool
		messages []string
	)
	for _, part := range candidates {
		st, err := os.Stat(part)
		if err != nil {
			// 候选名有一部分来自子进程输出，而那串字节不一定对得上盘上真实的文件名
			// （§12 #98）。这种"对不上"绝不能报成"不足 64 KB"，更不能动手删 ——
			// 报错的话会把人引去清磁盘，而真正该修的是读取端。
			messages = append(messages, readable(filepath.Base(part))+"：这个名字在盘上找不到，没动它")
			e.logDetail(id, "salvage: stat 失败 "+part+": "+err.Error())
			continue
		}
		if st.Size() < 64*1024 {
			messages = append(messages, readable(filepath.Base(part))+"：不足 64 KB，丢弃")
			_ = os.Remove(part)
			continue
		}
		format, srcDur := probeWithFFmpeg(exe, part)
		nameTarget := func(ext string) string { return salvageTarget(part, ext) }
		if liveName != "" {
			nameTarget = func(ext string) string { return liveSalvageTarget(part, liveName, ext) }
		}
		target := nameTarget("")
		// 素材要的是 mp4，而 B 站直播这类单格式流 yt-dlp 的目标名就是 .flv：
		// 探得出真实容器又能无损装进 mp4 的，这里先把目标改成 mp4，转封装跑不通
		// 才退回它真实的容器（10-30 实测：一句「不认识的目标容器：.flv」之后
		// 交付了一个没人认识的 .bin）。
		if prefersMP4(target, format) {
			target = nameTarget("mp4")
		}
		if format != "" && !containerMatches(format, target) {
			res := finalizeSegment(exe, part, target, srcDur)
			if res.Path != "" {
				remuxed = true
				if res.Note != "" {
					messages = append(messages, res.Note)
				}
				_ = os.Remove(part)
				size := sizeOf(res.Path)
				segs = append(segs, savedPiece{File: res.Path, Dur: res.Dur, Bytes: size})
				totalB += size
				if res.Dur > longest {
					longest = res.Dur
				}
				continue
			}
			e.logDetail(id, res.Note)
			messages = append(messages, fmt.Sprintf("封装未能转成 %s，按原始容器保存",
				strings.TrimPrefix(filepath.Ext(target), ".")))
			target = nameTarget(strings.TrimPrefix(tsExtFor(format), "."))
		}
		if err := os.Rename(part, target); err != nil {
			messages = append(messages, "改名失败："+readable(err.Error()))
			continue
		}
		_, dur := probeWithFFmpeg(exe, target)
		if dur > longest {
			longest = dur
		}
		size := sizeOf(target)
		segs = append(segs, savedPiece{File: target, Dur: dur, Bytes: size})
		totalB += size
	}

	if len(segs) == 0 {
		note := strings.Join(messages, "；")
		if note == "" {
			note = "片段已损坏，无法保存"
		}
		return FinishReport{Code: "salvage_fail", ErrorText: "已录内容没能保存", Note: note}
	}

	dest := segs[0].File
	// 卡片 meta 已把「已录 28 秒 · 19.4 MB」说了一遍（stage + live bits），note
	// 不再复读数字；它只讲数字说不了的事：分轨去了哪、留了几个文件、尾部裁到哪。
	// 每条都没有时就留空——完成卡上不出现一句废话（11-22 修改单 P0-1）。
	// 手动结束、断连自动保存、直播自然转正三条路都从这段走，口径只有这一份。
	var notes []string
	if len(segs) > 1 {
		if len(segs) == 2 && looksLikeTracks(segs) {
			// 分轨先试着并成一个文件 —— 要的是"保存下来合并处理成 mp4"，不是目录里
			// 并排摆着两个各自不知道该点哪个的文件。合不成才退回"两个都留着"，而且
			// 把原因写进 note：悄悄留下第二个文件，最容易被误会成下载坏了。
			if merged, err := e.mergeSalvaged(exe, segs); err == nil {
				segs = []savedPiece{merged}
				dest, totalB, longest = merged.File, merged.Bytes, merged.Dur
				notes = append(notes, "两条分轨已合并成一个文件")
			} else {
				e.logDetail(id, "分轨合并："+err.Error())
				notes = append(notes, fmt.Sprintf("两条分轨没能合并（%s），两个文件都留在同一目录", err.Error()))
			}
		} else {
			notes = append(notes, fmt.Sprintf("另有 %d 个文件留在同一目录", len(segs)-1))
		}
	}
	if len(segs) == 1 {
		if clean, err := dropTrackName(segs[0].File); err != nil {
			e.logDetail(id, "分轨名没摘掉："+err.Error())
		} else if clean != segs[0].File {
			segs[0].File = clean
			dest = clean
		}
	}
	if !remuxed {
		notes = append(notes, "未做封装转换，直接保留了原始片段")
	}
	notes = append(notes, messages...)
	note := strings.Join(notes, "；")
	// 成品口径：素材夹里留「视频 mp4 + 封面 jpg」（10-30 用户定，点播与直播同一条）。
	// 放在 salvage 末尾而不是调用方：手动结束、断连自动保存、分轨直播自然收摊
	// 三条路都从这里出去，封面代码只有一份，加调用点的人不会再漏掉一处。
	e.ensureCover(id, s, dest, append([]string{dest}, produced...))
	return FinishReport{
		OK: true, Dest: dest, Bytes: totalB, Seconds: longest,
		Remuxed: remuxed, Salvaged: len(segs), Note: note,
	}
}

// partialFiles lists the half-written outputs for this link. The scan is by
// external id rather than by the recorded destination because a killed yt-dlp
// never gets to rename anything.
func partialFiles(s config.Settings, extID string, produced []string) []string {
	out := map[string]bool{}
	for _, p := range produced {
		for _, cand := range []string{p + ".part", p} {
			if isPartialFile(cand) {
				out[cand] = true
			}
		}
	}
	if extID == "" {
		return keys(out)
	}
	dir, err := config.OutputDir(s)
	if err != nil {
		return keys(out)
	}
	marker := naming.Marker(extID)
	// 必须递归：一条目一文件夹之后，半成品躺在 <分类>/<站点>/<标题> [id]/ 里面，
	// 只扫输出根一层会永远找不到它，于是"结束并保存"回一句"没有找到已写下的片段"
	// —— 素材明明在盘上。匹配按整条路径做子串判断，所以 [id] 在目录名上还是在
	// 文件名上都认得（旧的平铺成品因此仍然能收尾）。用 WalkDir 而不是 Glob：
	// 方括号在 Windows 的 filepath.Match 里是字符集且禁用反斜杠转义（缺陷#78）。
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil // 读不动的目录跳过，不能让它毁掉整次收尾
		}
		// 中间层（直播录制/站点）的名字里没有 [id]，所以不能拿目录名当剪枝条件
		// —— 那样根本走不到条目目录。整个树走完，按文件整条路径判断。
		if containsMarker(p, marker) && isPartialFile(p) {
			out[p] = true
		}
		return nil
	})
	return keys(out)
}

// isPartialFile accepts yt-dlp's `.part` temp names and the segmented forms it
// produces, but never a finished media file and never the `.ytdl` resume state:
// that one is metadata, always tiny, and reporting on it only adds noise.
func isPartialFile(path string) bool {
	low := strings.ToLower(path)
	if !strings.HasSuffix(low, ".part") {
		return false
	}
	// ".mp4.part-Frag001.part" style leftovers count too; the base name must
	// still look like a media file one extension earlier.
	base := strings.TrimSuffix(low, ".part")
	return mediaExt[strings.ToLower(filepath.Ext(base))]
}

// salvageTokens are the name patterns that identify "files this salvage is
// working on" to the cleanup sweep. The bracketed external id covers every
// yt-dlp output for the link (part, ytdl, remux temp); links with no id at all
// fall back to the exact file stem, because marker "[]" would match every other
// id-less task in the directory (缺陷#5).
func salvageTokens(parts []string, extID string) []string {
	if extID != "" {
		return []string{naming.Marker(extID)}
	}
	out := []string{}
	seen := map[string]bool{}
	for _, p := range parts {
		stem := strings.TrimSuffix(p, ".part")
		stem = strings.TrimSuffix(stem, filepath.Ext(stem))
		if stem != "" && !seen[stem] {
			seen[stem] = true
			out = append(out, stem)
		}
	}
	return out
}

// dropResumeFiles deletes the .ytdl resume states of the fragments being
// salvaged — and only those. Taking the list of files in hand rather than
// scanning the output directory for "[extID]" is the point: the scan also hit
// concurrent tasks' .ytdl, and losing one of those makes the next --continue
// re-record that stream from zero.
func dropResumeFiles(parts []string, produced []string) {
	seen := map[string]bool{}
	for _, base := range append(append([]string{}, parts...), produced...) {
		stem := strings.TrimSuffix(base, ".part")
		for _, cand := range []string{stem + ".ytdl", base + ".ytdl"} {
			if seen[cand] {
				continue
			}
			seen[cand] = true
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				_ = os.Remove(cand)
			}
		}
	}
}

// readable keeps tool output safe to put in a Chinese sentence: ffmpeg writes
// file names in the console codepage, and those bytes arrive here as invalid
// UTF-8 that JSON turns into a run of replacement characters.
func readable(s string) string {
	s = lastNonEmptyLine(strings.ReplaceAll(s, "\r", "\n"))
	s = strings.Join(strings.Fields(s), " ")
	return strings.ToValidUTF8(s, "?")
}

func containerMatches(format, target string) bool {
	want := strings.ToLower(strings.TrimPrefix(filepath.Ext(target), "."))
	switch want {
	case "mp4", "m4a", "mov":
		return strings.Contains(format, "mp4") || strings.Contains(format, "mov") ||
			strings.Contains(format, "m4a")
	case "mkv", "webm":
		return strings.Contains(format, "matroska") || strings.Contains(format, "webm")
	case "ts", "m2ts":
		return strings.Contains(format, "mpegts")
	case "flv", "f4v":
		return strings.Contains(format, "flv")
	default:
		return false
	}
}

// remuxableIntoMP4 reports containers whose H.264+AAC payload can be repackaged
// into mp4 without re-encoding. B站直播 hands back raw FLV (yt-dlp names the
// target `.flv`, and --merge-output-format never applies to a single format),
// so the salvage step has to know FLV is one of the containers it can fix.
func remuxableIntoMP4(format string) bool {
	f := strings.ToLower(format)
	return strings.Contains(f, "flv") || strings.Contains(f, "mpegts") ||
		strings.Contains(f, "mp4") || strings.Contains(f, "mov")
}

// prefersMP4 says whether a salvaged fragment should be repackaged into mp4
// rather than keeping the container yt-dlp was aiming for. Already-mp4 targets
// and containers mp4 can't hold (matroska/webm payloads) are left alone.
func prefersMP4(target, format string) bool {
	if format == "" || !remuxableIntoMP4(format) {
		return false
	}
	switch strings.ToLower(filepath.Ext(target)) {
	case ".mp4", ".m4a", ".m4v", ".mov":
		return false
	default:
		return true
	}
}

func tsExtFor(format string) string {
	switch {
	case strings.Contains(format, "mpegts"):
		return ".ts"
	case strings.Contains(format, "matroska"), strings.Contains(format, "webm"):
		return ".mkv"
	case strings.Contains(format, "mp4"):
		return ".mp4"
	case strings.Contains(format, "flv"):
		return ".flv"
	default:
		return ".bin"
	}
}

func swapExt(path, ext string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ext
}

// salvageTarget names the finished file for a killed ".part". An empty ext keeps
// the extension yt-dlp was aiming for; passing one switches to the real
// container after a failed remux. Either way the name is guaranteed free,
// because re-recording the same live stream produces an identical title and id.
func salvageTarget(part, ext string) string {
	base := strings.TrimSuffix(filepath.Base(part), ".part")
	dir := filepath.Dir(part)
	if ext == "" {
		return freePath(dir, base, strings.ToLower(strings.TrimPrefix(filepath.Ext(base), ".")))
	}
	return freePath(dir, swapExt(base, "."+ext), ext)
}

// liveSalvageTarget 是直播版的 salvageTarget：主干换成"主播-标题"，片号从 .part
// 的名字里接着用，扩展名按调用侧给的走（空 = 沿用 yt-dlp 原本要的那个）。
// 目录不变 —— `[id]` 还在条目目录名上，认半成品与素材库分组都靠它。
func liveSalvageTarget(part, display, ext string) string {
	base := strings.TrimSuffix(filepath.Base(part), ".part")
	srcExt := strings.ToLower(filepath.Ext(base))
	dir := filepath.Dir(part)
	want := strings.TrimPrefix(srcExt, ".")
	if ext != "" {
		want = strings.ToLower(strings.TrimPrefix(ext, "."))
	}
	name := withPart(naming.BuildFilename(display, "", want, dir), partOf(strings.TrimSuffix(base, srcExt)))
	return freePath(dir, name, want)
}

// remuxCopy repackages without re-encoding. A truncated live segment can carry
// damage at the tail, so decoder errors are tolerated rather than fatal.
//
// The output muxer is named explicitly: the working file keeps the target's
// extension, but ffmpeg must not have to infer anything from a temp name, and
// "Error opening output files: Invalid argument" is what it says when it cannot.
func remuxCopy(exe, in, out string, limit float64) error {
	if exe == "" {
		return fmt.Errorf("没有 ffmpeg，无法转换封装")
	}
	muxer := ffmpegMuxer(out)
	if muxer == "" {
		return fmt.Errorf("不认识的目标容器：%s", filepath.Ext(out))
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	tmp := strings.TrimSuffix(out, filepath.Ext(out)) + ".nagi-remux" + filepath.Ext(out)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	args := []string{"-y", "-hide_banner", "-loglevel", "error",
		"-err_detect", "ignore_err", "-i", in, "-map", "0", "-c", "copy", "-f", muxer}
	if muxer == "mp4" {
		args = append(args, "-movflags", "+faststart")
	}
	if limit > 0 {
		// -t as an output option stops at that length, which is how the damaged
		// tail gets dropped without touching the bytes that are fine.
		args = append(args, "-t", fmt.Sprintf("%.3f", limit))
	}
	return runFFmpegToFile(ctx, exe, args, tmp, out,
		fmt.Sprintf("转封装为 %s 失败", muxer), "转换结果过小，保留原始片段")
}

// runFFmpegToFile 跑一条已拼好参数的 ffmpeg 命令，产物写到 tmp：失败摘掉半成品
// 并带日志尾句报错；产物过小（<64KB，等于没写出来）同样不落位；成功后挪到 out。
// remux 与分轨合并两路共用这套收尾（11-29 审查 D1 收拢）。
func runFFmpegToFile(ctx context.Context, exe string, args []string, tmp, out, failPrefix, smallMsg string) error {
	cmd := exec.CommandContext(ctx, exe, append(args, tmp)...)
	proc.Hide(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("%s：%s", failPrefix, textutil.Clip(lastNonEmptyLine(proc.DecodeText(buf.String())), 160, ""))
	}
	if st, err := os.Stat(tmp); err != nil || st.Size() < 64*1024 {
		_ = os.Remove(tmp)
		return fmt.Errorf("%s", smallMsg)
	}
	if err := os.Rename(tmp, out); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// trackIDRe 认出 yt-dlp 的分轨文件名：`标题 [id].f140.mp4`。合并之后该回到
// `标题 [id].mp4`，也就是把中间那段 `.f<格式号>` 摘掉。
//
// 格式号**不一定是数字**：niconico 生放送给的是 `super_high` / `audio_high`
// （10-30 实测 lv351698550 的产物叫 …-p1.fsuper_high.mp4）。原先只认 `\d+`，
// 于是这站的两个分轨既不会被认成"一对"、也不会合并，中间名还一路留进素材库。
var trackIDRe = regexp.MustCompile(`^(.*?)\.f([A-Za-z0-9][A-Za-z0-9_-]*)\.([A-Za-z0-9]+)$`)

// looksLikeTracks 只在两个文件都是 yt-dlp 的"带格式号的单轨件"（标题 [id].f140.mp4）
// 时才同意合并。两个各自完整的段（一次录制被切成两截）并到一起只会产出一个带两路
// 画面的怪文件，那种必须原样留着当两个成品。
func looksLikeTracks(segs []savedPiece) bool {
	return trackIDRe.MatchString(filepath.Base(segs[0].File)) &&
		trackIDRe.MatchString(filepath.Base(segs[1].File))
}

// mergedTarget 给合并产物起名：去掉分轨号、再让 freePath 保证不覆盖已有成品
// （Windows 的 os.Rename 会静默替换已存在的文件，这里不能侥幸）。
func mergedTarget(oneOf string) string {
	base := filepath.Base(oneOf)
	if m := trackIDRe.FindStringSubmatch(base); m != nil {
		base = m[1] + "." + m[3]
	}
	return freePath(filepath.Dir(oneOf), base, strings.ToLower(filepath.Ext(base)))
}

// dropTrackName 把单独交付的那一件的内部格式号摘掉。素材库里出现
// 「…[id].fsuper_high.mp4」看着就像"还有一个文件没下完"，而这次结束并保存
// 之后不会再有第二个文件了 —— 名字该说清这件事。本来就没有格式号时不动盘。
func dropTrackName(path string) (string, error) {
	if trackIDRe.FindStringSubmatch(filepath.Base(path)) == nil {
		return path, nil
	}
	clean := mergedTarget(path)
	if clean == path {
		return path, nil
	}
	if err := os.Rename(path, clean); err != nil {
		return path, err
	}
	return clean, nil
}

// mergeTracks 把视频轨和音频轨装进同一个容器，不重新编码。
//
// 四条 map 都带 `?`（可选），所以不用先探哪条轨含画面、哪条含声音 —— 顺序颠倒
// 或者两条都带画面也能成。素材永远比"目录整齐"重要：这一步只在临时文件里做，
// 两条源文件要到调用方验过产物解得开之后才动。
func mergeTracks(exe, a, b, out string) error {
	if exe == "" {
		return fmt.Errorf("没有 ffmpeg，无法合并分轨")
	}
	muxer := ffmpegMuxer(out)
	if muxer == "" {
		return fmt.Errorf("不认识的目标容器：%s", filepath.Ext(out))
	}
	tmp := strings.TrimSuffix(out, filepath.Ext(out)) + ".nagi-merge" + filepath.Ext(out)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	args := []string{"-y", "-hide_banner", "-loglevel", "error",
		"-err_detect", "ignore_err", "-i", a, "-i", b,
		"-map", "0:v:0?", "-map", "1:v:0?", "-map", "0:a:0?", "-map", "1:a:0?",
		"-c", "copy", "-f", muxer}
	if muxer == "mp4" {
		args = append(args, "-movflags", "+faststart")
	}
	return runFFmpegToFile(ctx, exe, args, tmp, out, "转封装失败", "合并结果过小")
}

// mergeSalvaged 把一次 salvage 留下的两条分轨并成一个成品，并且只在合并产物
// 自己能被解出时长之后才删那两条源文件。任何一步不对都返回错误、源文件原样留着。
func (e *Engine) mergeSalvaged(exe string, segs []savedPiece) (savedPiece, error) {
	out := mergedTarget(segs[0].File)
	if err := mergeTracks(exe, segs[0].File, segs[1].File, out); err != nil {
		return savedPiece{}, err
	}
	_, dur := probeWithFFmpeg(exe, out)
	if dur <= 0 {
		_ = os.Remove(out)
		return savedPiece{}, fmt.Errorf("合并结果解不开")
	}
	_ = os.Remove(segs[0].File)
	_ = os.Remove(segs[1].File)
	return savedPiece{File: out, Dur: dur, Bytes: sizeOf(out)}, nil
}

// ffmpegMuxer maps a target extension onto the muxer name ffmpeg expects.
func ffmpegMuxer(path string) string {
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(path), ".")) {
	case "mp4", "m4a", "m4v", "mov":
		return "mp4"
	case "mkv":
		return "matroska"
	case "webm":
		return "webm"
	case "ts", "m2ts":
		return "mpegts"
	case "flv", "f4v":
		return "flv"
	default:
		return ""
	}
}

// remuxLiveProduct 把直播自然结束留下的站点原始容器无损换成 mp4（§7.5 的素材口径）。
// 返回 (新路径, 说明)：新路径为空表示没动它，说明里写为什么；换封装成功但原件删不掉时
// 新路径和说明都非空（宁可多留一个原件，也不能假装只有一个成品）。
func remuxLiveProduct(exe, path string) (string, string) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flv", ".f4v", ".ts", ".m2ts", ".bin":
	default:
		return "", ""
	}
	format, _ := probeWithFFmpeg(exe, path)
	if !remuxableIntoMP4(format) {
		if format == "" {
			return "", "探不出这份文件的容器"
		}
		return "", "容器 " + format + " 装不进 mp4"
	}
	to := freePath(filepath.Dir(path), swapExt(filepath.Base(path), ".mp4"), "mp4")
	if err := remuxCopy(exe, path, to, 0); err != nil {
		return "", err.Error()
	}
	if err := os.Remove(path); err != nil {
		return to, err.Error()
	}
	return to, ""
}

func sizeOf(path string) int64 {
	if st, err := os.Stat(path); err == nil {
		return st.Size()
	}
	return 0
}

// logDetail appends one diagnostic line to the task log. The user-facing note
// stays plain Chinese; this is where the tool's own words belong.
func (e *Engine) logDetail(id, detail string) {
	e.update(id, func(t *Task) {
		t.Log = append(t.Log, "[finish] "+readable(detail))
		if len(t.Log) > 60 {
			t.Log = t.Log[len(t.Log)-60:]
		}
	})
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	return ""
}

// clock renders seconds as h:mm:ss so the "录了多久" line reads like a duration
// rather than a number to be divided by 60 in someone's head.
func clock(secs float64) string {
	s := int(math.Round(secs))
	if s < 0 {
		s = 0
	}
	h, m := s/3600, (s%3600)/60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s%60)
	}
	return fmt.Sprintf("%d:%02d", m, s%60)
}

// retitleUntitled 把批量任务的"无名目录"正名。批量入队跳过解析，任务没有标题
// 也没有 id，目录退成裸 untitled（#79 的兜底）——三个视频共用一桶、定位器认不
// 出成品（10-31 批量实测 missing_output，1.38 GB 的文件就在盘上）。下载一完成
// 真标题就在成品文件名里了：连目录带 Meta.Title 一起正名，卡片、素材库、出处
// 记录从此都有名字。目录不叫 untitled 时一字节不动。
func (e *Engine) retitleUntitled(id, dest string) string {
	dir := filepath.Dir(dest)
	if filepath.Base(dir) != "untitled" {
		return dest
	}
	stem := strings.TrimSuffix(filepath.Base(dest), filepath.Ext(dest))
	if stem == "" || stem == "untitled" {
		return dest
	}
	e.mu.Lock()
	t := e.tasks[id]
	var site, extID string
	if t != nil {
		site, extID = t.Site, t.Meta.ExternalID
	}
	e.mu.Unlock()
	newDir := filepath.Join(filepath.Dir(dir), itemDir(categoryOf(false), site, stem, extID))
	if newDir == dir {
		return dest
	}
	if err := os.Rename(dir, newDir); err != nil {
		log.Printf("无名目录正名失败（保留原目录）：%v", err)
		return dest
	}
	e.update(id, func(t *Task) {
		t.Meta.Title = stem // 批量任务生来没有标题，下载完把它还给卡片和素材库
		if t.Meta.ExternalID == "" && extID != "" {
			t.Meta.ExternalID = extID
		}
	})
	e.logDetail(id, "批量任务没有标题，目录按成品的真名正名："+filepath.Base(newDir))
	return filepath.Join(newDir, filepath.Base(dest))
}
