package engine

// 对账的后半截：把「记录还在、成品已经没了」的那几条扔掉。开机跑一次，素材库
// 那颗「刷新」也跑一次（用户 10-30 23:45 要求「需要刷新也跑一次」—— 他在资源
// 管理器里删了素材夹，不该为了清掉点不开的卡片去重启程序）。
//
// 队列和素材库是两本账，但都指着同一批文件。用户手动删素材夹、把整条目拖进回收站、
// 换盘拷走之后，盘上什么都没有了，卡片和库列表还留着一条条点不开的幽灵（10-30 那次
// 整条 lv351695531 进回收站就是这个形状）。这里只在**盘上确实找不到那份成品**时才动：
//
//   - 队列只删声称已经有成品的两态（finished / need_attention）。error / canceled /
//     interrupted 是「没录成」，卡片留着才谈得上重试，一根手指都不碰。
//   - 素材库删的是 data/provenance 里的出处记录本身，媒体文件一个字不碰。
//   - data/archive.txt（yt-dlp 的下载台账）不动：那是第三本账，删了会让同一条链接
//     在"文件还在别处"时被重下一遍。真去重下时 reportMissing 自己会把那行清掉。
//
// ⚠ 「确实找不到」与「暂时访问不到」必须分开（pathState 的三态）：拔掉的移动硬盘、
// 整卷离线、权限不足时 os.Stat 报的往往就是"找不到路径"，与"文件被删了"在 Go 里
// 是同一个 fs.ErrNotExist。判错的后果是不可逆的 —— 出处记录是素材库唯一数据源，
// 删掉之后只有 tasks.json 里还没被裁剪的任务能补回来，任务一旦被裁剪，标题、来源
// 地址、平台、取用时间就永久没了。所以：卷不可达 / 根不可达 → 一条都不删，只计数。
//
// 调用顺序有讲究：这里自己会先跑一遍 repairDests / repairSizes，再由调用方保证
// ReconcileRecords 已经跑过（那一步会把"文件在、记录没写上"的补上记录）。
// 三步收完剩下的才是"真没了"。

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"nagi/internal/config"
	"nagi/internal/provenance"
	"nagi/internal/textutil"
)

// staleResult 是一次"删过期记录"的结果。Unreachable 是"暂时访问不到、因此没动"
// 的条数 —— 这个数字必须报给用户，否则他以为对账没跑、或者以为盘上的东西真没了。
type staleResult struct {
	Removed     int
	Titles      []string
	Unreachable int
}

// staleTask 判"这条任务声称的成品"的三态 —— 对账的判定口径只有这一份，生产路径与
// 测试都走它。
//
// 只能对**快照**调用（调用方在锁内拷一份再传进来）：判存在要做磁盘 I/O，不许在持
// e.mu 时做 —— 离线/网络盘上 os.Stat 会阻塞数秒到数十秒，持锁做这件事会把进度更新、
// SSE、/api/tasks 一起卡死。
//
// 空路径、以及"不是声称已有成品的那两态"都不归对账管，返回 pathPresent：调用方的
// switch 会忽略它，于是既不会误删，也不会把无关任务算进"暂时访问不到"。
func staleTask(t *Task) pathVerdict {
	if t == nil || t.Dest == "" {
		return pathPresent
	}
	switch t.Status {
	case "finished", "need_attention":
	default:
		return pathPresent
	}
	return pathState(config.ProductPath(t.Dest), t.Kind == "images")
}

// dropStaleTasks removes queue records whose product no longer exists and
// returns how many went, with their titles for the log line.
func (e *Engine) dropStaleTasks() staleResult {
	type cand struct {
		id string
		cp Task // 锁内拷的浅快照：staleTask 只读 Dest/Status/Kind，不碰共享的 slice/map
	}
	var cands []cand
	e.mu.Lock()
	for id, t := range e.tasks {
		if t == nil {
			continue
		}
		cands = append(cands, cand{id: id, cp: *t})
	}
	e.mu.Unlock()

	// 磁盘 I/O 全部在锁外。
	res := staleResult{Titles: []string{}}
	gone := make([]cand, 0, len(cands))
	for _, c := range cands {
		switch staleTask(&c.cp) {
		case pathMissing:
			gone = append(gone, c)
		case pathUnreachable:
			res.Unreachable++
		}
	}
	if len(gone) == 0 {
		return res
	}

	// 加锁后复核再删：判定期间这条任务可能被重试、被用户删掉或被"再来一单"。
	e.mu.Lock()
	for _, c := range gone {
		t := e.tasks[c.id]
		if t == nil || t.Status != c.cp.Status || t.Dest != c.cp.Dest {
			continue
		}
		res.Titles = append(res.Titles, textutil.FirstNonEmpty(t.Meta.Title, t.URL))
		delete(e.tasks, c.id)
		delete(e.cancelled, c.id)
		e.clearFinishingLocked(c.id)
		res.Removed++
	}
	e.mu.Unlock()
	if res.Removed > 0 {
		e.save()
		e.emit(Event{Kind: "cleared"})
	}
	return res
}

// dropStaleRecords removes provenance records whose output is gone. Records
// that fail to parse are left alone — a half-written file is not evidence that
// the material was thrown away.
func dropStaleRecords() staleResult {
	res := staleResult{Titles: []string{}}
	provenance.Each(config.ProvenanceDir(), func(e provenance.Entry) bool {
		output := provenance.Field(e, "output")
		if output == "" {
			return true
		}
		switch pathState(config.ProductPath(output), provenance.Field(e, "kind") == "images") {
		case pathPresent:
			return true
		case pathUnreachable:
			res.Unreachable++
			return true
		}
		p := filepath.Join(config.ProvenanceDir(), e.Name)
		if err := os.Remove(p); err != nil {
			log.Printf("素材库对账：%s 的记录删不掉（%v），下次开机再试", e.Name, err)
			return true
		}
		res.Removed++
		// 日志标题回退用不带后缀的 ID，与素材库 / 封面 / 删除一致。
		res.Titles = append(res.Titles, textutil.FirstNonEmpty(provenance.Field(e, "title"), e.ID))
		return true
	})
	return res
}

// SweepReport 是对账一次的结果。五个数字都要能报给用户 —— 他的口径是结论后面
// 直接跟数（「清掉 2 条（队列 1 · 素材库 1）」），只说「已刷新」等于没说。
// Skipped 非空表示整轮跳过（保存目录不可达），此时其它数字一律是 0。
type SweepReport struct {
	Repaired    int    `json:"repaired"`
	Records     int    `json:"records"`
	Tasks       int    `json:"tasks"`
	Unreachable int    `json:"unreachable"`
	Skipped     string `json:"skipped,omitempty"`
}

// SweepStale 把两本账对齐到盘上：成品已经没了的队列卡片与素材库记录一起扔掉。
// 这里**从不删文件**，只动记录。两个触发点共用这一份：开机（main.go）与素材库
// 那颗「刷新」（POST /api/files/reconcile，用户 10-30 要求「需要刷新也跑一次」）。
func (e *Engine) SweepStale() SweepReport {
	// 与 ReconcileRecords 同一把锁：开机对账与手动「刷新」可能同时跑，
	// 边补边删会互相踩。
	e.reconcileMu.Lock()
	defer e.reconcileMu.Unlock()
	// 整轮闸门：保存目录本身不可用/不可达时，一条记录都不动。
	// ⚠ 这道闸不能省，也不能只靠单条 Stat 的错误种类 —— 拔盘后盘符消失，
	// 单条 Stat 报的正是 ErrNotExist，没有这道闸就会把整盘记录当"成品没了"删光。
	root, err := config.OutputDir(e.settings())
	if err != nil || root == "" {
		log.Printf("对账跳过：保存目录不可用（%v），一条记录都没动", err)
		return SweepReport{Skipped: "保存目录不可用，未刷新"}
	}
	if !dirReachable(root) {
		log.Printf("对账跳过：保存目录访问不到（%s），一条记录都没动", root)
		return SweepReport{Skipped: "保存目录访问不到，未刷新"}
	}

	// 先补路径再判"真没了"：ReconcileRecords 可能刚按盘上成品写出新记录，
	// 改名/搬家导致的错位这时已经能对上了，剩下的才是被删掉的素材。
	// 分两行显式排序：先改 Dest，再按改后的 Dest 修字节数，避免当轮漏修。
	repaired := e.repairDests()
	repaired += e.repairSizes()
	recs := dropStaleRecords()
	tasks := e.dropStaleTasks()
	if repaired > 0 {
		log.Printf("对账：%d 处路径或大小按盘上成品改正", repaired)
	}
	if recs.Removed > 0 {
		log.Printf("素材库对账：%d 条记录对应的成品已经不在盘上，记录已删除：%v", recs.Removed, clipList(recs.Titles))
	}
	if tasks.Removed > 0 {
		log.Printf("队列对账：%d 条任务对应的成品已经不在盘上，卡片已删除：%v", tasks.Removed, clipList(tasks.Titles))
	}
	unreachable := recs.Unreachable + tasks.Unreachable
	if unreachable > 0 {
		log.Printf("对账：%d 条暂时访问不到（盘离线或权限不足），记录原样保留", unreachable)
	}
	return SweepReport{
		Repaired:    repaired,
		Records:     recs.Removed,
		Tasks:       tasks.Removed,
		Unreachable: unreachable,
	}
}

// clipList keeps a log line readable when a whole library was cleared by hand.
func clipList(list []string) string {
	if len(list) > 8 {
		list = append(list[:8:8], "…")
	}
	return strings.Join(list, " / ")
}
