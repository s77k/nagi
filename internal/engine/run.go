package engine

import (
	"fmt"
	"path/filepath"
	"strings"

	"nagi/internal/config"
	"nagi/internal/errorsx"
	"nagi/internal/textutil"
)

var fallbackCodes = map[string]bool{
	"forbidden": true, "need_login": true, "network": true,
	"timeout": true, "extract_fail": true, "empty_result": true,
}

// hookAfterSpawn exists for the finish-flag regression test (缺陷#6): it lets a
// test put a "结束并保存" exactly between the spawn returning and runTask
// looking at the flag, which is the window the flag used to leak through. Nil
// in production.
var hookAfterSpawn func(id string)

func (e *Engine) runTask(id string) {
	// 标志必须在这里兜底清掉。以前只有 finishSaved 那一条路径会删，于是
	// 「下载器刚好正常退出、Finish 又落在 isFinishing 检查之后」时标志永世
	// 留着，而 finish() 里 verify() 的 ffmpeg 校验还要 25 秒 —— HTTP 侧满等
	// 90 秒才知道不用再等了。
	defer e.clearFinishing(id)
	e.mu.Lock()
	t := e.tasks[id]
	// running 也拒——今天的所有入队路径都不会重复排队，但未来任何一条漏了就
	// 是两个进程写同一个输出文件 + e.procs 被静默覆盖。deleted 时连带清标志。
	if t == nil || t.Status == "canceled" || t.Status == "running" || e.cancelled[id] {
		delete(e.cancelled, id)
		e.clearFinishingLocked(id)
		e.mu.Unlock()
		return
	}
	// Claim the task as running while still holding the lock: ClearList must not
	// delete it between this check and the spawn.
	t.Status = "running"
	t.LastProgress = nowF()
	s := e.settings()
	url, selector, playlist, fromStart := t.URL, t.Selector, t.Playlist, t.FromStart
	e.mu.Unlock()

	// 三条下载路径共用同一份设置快照。目录不可用时不能改写到程序根目录。
	if _, err := config.OutputDir(s); err != nil {
		e.update(id, func(t *Task) {
			if t.Status != "running" {
				return
			}
			t.Status, t.Stage, t.StageKey, t.FinishedAt = "error", "", "", nowS()
			t.ErrorCode, t.ErrorText, t.Advice = "output_dir", "保存目录不可用", err.Error()
		})
		e.save()
		if !e.isCancelled(id) {
			e.emitTask("failed", id)
		}
		return
	}
	e.setStage(id, "queued")
	e.setStage(id, "open")
	// ffmpeg 直下型通路（livetracks.go）：分轨直播直吃 master 清单，handoff 分离轨
	// 同收画面与声音两条直出地址。都不适用时回 nil，落回 yt-dlp 老路。
	var rc int
	var errs, tail, produced []string
	if targs := e.liveTracksArgs(id, s, fromStart); targs != nil {
		rc, errs, tail, produced = e.runLiveTracks(id, s, targs)
	} else if pargs := e.handoffPairArgs(id, s); pargs != nil {
		rc, errs, tail, produced = e.runFFmpegTracks(id, s, pargs, "ffmpeg-pair",
			"两条直出地址都打不开（签名过期，或当前出口到不了那个站点）")
	} else {
		args := e.buildArgs(id, url, selector, playlist, fromStart, s)
		e.update(id, func(t *Task) {
			t.Log = []string{"$ " + textutil.Clip(strings.Join(args, " "), 400, "")}
		})
		rc, errs, tail, produced = e.spawn(id, args, s)
	}
	if e.isFinishing(id) {
		// The user pressed "结束并保存": keep the bytes, do not run the failure
		// path, and do not let the fragment cleaner delete what we just saved.
		e.finishSaved(id, s, produced)
		return
	}
	// 测试注入点就在上面那次检查之后 —— 标志在这之后才立起来的话，本次
	// runTask 没人会再读它，正是缺陷#6 的泄漏窗口。
	if h := hookAfterSpawn; h != nil {
		h(id)
	}
	if e.isCancelled(id) {
		e.update(id, func(t *Task) {
			t.Status = "canceled"
			t.Stage, t.StageKey = "", ""
			t.FinishedAt = nowS()
		})
		e.save()
		return
	}

	blob := strings.Join(errs, "\n")
	if blob == "" {
		blob = strings.Join(tailLast(tail, 25), "\n")
	}
	code, text, advice := "", "", ""
	if rc != 0 {
		code, text, advice = errorsx.Classify(blob)
	}

	if rc != 0 && fallbackCodes[code] && s.BrowserFallback != "off" && e.viaOf(id) == "" {
		primary := [3]string{code, text, advice}
		e.update(id, func(t *Task) {
			t.Log = append(t.Log, "[fallback] 主通道失败（"+code+"）→ 改走浏览器通道")
		})
		rc, errs, tail, produced = e.runBrowser(id, s)
		blob = strings.Join(errs, "\n")
		if blob == "" {
			blob = strings.Join(tailLast(tail, 25), "\n")
		}
		code, text, advice = "", "", ""
		if rc != 0 {
			code, text, advice = errorsx.Classify(blob)
			// Keep the primary, actionable error when the browser log is just noise.
			if code == "raw" || code == "unknown" {
				code, text, advice = primary[0], primary[1], primary[2]
			}
		}
	}

	if rc == 0 && len(errs) == 0 {
		e.finish(id, s, produced)
		e.cleanTaskFragments(id, s, false)
		return
	}
	if code == "" {
		code = "raw"
	}
	if text == "" {
		text = "下载失败"
	}

	advice = e.enrichAdvice(id, code, advice)

	// 直播断连自动保存：录到一半网络掉了，进程非正常退出，以前只留一个 .part ——
	// 既不能播、也不进素材库，等于白录一场。这里替用户按一次「结束并保存」：
	// 把已写下的片段转封装转正，再照常报失败原因。
	// 只管"意外"：主动取消 / 停止并清残留 / 已经按过结束并保存的都不走这里，
	// 那几种是用户明确表达过不要这段素材的。
	if rep, ok := e.autoSaveDroppedLive(id, s, produced); ok {
		// 数字（已录多少秒/多少 MB）由卡片的「已录」位说一次；这里的 advice 带
		// 上 salvage 的尾部状况 note——断流恰恰是直播尾部裁切的高发路径，
		// 那句人话不能只在手动结束的卡上出现（11-22 审查 N1）。
		advice := joinAdvice(advice, fmt.Sprintf(
			"断流前已录的内容已自动存成 %s",
			filepath.Base(rep.Dest)))
		if rep.Note != "" {
			advice = joinAdvice(advice, rep.Note)
		}
		// 状态用 need_attention 而不是 error：素材已经保住了，剩下的只是一件
		// 等人决定的事（接着录还是就此收工）。error 的红色留给"录了个寂寞"，
		// §7.4 的三态设计：录制中 / 需处理 / 完成，卡片上不出现第四种。
		e.update(id, func(t *Task) {
			t.Status = "need_attention"
			t.Stage, t.StageKey = "已保存，等你决定", "archive"
			t.ErrorCode, t.ErrorText, t.Advice = code, textutil.Clip(text, 400, ""), advice
			t.Dest = rep.Dest
			t.BytesDone = rep.Bytes
			t.RecordedSec = rep.Seconds
			t.FinishedAt = nowS()
		})
		e.save()
		e.emitTask("failed", id)
		return
	}

	// Automatic retry: one first attempt plus however many the user allowed.
	// Transient network hiccups usually clear on the second try, while a
	// genuinely dead link gives up instead of pinning a worker.
	if e.retryAttempt(id, code, text, advice) {
		return
	}
	// 取消落在上面这段（降级、救援、退避判定）里时，别把用户明确按过停止的
	// 任务写成 error 卡：照上面的口径回 canceled，错误码也不许漂过去。
	if e.isCancelled(id) {
		e.update(id, func(t *Task) {
			t.Status = "canceled"
			t.Stage, t.StageKey = "", ""
			t.ErrorCode, t.ErrorText, t.Advice = "", "", ""
			t.FinishedAt = nowS()
		})
		e.save()
		return
	}

	e.update(id, func(t *Task) {
		t.Status = "error"
		t.Stage, t.StageKey = "", ""
		t.ErrorCode, t.ErrorText, t.Advice = code, textutil.Clip(text, 400, ""), advice
		t.FinishedAt = nowS()
	})
	e.save()
	e.emitTask("failed", id)
	e.cleanTaskFragments(id, s, false)
}
