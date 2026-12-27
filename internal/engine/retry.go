package engine

import (
	"fmt"
	"time"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/guard"
	"nagi/internal/textutil"
)

// retryAttempt puts a failed task back on the queue if it still has automatic
// retries left, logging the reason so the card shows what happened.
func (e *Engine) retryAttempt(id, code, text, advice string) bool {
	e.mu.Lock()
	t := e.tasks[id]
	// 直播不自动重试这条在 10-29 撤了。原来的两条理由都不成立了：
	//   "覆盖已录的 .part" —— 每片名字唯一（标题-pN），重开顶多再开一片；
	//   "没人看着把缺口越拖越大" —— 能走到这里说明**什么都没保存下来**
	//     （断连且已经录到东西的路径在 autoSaveDroppedLive 就把素材收走了，
	//     并且停在 需处理 由人决定），所以重试不会把已有素材搅乱。
	// 重试次数仍然由 MaxAttempts 兜着，死掉的流不会把 worker 永久占住。
	// 取消可能落在 runTask 那次 isCancelled 检查之后（分类 / 降级 / 救援这段
	// 有好几处等待）：此时 Cancel 已经置了 cancelled 并把状态写成 canceled，
	// 再自动重试就会把任务改回 queued 却留着那面取消旗。下一轮 runTask 开头
	// 认旗早退，任务永远停在「排队中」却没有进程 —— 队列空转、after-finish
	// 也永不触发。这里与 Retry() 同口径：带着取消旗的一律不自动重试。
	if t == nil || t.Attempt >= t.MaxAttempts || e.cancelled[id] {
		e.mu.Unlock()
		return false
	}
	t.Attempt++
	t.Status = "queued"
	t.Stage, t.StageKey = "排队中", "queued"
	t.Progress = 0
	t.Speed, t.ETA, t.BytesDone, t.bytesBase = "", "", 0, 0
	t.Via = "" // 通道结论不带进重试轮：否则降级闸 viaOf=="" 永不再开，provenance 记错工具
	t.ErrorCode, t.ErrorText, t.Advice = code, textutil.Clip(text, 400, ""), advice
	// 与 Retry 同口径：一轮已经失败，上一轮（或更早）的时长校验结论在这里
	// 已经不成立了，留着会被 provenance 抄进新一轮的出处记录。
	t.Verified, t.VerifyDelta, t.VerifyNote = nil, 0, ""
	t.FinishedAt = ""
	t.skipped = false
	// 连败计数 +1：失败越密集，重试前等得越久（见 backoffFor）。
	streak := e.noteFailure()
	e.seq++
	t.order = e.seq
	cp := publicCopy(t)
	e.mu.Unlock()

	e.save()
	e.emit(Event{Kind: "progress", Task: &cp})
	// 在后台等，worker 立刻腾出来，而不是占着一个槽位干等（缺陷#7）。
	// 用 guard.Go 兜底：这条重试协程若 panic，裸奔状态下会静默杀死整个进程 ——
	// 表现正是"点重试下载，程序就没了"。加了以后 panic 只记日志，进程活着。
	guard.Go("重试", func() {
		time.Sleep(backoffFor(streak))
		e.requeue(id)
	})
	return true
}

// backoffFor 连续失败越多，重试前等得越久。
//
// 风控和限流通常是**越怼越狠**的：失败密集的时候还按固定 3 秒猛重试，只会把
// 一次临时限流坐实成更久的封禁（也可能连累同一个出口上的其它任务）。
// 参考 DouyinLiveRecorder：它 error_count>20 时直接把延迟 +60 秒。
//
// 这里按连败次数线性放大、上限 60 秒 —— 偶发单条失败（streak 小）几乎不额外
// 等待，成片失败时才明显放慢。成功一次就清零（noteSuccess），所以正常使用时
// 感觉不到它的存在。
func backoffFor(streak int) time.Duration {
	if streak <= 1 {
		return 3 * time.Second
	}
	d := time.Duration(streak) * 3 * time.Second
	if d > 60*time.Second {
		return 60 * time.Second
	}
	return d
}

// requeue hands a task back to the workers without ever blocking (缺陷#7), and
// says so when there was no room: the old blocking send left the row reading
// "排队中" with nothing actually in the queue, so the queue never drains, the
// idle exit never fires, and the retry vanishes.
func (e *Engine) requeue(id string) bool {
	e.mu.Lock()
	ok := e.tryEnqueue(id)
	var cp Task
	exists := false
	if !ok {
		if t := e.tasks[id]; t != nil && t.Status == "queued" {
			t.Status = "error"
			t.Stage, t.StageKey = "", ""
			t.ErrorCode = "queue_full"
			t.ErrorText = "重试没能排进队列（已排满 500 条或程序正在退出）"
			t.Advice = "等前面的任务跑完，或手动点重试"
			t.FinishedAt = nowS()
			cp = publicCopy(t)
			exists = true
		}
	}
	e.mu.Unlock()
	if exists {
		e.save()
		e.emit(Event{Kind: "failed", Task: &cp})
	}
	return ok
}

// ---------- 断连自动保存 / 失败处置补充 ----------

// autoSaveDroppedLive 在直播录制意外中断时，把已经写下来的片段转封装转正。
//
// 为什么值得做：录到一半网络掉线是最常见的一种中断，而中断后留下的是 .part ——
// 不能播、不进素材库，等于这场白录。这个动作和用户按「结束并保存」是同一件事，
// 只是由程序替他按。
//
// 只管"意外"：主动取消、停止并清残留、已经按过结束并保存的都不进来 ——
// 那几种是用户明确表达过不要这段素材的。点播也不进来：点播的 .part 可以靠
// --continue 续传，强行转封装反而会得到一个残缺文件。
func (e *Engine) autoSaveDroppedLive(id string, s config.Settings, produced []string) (FinishReport, bool) {
	if !e.shouldAutoSaveLive(id) {
		return FinishReport{}, false
	}
	// 进程刚退出，Windows 上文件还会锁一小会儿，和 finishSaved 同一个等待。
	time.Sleep(400 * time.Millisecond)
	rep := e.salvage(id, s, produced)
	if !rep.OK {
		// 一点都没写下来（no_partial）或转封装失败：没什么可救，照常报失败。
		return FinishReport{}, false
	}
	e.provenance(id, rep.Dest)
	return rep, true
}

// shouldAutoSaveLive 单独拆成一个纯判断，是为了让它能被测试直接钉住。
// 放在 autoSaveDroppedLive 里的话，"点播被误切"这种事故在测试里看不出来 ——
// 没有 .part 时两条路都返回 false，长得一模一样。
func (e *Engine) shouldAutoSaveLive(id string) bool {
	e.mu.Lock()
	t := e.tasks[id]
	live := t != nil && t.Meta.Live
	e.mu.Unlock()
	return live && !e.isCancelled(id) && !e.isFinishing(id)
}

// cookieStaleDays 超过这个天数就在失败处置里提醒重新导出。失败排查时
// "cookie 不是最新的"是最常见、也最容易被忽略的一条。
const cookieStaleDays = 3.0

// egressAdvice 是出口那一层的排查顺序，写成固定文案而不是动态判断，是因为
// 程序分不清用户手里是住宅 IP 还是机房 IP。
// ⚠ 11-29 全修：旧文案「机房 IP 换一个机房 IP / 换住宅 IP」把人直接带去
// 反复换节点，而这次的真实故障在 PO token 与 JS 求解链路，与 IP 信誉无关。
// 现在先要求核对实测出口，再要求排除可从日志读到的本地故障，最后才谈换节点。
const egressAdvice = "出口：先看设置页的实测出口 IP，确认换节点后出口真的变了（手填地址不变不等于 IP 不变）；" +
	"再按任务日志排除 cookies 过期、PO token / JS 求解链路故障，最后才考虑换节点"

// enrichAdvice 给失败处置补上两条最容易漏的排查项：登录态新不新、出口是什么性质。
// 只补"被挡/断连"这一类，别把每段失败文案都拉长。
func (e *Engine) enrichAdvice(id, code, advice string) string {
	switch code {
	case "need_login", "forbidden", "network", "timeout", "extract_fail", "live_idle", "geo_block", "tls_reset":
	default:
		return advice
	}
	site := ""
	if t := e.TaskByID(id); t != nil {
		site = t.Site
	}
	if site == "tiktok" {
		switch code {
		case "live_idle":
			advice = joinAdvice(advice,
				"如果你确认这场正在播：TikTok 的直播间查询会按出口地区给结果；换内容所在地区（常见是日本）的节点再试，必要时在该地区重新导入 cookies.txt")
		case "geo_block":
			advice = joinAdvice(advice,
				"TikTok 的视频和直播都按出口地区判；换内容所在国家/地区的节点，再重新导入该地区账号的 cookies.txt")
		case "tls_reset":
			advice = joinAdvice(advice,
				"TikTok 的网页/直播/视频在这条线路上握手中途被掐；socks5、http、直连实测都是同一句，换一条能完成 TLS 的节点/线路（不是代理端口写错）；如果浏览器能打开 TikTok，告诉我，可以改走浏览器通道")
		}
	}
	if site != "" {
		st := cookies.Stats(site)
		switch {
		case !st.Exists:
			advice = joinAdvice(advice, "没有 "+siteLabel(site)+" 的登录态，导出一份最新的 cookies.txt 再试")
		case st.AgeDays != nil && *st.AgeDays > cookieStaleDays:
			advice = joinAdvice(advice, fmt.Sprintf(
				"登录态是 %.0f 天前导出的，很可能已经失效 —— 重新导出一份最新 cookies.txt", *st.AgeDays))
		}
	}
	return joinAdvice(advice, egressAdvice)
}

func joinAdvice(base, extra string) string {
	if extra == "" {
		return base
	}
	if base == "" {
		return extra
	}
	return base + "；" + extra
}

func siteLabel(key string) string {
	if s := cookies.SiteByKey(key); s != nil {
		return s.Label
	}
	return key
}
