// Package engine owns the download queue: process handling, real progress,
// cancellation, the skip ledger and provenance records.
package engine

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"nagi/internal/cleanup"
	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/errorsx"
	"nagi/internal/guard"
	"nagi/internal/model"
	"nagi/internal/naming"
	"nagi/internal/power"
	"nagi/internal/proc"
	"nagi/internal/provenance"
	"nagi/internal/textutil"
	"nagi/internal/ytdlp"
)

// Task is both the internal state and the JSON the UI consumes.
type Task struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	Site     string `json:"site"`
	Preset   string `json:"preset"`
	Selector string `json:"selector"`
	Playlist bool   `json:"playlist"`
	// FromStart is the user's choice to rewind a livestream to its beginning.
	// Kept on the task so a retry replays the same intent. It only ever applies
	// to the FIRST segment: 「继续录制」和「再录一段」都从现在起录（§7.4）。
	FromStart bool `json:"from_start"`
	// PotSkip says this link only parses with the PO-token rescue pass, so the
	// download has to use it too.
	PotSkip    bool               `json:"pot_skip"`
	Status     string             `json:"status"`
	Stage      string             `json:"stage"`
	StageKey   string             `json:"stage_key"`
	StageSpans map[string]float64 `json:"stage_spans"`
	Progress   float64            `json:"progress"`
	FmtTotal   int                `json:"fmt_total"`
	FmtIndex   int                `json:"fmt_index"`
	Speed      string             `json:"speed"`
	ETA        string             `json:"eta"`
	BytesDone  int64              `json:"bytes_done"`
	// RecordedSec is how much media has actually been written, read from the
	// downloader's own time= banner. A live stream has no total to divide by, so
	// this — not the percentage — is the only honest progress figure.
	RecordedSec float64 `json:"recorded_sec,omitempty"`
	Dest        string  `json:"dest"`
	Via         string  `json:"via"`
	// Kind 区分任务类型：空 = 视频/直播（yt-dlp / ffmpeg 那条），"images" = 一批
	// 图片。图片集没有"字节分母"，进度按张数算，所以单独带两个计数。
	Kind        string     `json:"kind,omitempty"`
	ImagesTotal int        `json:"images_total,omitempty"`
	ImagesDone  int        `json:"images_done,omitempty"`
	CreatedAt   string     `json:"created_at"`
	FinishedAt  string     `json:"finished_at"`
	ErrorCode   string     `json:"error_code"`
	ErrorText   string     `json:"error_text"`
	Advice      string     `json:"advice"`
	Log         []string   `json:"log"`
	Meta        model.Meta `json:"meta"`

	// Attempt is the 1-based try number; MaxAttempts is AutoRetry+1, i.e. the
	// first run plus however many automatic retries the user allowed.
	Attempt     int `json:"attempt"`
	MaxAttempts int `json:"max_attempts"`

	// Verified is nil when the post-download duration check could not run
	// (no known duration, or ffmpeg missing) — "not checked" must stay
	// distinct from "checked and wrong".
	Verified    *bool   `json:"verified,omitempty"`
	VerifyDelta float64 `json:"verify_delta,omitempty"`
	VerifyNote  string  `json:"verify_note,omitempty"`

	// LastProgress 是最近一次看到进度行的时刻（Unix 秒，只在内存里，不入台账）。
	// 直播无数据看门狗（checkLiveWatchdog）拿它判"连着但一字节不出"的挂死。
	LastProgress float64 `json:"-"`

	skipped bool
	ffTS    float64
	order   int64
	// runSeq 是**执行**顺序（worker 认领按它取最小），与 order（展示顺序，快照
	// 倒序）分开：默认入队 FIFO，拖拽重排写负值插队。混用一个字段会让「最新先下」
	// 或「重排只改展示」二者必居其一地错。
	runSeq int64
	// bytesBase is the sum of formats already finished in this attempt; the
	// visible BytesDone = bytesBase + the current format's progress. Without
	// it a 396 MB episode flashed 34.7 MB (last audio track) on the card.
	bytesBase int64
	// tmps are the output paths the downloader announced for this task
	// (its own "Destination:" lines). Cleanup works off these rather than a
	// directory scan, so one task can never delete another task's fragments.
	tmps []string
}

// Stage is one pipeline step.
type Stage struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// StageList is the fixed pipeline shown in every task card.
var StageList = []Stage{
	{"parse", "解析"}, {"queued", "排队"}, {"open", "取席位/清单"},
	{"download", "下载"}, {"merge", "合并"}, {"archive", "归档"},
}

func stageLabel(key string) string {
	for _, s := range StageList {
		if s.Key == key {
			return s.Label
		}
	}
	return key
}

// Event is one SSE payload.
type Event struct {
	Kind string  `json:"kind"`
	At   float64 `json:"at"`
	Task any     `json:"task,omitempty"`
}

// Engine serialises all task mutation behind one mutex.
type Engine struct {
	mu        sync.Mutex
	cond      *sync.Cond
	settings  func() config.Settings
	tasks     map[string]*Task
	procs     map[string]*exec.Cmd
	cancelled map[string]bool
	// finishing marks "stop and keep what we have", which is the opposite of
	// cancelled: the output must survive the process kill.
	finishing map[string]bool
	// splitting marks a task whose "自动切片" hand-off is already in flight, so
	// the 20 s heartbeat cannot start a second save+requeue for the same stream.
	splitting map[string]bool
	// finishingTokens is the fragment guard that comes with that flag, so a
	// cleanup sweep cannot delete the bytes the user just asked to keep.
	finishingTokens map[string][]string
	// work counts the pieces of work that must not be truncated from under
	// them: a task inside runTask, and a salvage/remux on its own. The exit
	// path waits on this before deleting anything (缺陷#1).
	work map[string]int
	// guarded holds the name tokens of fragments a running salvage owns, so a
	// cleanup sweep cannot remove a file that is mid-remux. Reference counted.
	guarded map[string]int
	queue   chan string
	// quitting stops every new pickup and submission: the queue's contents are
	// already marked interrupted, so letting one more task into runTask would
	// just restart the race the exit path is trying to avoid.
	quitting  bool
	listeners map[chan Event]struct{}
	running   int
	desired   int
	workers   int
	seq       int64
	runFront  int64
	lastSave  time.Time
	// errStreak 记**连续**失败了多少次（成功一次即清零）。它只用来决定重试前
	// 等多久，见 run.go 的 backoffFor —— 不参与任何展示。
	errStreak int
	// logEmitAt 记每个任务上一次发日志事件的时间，用来把日志推送节流到每秒一次。
	logEmitAt map[string]time.Time

	// saveMu serialises the ledger write. e.mu cannot do it: save() drops the
	// mutex before touching the disk, so four workers could WriteFile the same
	// path at once and truncate each other (缺陷#3).
	saveMu sync.Mutex
	// reconcileMu 串行化对账：开机对账与素材库手动「刷新」可能同时跑，
	// ReconcileRecords 的「无记录 → 写记录」判定与 SweepStale 的清理交错时
	// 会补出重复出处或边补边删。
	reconcileMu sync.Mutex

	paused bool
}

const maxWorkers = 4

// exitWaitBudget is how long the exit path waits for running tasks and a
// salvage to land before giving up. Giving up is not licence to delete: a
// remux of a long recording can outlast any fixed budget, and truncating it is
// exactly the data loss this whole path exists to prevent.
const exitWaitBudget = 15 * time.Second

// ExitWaitBudget 暴露给 HTTP 退出路径用：那边与引擎自己的 cleanOnExit 必须
// 等同一个预算，两个数字一旦漂移，就会出现"一边认为停好了、另一边还在写盘"。
const ExitWaitBudget = exitWaitBudget

// New loads the persisted ledger and prepares the queue.
func New(settings func() config.Settings) *Engine {
	e := &Engine{
		settings:        settings,
		tasks:           map[string]*Task{},
		procs:           map[string]*exec.Cmd{},
		cancelled:       map[string]bool{},
		finishing:       map[string]bool{},
		splitting:       map[string]bool{},
		finishingTokens: map[string][]string{},
		work:            map[string]int{},
		guarded:         map[string]int{},
		queue:           make(chan string, 500),
		listeners:       map[chan Event]struct{}{},
		desired:         2,
	}
	e.cond = sync.NewCond(&e.mu)
	e.load()
	fixedDest := e.repairDests()
	if fixedDest > 0 {
		log.Printf("队列路径修复：%d 条任务还指着搬家前的旧路径，已按出处记录改正", fixedDest)
	}
	fixedSize := e.repairSizes()
	if fixedSize > 0 {
		log.Printf("队列大小修复：%d 条收尾任务的字节数按盘上成品改正", fixedSize)
	}
	if fixedDest > 0 || fixedSize > 0 {
		e.save()
	}
	return e
}

// repairDests 修一类历史遗留：素材搬进"一条目一文件夹"那一轮只改写了两本账里
// 的出处记录，队列里的任务还留着搬家前的平铺路径 —— 卡片上的「复制路径 / 打开
// 所在文件夹」因此指着一个已经不存在的文件（10-30 用户报"依旧访问不到"）。
// 出处记录里本来就有正确答案（external_id 对得上、文件也真在盘上），照它补一次。
// 只动收尾态任务；进行中 / 排队的绝不碰；重复调用没有副作用（第二次全部 stat 命中）。
func (e *Engine) repairDests() int {
	idx := map[string]string{}
	stamp := map[string]string{}
	provenance.Each(config.ProvenanceDir(), func(rec provenance.Entry) bool {
		id := provenance.Field(rec, "external_id")
		out := provenance.Field(rec, "output")
		// 旧口径是整条记录解进 struct：recorded_at 写成非字符串时 Unmarshal
		// 报错、整条跳过。Field 只把类型不符折成 ""，这里补同一道闸，免得
		// 一条时间戳坏掉的记录被当成"最新"顶掉正确的 dest。
		if v, ok := rec.Data["recorded_at"]; ok && v != nil {
			if _, ok := v.(string); !ok {
				return true
			}
		}
		at := provenance.Field(rec, "recorded_at")
		if id == "" || out == "" {
			return true
		}
		// 同一条链接可能有好几条记录（同一场直播的 p1/p2…），取最新那条。
		if at < stamp[id] {
			return true
		}
		abs := config.ProductPath(out)
		if st, err := os.Stat(abs); err != nil || st.IsDir() {
			return true
		}
		idx[id], stamp[id] = abs, at
		return true
	})
	if len(idx) == 0 {
		return 0
	}
	// 先在锁外取快照、做完磁盘 I/O，最后加锁只改内存：离线/网络盘上 os.Stat 会
	// 阻塞数秒到数十秒，持锁做这件事会把进度更新、SSE、/api/tasks 一起卡死。
	type cand struct{ id, dest, extID string }
	var cands []cand
	e.mu.Lock()
	for id, t := range e.tasks {
		switch t.Status {
		case "running", "queued":
			continue
		}
		if t.Meta.ExternalID == "" || t.Dest == "" {
			continue
		}
		cands = append(cands, cand{id, t.Dest, t.Meta.ExternalID})
	}
	e.mu.Unlock()

	type fix struct{ id, from, to string }
	var fixes []fix
	for _, c := range cands {
		if _, err := os.Stat(config.ProductPath(c.dest)); err == nil {
			continue
		}
		if to, ok := idx[c.extID]; ok {
			fixes = append(fixes, fix{c.id, c.dest, to})
		}
	}

	fixed := 0
	e.mu.Lock()
	for _, f := range fixes {
		t := e.tasks[f.id]
		// 判定期内这条任务被改过（重试、删除记录、搬家）就按现状来，不覆盖。
		if t == nil || t.Dest != f.from {
			continue
		}
		switch t.Status {
		case "running", "queued":
			continue
		}
		t.Dest = f.to
		fixed++
	}
	e.mu.Unlock()
	return fixed
}

// repairSizes corrects the queue card's bytes for finished tasks. Multi-format
// downloads used to leave BytesDone at the size of the last track (the audio),
// so a 396 MB episode showed 34.7 MB until provenance was opened. Only terminal
// tasks are touched; a running task's BytesDone is live progress, not a total.
func (e *Engine) repairSizes() int {
	type cand struct {
		id, dest string
		bytes    int64
	}
	var cands []cand
	e.mu.Lock()
	for id, t := range e.tasks {
		switch t.Status {
		case "running", "queued":
			continue
		}
		if t.Dest == "" {
			continue
		}
		cands = append(cands, cand{id, t.Dest, t.BytesDone})
	}
	e.mu.Unlock()

	// 磁盘 I/O 在锁外（理由同 repairDests）。
	type fix struct {
		id       string
		from, to int64
	}
	var fixes []fix
	for _, c := range cands {
		st, err := os.Stat(config.ProductPath(c.dest))
		if err != nil || st.IsDir() || st.Size() <= 0 {
			continue
		}
		if c.bytes != st.Size() {
			fixes = append(fixes, fix{c.id, c.bytes, st.Size()})
		}
	}

	fixed := 0
	e.mu.Lock()
	for _, f := range fixes {
		t := e.tasks[f.id]
		if t == nil || t.BytesDone != f.from {
			continue
		}
		switch t.Status {
		case "running", "queued":
			continue
		}
		t.BytesDone = f.to
		fixed++
	}
	e.mu.Unlock()
	return fixed
}

// Paused reports whether the queue is holding new downloads.
func (e *Engine) Paused() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.paused
}

// SetPaused holds or releases the queue. In-flight downloads are untouched:
// pausing only stops workers from picking up the next queued task.
func (e *Engine) SetPaused(v bool) {
	e.mu.Lock()
	e.paused = v
	e.cond.Broadcast()
	e.mu.Unlock()
}

// Reorder rewrites the queue order: ids are placed at the front, in the order
// given, so a dragged-to-top task runs next.
func (e *Engine) Reorder(ids []string) int {
	e.mu.Lock()
	n := 0
	for i := len(ids) - 1; i >= 0; i-- {
		t := e.tasks[ids[i]]
		if t == nil {
			continue
		}
		e.seq++
		t.order = e.seq
		// 执行顺序单独写：倒序发负值，ids[0] 拿最小 runSeq（插到所有默认 FIFO
		// 任务前面），worker 认领按 runSeq 取最小 —— 只改 order 的话下载顺序不变。
		e.runFront--
		t.runSeq = e.runFront
		n++
	}
	e.mu.Unlock()
	// Persisting has to happen outside the lock: save() takes it too.
	e.save()
	return n
}

// noteFailure / noteSuccess 维护连败计数。只影响重试前的等待时长，见 backoffFor。
func (e *Engine) noteFailure() int {
	e.errStreak++
	return e.errStreak
}

func (e *Engine) noteSuccess() { e.errStreak = 0 }

// retryable reports whether a task may be put back on the queue.
func retryable(t *Task) bool {
	return t != nil && (t.Status == "error" || t.Status == "canceled" || t.Status == "interrupted")
}

// Retry re-queues one finished-but-unsuccessful task. It is a no-op for
// anything still running or already finished, which keeps the button from
// duplicating a download that is in flight. A full queue also reports failure
// rather than blocking the caller (缺陷#7) — the task keeps its old error state
// so the card still says why it stopped.
//
// 返回值分型：任务本身不可重试回 (false, "")，409 的文案留在 server；排不进队列
// 回 (false, 人话)——那不是"这个任务不能重试"，是"现在接不了"，server 据此回 429
// （与 record-again 同口径）。成功回 (true, "")。
func (e *Engine) Retry(id string) (bool, string) {
	e.mu.Lock()
	t := e.tasks[id]
	if !retryable(t) {
		e.mu.Unlock()
		return false, ""
	}
	if !e.tryEnqueue(id) {
		// quitting 的读必须在临界区里：松了锁再读，判完才置位就漏了。
		text := queueFullText
		if e.quitting {
			text = quittingText
		}
		e.mu.Unlock()
		why, _ := text()
		return false, why
	}
	delete(e.cancelled, id)
	e.clearFinishingLocked(id)
	t.Attempt++
	t.Status = "queued"
	t.Stage, t.StageKey = "排队中", "queued"
	t.Progress = 0
	t.Speed, t.ETA, t.BytesDone = "", "", 0
	// 上一轮的录制时长和落盘路径必须一起归零：卡片上「已录 14 分 08 秒」和
	// 「打开所在文件夹」那两颗按钮读的就是这两个字段，留着会让人以为新一轮
	// 已经录进去东西了，而新进程此刻一个字节都还没写。
	t.RecordedSec, t.Dest = 0, ""
	t.ErrorCode, t.ErrorText, t.Advice = "", "", ""
	// 上一轮的成品时长校验必须一起归零：这三个字段会被 provenance（run.go）
	// 原样抄进出品记录，留着就等于拿旧一轮的结论去标注新一轮的产物。
	t.Verified, t.VerifyDelta, t.VerifyNote = nil, 0, ""
	t.FinishedAt = ""
	t.skipped = false
	t.Via = "" // 上一轮的通道结论不带进新一轮：否则重试永不再走浏览器降级，provenance 也记错工具
	e.seq++
	t.order = e.seq
	t.runSeq = e.seq
	cp := publicCopy(t)
	e.mu.Unlock()

	e.save()
	e.emit(Event{Kind: "added", Task: &cp})
	return true, ""
}

// queueFullText / quittingText 是"排不进队列"的两句话术。Add（生成 error 卡）与
// Retry（带回去给 server 转 429）共用一份，免得两边各改各的、口径漂移。
func queueFullText() (text, advice string) {
	return "下载队列已经排满（500 条）", "等前面的任务跑完再提交；不需要排队的项目可以直接删掉"
}

func quittingText() (text, advice string) {
	return "程序正在退出，没有接这个任务", "等退出完成后再重新打开"
}

// Start launches the fixed worker pool, applies the configured concurrency and
// begins watching for an idle or drained queue.
func (e *Engine) Start() {
	e.mu.Lock()
	for e.workers < maxWorkers {
		e.workers++
		guard.Go("队列 worker", e.worker)
	}
	e.mu.Unlock()
	e.SetConcurrency(e.settings().Concurrent)
	guard.Go("队列监控", e.monitor)
}

// pending counts tasks that still need the workers.
// 调用方必须已经持有 e.mu —— 本函数自己不再加锁（Mutex 不可重入），
// 两个调用点（monitor 与 InflightMaterial）都是在锁内调的，别在未持锁的地方直接调。
func (e *Engine) pending() int {
	n := 0
	for _, t := range e.tasks {
		if t.Status == "queued" || t.Status == "running" {
			n++
		}
	}
	return n
}

// monitor wakes on a slow tick and asks one question: did the queue just drain
// (→ run the "after finish" action)?
//
// ⚠ 这里**曾经**还问第二个问题：「空了这么久，是不是该退了」，也就是空闲自动
// 退出。11-01 整个删掉了（提交 d5f5c20）—— 前后台一体，前台没退程序就不该退。
// 删掉之后，为它服务的 lastActivity / ResetIdle / KeepAliveEvery
// （防"解析一半被退出"）与前端那个倒计时浮条全都成了死代码，一并清掉。

func (e *Engine) monitor() {
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()

	hadWork, drained := false, false
	for range tick.C {
		// 自动切片要先于"有活就不管了"的那句 continue：正在录就是 pending>0，
		// 放在 continue 之后就永远不会触发。看门狗同理——录制中恰恰是它唯一
		// 需要盯的时刻。
		e.checkLiveSplit()
		e.checkLiveWatchdog()
		e.mu.Lock()
		n := e.pending()
		e.mu.Unlock()

		if n > 0 {
			hadWork, drained = true, false
			continue
		}

		if hadWork && !drained {
			drained = true
			e.runAfterFinish()
		}
	}
}

// runAfterFinish acts once per drained queue. Shutdown is scheduled with a
// delay rather than fired immediately, which leaves a window to abort it.
func (e *Engine) runAfterFinish() {
	switch strings.ToLower(strings.TrimSpace(e.settings().AfterFinish)) {
	case power.Sleep:
		log.Printf("队列已取完：按设置进入睡眠")
		if err := power.Suspend(); err != nil {
			log.Printf("进入睡眠失败：%v", err)
		}
	case power.Shutdown:
		log.Printf("队列已取完：按设置关机（60 秒后可取消）")
		if err := power.ScheduleShutdown(60); err != nil {
			log.Printf("安排关机失败：%v", err)
		}
	}
}

// InflightMaterial answers the only question that matters before a deleting
// sweep: could this eat something somebody wants? A queued/running task counts,
// and so does any .part still lying in the output directory — that is a killed
// recorder's footage, not garbage.
//
// 导出是因为退出收尾有两条路要过同一道闸：引擎自己的 cleanOnExit，以及
// server 的 QuitNow（/api/quit 与窗口 × 共用）。两边不同口径的话，同一份
// 中断留下的 .part 会被"空闲自动退出"留下、却被"从页面点退出"删掉。
func (e *Engine) InflightMaterial() (bool, string) {
	e.mu.Lock()
	n := e.pending()
	salvaging := len(e.work) > 0
	e.mu.Unlock()
	if n > 0 {
		return true, fmt.Sprintf("%d 个任务还在队列里", n)
	}
	if salvaging {
		return true, "有素材正在转封装收尾"
	}
	if left := e.fragmentsOnDisk(); len(left) > 0 {
		return true, fmt.Sprintf("输出目录里还有 %d 个 .part 片段", len(left))
	}
	return false, ""
}

// fragmentsOnDisk lists deletable leftovers, minus whatever a live salvage owns.
func (e *Engine) fragmentsOnDisk() []string {
	outDir, err := config.OutputDir(e.settings())
	if err != nil {
		return nil
	}
	out := []string{}
	for _, it := range cleanup.Scan(outDir).Items {
		if it.Kind != cleanup.KindFragment || e.guardedHit(it.Path) {
			continue
		}
		out = append(out, it.Path)
	}
	return out
}

func errText(errs []string) string {
	if len(errs) == 0 {
		return ""
	}
	return "（" + strings.Join(errs, "；") + "）"
}

// CleanTemp deletes every leftover fragment, the scratch directory and the
// thumbnail cache. Safe to call while nothing is downloading; fragments a
// salvage is currently working on are always skipped.
func (e *Engine) CleanTemp() (removed int, freed int64, errs []string) {
	s := e.settings()
	outDir, err := config.OutputDir(s)
	if err != nil {
		outDir = ""
	}
	rep := cleanup.Scan(outDir)
	list := make([]string, 0, len(rep.Items))
	for _, it := range rep.Items {
		list = append(list, it.Path)
	}
	// 同一道闸门：正在跑的任务占着的半成品、还在合并的分片都不算残留。
	paths, skipped := e.KeepClear(list)
	if skipped > 0 {
		log.Printf("清理跳过 %d 个正在写入或正在收尾的素材文件", skipped)
	}
	return cleanup.Remove(paths, cleanup.Roots(s))
}

// SetConcurrency clamps to 1..4 and wakes waiting workers.
func (e *Engine) SetConcurrency(n int) int {
	if n < 1 {
		n = 1
	}
	if n > maxWorkers {
		n = maxWorkers
	}
	e.mu.Lock()
	e.desired = n
	e.cond.Broadcast()
	e.mu.Unlock()
	return n
}

// ActiveWorkers is the number the UI displays.
func (e *Engine) ActiveWorkers() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.desired
}

func (e *Engine) worker() {
	for range e.queue {
		e.mu.Lock()
		// Pausing only gates pickup: whatever is already running keeps going,
		// so a long live recording is never half-written by a pause.
		for e.running >= e.desired || e.paused {
			e.cond.Wait()
		}
		// 退出中不再放新任务进 runTask：队列里的每一条都已经被 StopAll 标成
		// interrupted 了，再开一个就等于让清理和 salvage 抢同一批文件（#1）。
		if e.quitting {
			e.mu.Unlock()
			continue
		}
		// channel 里的那条 id 只是入场券：跑谁按 runSeq 取最小（默认 FIFO，
		// 重排插队）。照券面 id 跑的话 Reorder 只改展示顺序，下载顺序不变。
		// 券与任务不一一对应没关系：每消耗一张券最多跑一个 queued，券数永远
		// 不少于 queued 数，不会饿死；被删任务的券消耗时取不到 queued 就跳过。
		id := e.pickQueuedLocked()
		if id == "" {
			e.mu.Unlock()
			continue
		}
		e.running++
		// 记账必须在同一把锁里：否则退出路径的等待循环可能正好在
		// 「看到 0 个在跑」与「本任务开跑」之间插进去，又开始删东西。
		e.work[id]++
		e.mu.Unlock()

		// worker 不在 HTTP recover 的保护范围内：windowsgui 进程的 stderr 无人看，
		// 一次 panic = 全程序无声消失。这里同步跑，用公共 Wrap 兜住现场。
		guard.Wrap("runTask "+id, func() { e.runTask(id) })()

		e.mu.Lock()
		e.running--
		if e.work[id] <= 1 {
			delete(e.work, id)
		} else {
			e.work[id]--
		}
		e.cond.Broadcast()
		e.mu.Unlock()
	}
}

// pickQueuedLocked 选下一个要跑的任务：runSeq 最小（默认 FIFO，重排写负值插队），
// 同 runSeq（重启后台账归零那批）按 order 升序兜底。调用方持 e.mu。
func (e *Engine) pickQueuedLocked() string {
	id := ""
	var bestRun, bestOrder int64
	for tid, t := range e.tasks {
		if t.Status != "queued" {
			continue
		}
		if id == "" || t.runSeq < bestRun || (t.runSeq == bestRun && t.order < bestOrder) {
			id, bestRun, bestOrder = tid, t.runSeq, t.order
		}
	}
	return id
}

// Pipeline returns the stage list for /api/env.
func (e *Engine) Pipeline() []Stage { return StageList }

// Subscribe registers an SSE listener.
func (e *Engine) Subscribe() chan Event {
	ch := make(chan Event, 500)
	e.mu.Lock()
	e.listeners[ch] = struct{}{}
	e.mu.Unlock()
	return ch
}

// Unsubscribe removes an SSE listener.
func (e *Engine) Unsubscribe(ch chan Event) {
	e.mu.Lock()
	delete(e.listeners, ch)
	e.mu.Unlock()
}

func (e *Engine) emit(ev Event) {
	ev.At = nowF()
	e.mu.Lock()
	chans := make([]chan Event, 0, len(e.listeners))
	for ch := range e.listeners {
		chans = append(chans, ch)
	}
	e.mu.Unlock()
	for _, ch := range chans {
		select {
		case ch <- ev:
		default: // a slow tab must not stall a download
		}
	}
}

// Add enqueues a task and returns its public snapshot. When the queue has no
// room left (or the app is on its way out) the task is recorded as an error
// instead of being dropped quietly — the person pressing the button has to see
// why nothing started (缺陷#7).
func (e *Engine) Add(rawURL, preset, selector string, playlist, fromStart bool, preview map[string]any) Task {
	// 用 rawURL 而不是 url：同文件导入了 net/url（下方 ExternalIDOf 附近的网络
	// 逻辑用 url.Parse），参数叫 url 会在整个 Add 作用域把包遮住。run.go 早就
	// 用 neturl 别名处理了同类问题，这里统一成"不占用包名"的命名。
	site := cookies.SiteOf(rawURL)
	if selector == "" {
		// 没有解析结果（批量入队）时当作直播处理：宁可少一份兼容，也不能给
		// 正在播的 YouTube 套上「视频轨 + 音频轨分开下」的选择器。
		live := true
		if preview != nil {
			live = asBool(preview["is_live"])
		}
		selector = ytdlp.PresetFor(site, preset, live).Selector
	}
	now := nowS()
	t := &Task{
		ID: newID(), URL: rawURL, Site: site, Preset: preset, Selector: selector,
		Playlist: playlist, FromStart: fromStart, PotSkip: asBool(preview["pot_skip"]),
		Status: "queued", Stage: "排队中", StageKey: "queued",
		StageSpans: map[string]float64{"queued_t0": nowF()},
		Progress:   0, FmtTotal: 1, FmtIndex: 0, CreatedAt: now,
		Log: []string{}, Meta: metaFromPreview(preview, rawURL),
		Attempt: 1, MaxAttempts: e.settings().AutoRetry + 1,
	}
	e.mu.Lock()
	e.seq++
	t.order = e.seq
	t.runSeq = e.seq
	// 批量入队没有 preview，任务生来没有 id：目录会退成裸 untitled、定位器认
	// 不出成品（10-31 批量实测 missing_output，文件明明在盘上）。URL 本身往往
	// 带着站点的视频号，抠一个兜底。
	if t.Meta.ExternalID == "" {
		t.Meta.ExternalID = ytdlp.ExternalIDOf(rawURL)
	}
	e.tasks[t.ID] = t
	if !e.tryEnqueue(t.ID) {
		t.Status = "error"
		t.Stage, t.StageKey = "", ""
		t.FinishedAt = now
		t.ErrorCode = "queue_full"
		if e.quitting {
			t.ErrorText, t.Advice = quittingText()
		} else {
			t.ErrorText, t.Advice = queueFullText()
		}
	}
	cp := publicCopy(t)
	e.mu.Unlock()
	e.save()
	e.emit(Event{Kind: "added", Task: &cp})
	return cp
}

// tryEnqueue hands an id to the workers without ever blocking (callers hold
// e.mu). The queue is a buffered channel; a blocking send used to park the HTTP
// handler forever the moment the buffer filled — which it does while paused,
// since nobody drains it then.
func (e *Engine) tryEnqueue(id string) bool {
	if e.quitting {
		return false
	}
	select {
	case e.queue <- id:
		return true
	default:
		return false
	}
}

// LiveCollision reports that this preview describes a live stream which is
// already being recorded (or queued to be). Starting a second one doubles the
// bandwidth on the same uplink and, worse, puts two downloaders on one target
// filename, so it has to be refused at the door rather than discovered later.
// Finished tasks do not count — re-recording a stream is a legitimate thing to
// want, and the name collision is handled by freePath.
func (e *Engine) LiveCollision(preview map[string]any) (Task, bool) {
	if !asBool(preview["is_live"]) {
		return Task{}, false
	}
	return e.liveConflict(textutil.AnyString(preview["id"]), textutil.AnyString(preview["webpage_url"]))
}

// RequeueLive 用任务自己存下的 Meta 入队下一段，整趟不再联网解析。
//
// 「再录一段」（事后接着录）、「继续录制」（保存这一段后接着录）和自动切片走的是
// 同一个入口 —— 从盘上的角度看它们是同一个动作。preview 必须带 is_live + id +
// out_name：少了它们 LiveCollision 认不出是同一场，而取流任务的输出名会被整条
// 查询串撑爆（§6.3）。
//
// fromStart 一律 false：「从头录制」只在**首次入队**生效，续录从现在起录。想精确
// 接上切口只能靠播出时间轴，而我们观测不到它 —— 10-29 撤掉整套回拨的原因，别把它
// 当缺陷修回去（§7.4）。
func (e *Engine) RequeueLive(id string) (Task, bool, string) {
	prev := e.TaskByID(id)
	if prev == nil {
		return Task{}, false, "这个任务已不在列表里"
	}
	if !prev.Meta.Live {
		return Task{}, false, "只有直播能这样接着录"
	}
	preview := map[string]any{
		"is_live":      true,
		"id":           prev.Meta.ExternalID,
		"webpage_url":  prev.URL,
		"title":        prev.Meta.Title,
		"creator":      prev.Meta.Creator,
		"platform":     prev.Meta.Platform,
		"published":    prev.Meta.Published,
		"thumbnail":    prev.Meta.Thumbnail,
		"duration":     prev.Meta.Duration,
		"duration_sec": prev.Meta.DurationSec,
		"live_cap":     prev.Meta.LiveCap,
		"live_status":  prev.Meta.LiveStat,
		"source_url":   prev.Meta.SourceURL,
		"window":       prev.Meta.Window,
		"out_name":     prev.Meta.OutName,
		"pot_skip":     prev.PotSkip,
		"split_tracks": prev.Meta.SplitTracks,
		"manifest":     prev.Meta.Manifest,
	}
	if dup, ok := e.LiveCollision(preview); ok {
		return Task{}, false, "这场直播正在录制中（" +
			textutil.FirstNonEmpty(dup.Meta.Title, dup.URL) + "），不用再开一路"
	}
	nt := e.Add(prev.URL, prev.Preset, prev.Selector, prev.Playlist, false, preview)
	if nt.Status == "error" {
		return nt, false, textutil.FirstNonEmpty(nt.ErrorText, "入队失败")
	}
	return nt, true, ""
}

// checkLiveWatchdog 是直播的"无数据看门狗"（参考 BililiveRecorder 的判定，只抄
// 判定不抄熔断）：`--socket-timeout 15` 管的是 socket 层读超时，抓不住"连接活着、
// 响应头也回了、但流一直不出字节"的挂死 —— 那种进程不退出、任务永远停在录制中。
// 判定成立就杀进程树，已录片段由既有的断连自动保存链收走（need_attention），
// 不重连、不冷却。60 秒阈值：直播的分片正常一两秒一行，是"不出字节"的十倍余量。
func (e *Engine) checkLiveWatchdog() {
	const stallSec = 60.0
	now := nowF()
	type stalled struct {
		id  string
		cmd *exec.Cmd
	}
	var hits []stalled
	e.mu.Lock()
	for id, t := range e.tasks {
		if !t.Meta.Live || t.Status != "running" || t.StageKey != "download" {
			continue
		}
		if t.LastProgress <= 0 || now-t.LastProgress <= stallSec {
			continue
		}
		if cmd := e.procs[id]; cmd != nil && cmd.Process != nil && cmd.ProcessState == nil {
			hits = append(hits, stalled{id, cmd})
			t.LastProgress = now // 只判一次：杀树要几秒，别每 20 秒重复补刀
		}
	}
	e.mu.Unlock()
	for _, h := range hits {
		e.logDetail(h.id, fmt.Sprintf("直播流 %.0f 秒没有任何字节进来，判定为断流；已录片段按断连保存", stallSec))
		killTree(h.cmd)
	}
}

// checkLiveSplit 在每次心跳里看一遍：有没有直播已经录满设定的分钟数。
//
// 心跳是 20 秒一次，所以到点时刻的误差在 ±20 秒内 —— 他要么录 40 分钟整、要么
// 录 40 分 19 秒，对这个用途没有区别，为此加一条独立的高频定时器不值得。
func (e *Engine) checkLiveSplit() {
	min := e.settings().LiveSplitMin
	if min <= 0 {
		return
	}
	e.markSplits(float64(min) * 60)
}

// splitDue 是判据本体，调用方持锁：是直播、正在录、没在收尾、没在切片，且已录
// 秒数到线，五条同时成立才切。
func (e *Engine) splitDue(limitSec float64) []string {
	var due []string
	for id, t := range e.tasks {
		if !t.Meta.Live || t.Status != "running" || e.finishing[id] || e.splitting[id] {
			continue
		}
		if t.RecordedSec < limitSec {
			continue
		}
		due = append(due, id)
	}
	return due
}

// dueSplits 是判据的只读版本，测试用它 —— markSplits 会真的去保存并开下一段，
// 那需要一个活着的进程，拿它测判据会白等 90 秒。
func (e *Engine) dueSplits(limitSec float64) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.splitDue(limitSec)
}

// splitStarter 是把自动切片协程拉起来的接缝。
//
// 生产就是 `go e.autoSplit(id)`。测试必须能把它换成空函数：autoSplit 会走
// FinishAndWait 的 90 秒保存预算，而测试的 t.Cleanup 在那之前就已经把
// config.Root 还原成包目录 —— 协程随后每一次 e.save() 都写进源码树（这条真踩过：
// 一次 go test 之后 internal/engine/data/tasks.json 冒出来，还顺手被提交进了库）。
var splitStarter = func(e *Engine, id string) {
	guard.Go("自动切片", func() { e.autoSplit(id) })
}

// markSplits 认领到点的直播并交给协程去做，回来被认领的 id。
//
// 标志必须在锁内立：否则下一次心跳（20 秒后）会在上一个保存还没跑完时又开一路。
func (e *Engine) markSplits(limitSec float64) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	due := e.splitDue(limitSec)
	for _, id := range due {
		e.splitting[id] = true
		splitStarter(e, id)
	}
	return due
}

// autoSplit 走的是与「保存并继续录制」完全相同的一条路：先 FinishAndWait 把这一
// 段转正，再用任务自己的 Meta 入队下一段。分成两步做会有和手点一样的漏洞 ——
// 保存那 90 秒里前端刷新会把状态冲回去，而"保存成功、入队失败"这种半途状态没人看得见。
func (e *Engine) autoSplit(id string) {
	defer func() {
		e.mu.Lock()
		delete(e.splitting, id)
		e.mu.Unlock()
	}()
	rep := e.FinishAndWait(id, 90*time.Second)
	if rep.OK && rep.Code == "pending" {
		// 转封装 90 秒没跑完：旧任务还挂在 running，此刻 RequeueLive 必被
		// LiveCollision 拒，下一段就永远不开。再等一轮落地（waitForFinish
		// 只轮询，不会重立标志/重杀进程）。
		rep = e.waitForFinish(id, 90*time.Second)
	}
	if !rep.OK {
		// 保存失败意味着整个链条断在这里：没有"继续录"可言，任务已经停在
		// 错误卡上，这句话只是解释卡片为什么停了。
		e.logDetail(id, "自动切片：这一段没能保存（"+rep.Code+"），任务已停在错误卡上")
		return
	}
	nt, ok, why := e.RequeueLive(id)
	if !ok {
		e.logDetail(id, "自动切片：这一段已存成 "+filepath.Base(rep.Dest)+"，但下一段没能开始（"+why+"）")
		return
	}
	e.logDetail(nt.ID, fmt.Sprintf("自动切片：上一段已满，本段从 %s 开始接录", filepath.Base(rep.Dest)))
}

// LiveCollisionURL is the batch entry point's version of LiveCollision. Batch
// enqueues straight from pasted text with no probe, so there is no extractor id
// to compare — only the URL. Without this the batch route could start a second
// recorder for a stream that is already being recorded (#55).
func (e *Engine) LiveCollisionURL(rawURL string) (Task, bool) {
	// IsLiveURL 是按路径后缀认房间的（"/@频道/live"），多一个尾部斜杠它就认不出来了。
	// 这里先抹掉再问，别去动 IsLiveURL 本身 —— 它在别处还按原样用着。
	if !errorsx.IsLiveURL(strings.TrimRight(strings.TrimSpace(rawURL), "/")) {
		return Task{}, false
	}
	return e.liveConflict("", rawURL)
}

// liveConflict matches an already-running recording either by the extractor's
// id (exact, when we have a probe) or by the canonical form of the URL (the
// only thing batch has). Either one hitting is enough to refuse.
func (e *Engine) liveConflict(externalID, rawURL string) (Task, bool) {
	externalID = strings.TrimSpace(externalID)
	key := canonicalLiveURL(rawURL)
	if externalID == "" && key == "" {
		return Task{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.tasks {
		if !t.Meta.Live || (t.Status != "queued" && t.Status != "running") {
			continue
		}
		if externalID != "" && t.Meta.ExternalID == externalID {
			return publicCopy(t), true
		}
		if key != "" && canonicalLiveURL(t.URL) == key {
			return publicCopy(t), true
		}
	}
	return Task{}, false
}

// canonicalLiveURL collapses the spellings that mean the same room: scheme and
// host case, a leading "www.", the query string and a trailing slash. It is
// deliberately shallow — two genuinely different URLs for one room can still
// slip past, and that is accepted: this guard exists to stop the obvious
// double-paste, not to be an identity resolver.
func canonicalLiveURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	if host == "" || path == "" {
		return ""
	}
	return host + path
}

// VodConflict is the VOD counterpart of LiveCollisionURL: it stops the obvious
// double-paste where the same video is already queued or downloading (#55's
// VOD half). finished 不拦 —— 重下一条已经完成的视频是合理需求，撞名由 freePath
// 处理；只拦 queued | running 这两个真会抢文件的状态。
//
// 比较键是「双侧同样归一后相等」：去首尾空白、去尾部斜杠、整体小写。禁止复用
// canonicalLiveURL —— 它剥 query，会把 YouTube 的 /watch?v=a 与 ?v=b 误判成
// 同一条；点播的 query 就是视频身份本身。
func (e *Engine) VodConflict(rawURL string) (Task, bool) {
	key := vodURLKey(rawURL)
	if key == "" {
		return Task{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.tasks {
		if t.Status != "queued" && t.Status != "running" {
			continue
		}
		if vodURLKey(t.URL) == key {
			return publicCopy(t), true
		}
	}
	return Task{}, false
}

// vodURLKey 是 VodConflict 双侧共用的归一化（见其注释）；空串表示没得比。
func vodURLKey(raw string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(raw), "/"))
}

// Cancel marks the task and kills the whole process tree.
func (e *Engine) Cancel(id string) bool {
	e.mu.Lock()
	t := e.tasks[id]
	if t == nil || (t.Status != "queued" && t.Status != "running") {
		e.mu.Unlock()
		return false
	}
	e.cancelled[id] = true
	cmd := e.procs[id]
	t.Status = "canceled"
	t.Stage = ""
	t.StageKey = ""
	t.FinishedAt = nowS()
	cp := publicCopy(t)
	e.mu.Unlock()

	if cmd != nil && cmd.Process != nil && cmd.ProcessState == nil {
		killTree(cmd)
	}
	e.emit(Event{Kind: "progress", Task: &cp})
	e.save()
	return true
}

// CancelClean cancels a task and then deletes the partial files it left on
// disk. It stays separate from Cancel on purpose: a plain cancel keeps the
// .part around, which is what you want when you might resume or inspect it.
func (e *Engine) CancelClean(id string) int {
	if !e.Cancel(id) {
		return 0
	}
	// Windows needs a beat to release the handles after the tree kill.
	time.Sleep(300 * time.Millisecond)
	// 显式「停止，删掉半成品」不受 auto_clean_temp 开关闸：那颗开关管的是
	// 取消/失败后的**自动**清理，人亲手点的删除不该被它挡成一句假话。
	return e.cleanTaskFragments(id, e.settings(), true)
}

// ForgetArchive drops a ledger line so the same link can be taken again.
// Deleting a library record must do this, otherwise re-submitting the link
// would be silently skipped as "already in the ledger".
func (e *Engine) ForgetArchive(externalID string) int {
	return dropArchiveLines(externalID)
}

// StopAllAndWait returns false when it gave up waiting. A false answer means
// "somebody is still writing files" and the caller must then skip any deleting
// cleanup: the old code killed the trees and swept the directory straight away,
// so a "结束并保存" that was mid-remux lost both its `.part` and its
// `.nagi-remux.mp4` when the process was cut off (缺陷#1).
func (e *Engine) StopAllAndWait(budget time.Duration) bool {
	e.mu.Lock()
	e.quitting = true
	cmds := make([]*exec.Cmd, 0, len(e.procs))
	for _, c := range e.procs {
		cmds = append(cmds, c)
	}
	for id, t := range e.tasks {
		if t.Status == "running" || t.Status == "queued" {
			e.cancelled[id] = true
			t.Status = "interrupted"
			t.Stage = ""
			t.StageKey = ""
			t.FinishedAt = nowS()
		}
	}
	// Parked workers have to be woken so they can see the quitting flag and
	// stop pulling from the queue.
	e.cond.Broadcast()
	e.mu.Unlock()
	for _, c := range cmds {
		if c.Process != nil && c.ProcessState == nil {
			killTree(c)
		}
	}
	e.save()
	return e.waitQuiet(budget)
}

// waitQuiet blocks until nothing is downloading or being salvaged. Polling a
// mutex-protected counter keeps this off the cond, which the workers already
// use for slot handover.
func (e *Engine) waitQuiet(budget time.Duration) bool {
	deadline := time.Now().Add(budget)
	for {
		e.mu.Lock()
		quiet := len(e.work) == 0
		e.mu.Unlock()
		if quiet {
			return true
		}
		if !time.Now().Before(deadline) {
			log.Printf("退出等待超过 %s：还有任务在收尾，本次不做删除式清理", budget)
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// beginWork / endWork mark a piece of work that the exit path must not truncate.
// runTask is covered by the worker loop; salvage calls these itself so a remux
// started from anywhere holds the same gate.
func (e *Engine) beginWork(id string) {
	e.mu.Lock()
	e.work[id]++
	e.mu.Unlock()
}

func (e *Engine) endWork(id string) {
	e.mu.Lock()
	if e.work[id] <= 1 {
		delete(e.work, id)
	} else {
		e.work[id]--
	}
	e.mu.Unlock()
}

// Working reports whether anything is still downloading or being salvaged.
func (e *Engine) Working() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.work) > 0
}

// workingFor is the same question for one task: a status that already says
// "interrupted/finished" does not mean the bytes are on disk yet — the salvage
// holding this id's work slot does.
func (e *Engine) workingFor(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.work[id] > 0
}

// protectFragments keeps a running salvage's own files out of a cleanup sweep.
// Tokens are matched against the file name (a "[extID]" marker) or as a path
// prefix when the link has no id at all.
func (e *Engine) protectFragments(tokens []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range tokens {
		e.guarded[t]++
	}
}

func (e *Engine) releaseFragments(tokens []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.releaseLocked(tokens)
}

// releaseLocked is the reference-counted half of the guard; callers hold e.mu.
func (e *Engine) releaseLocked(tokens []string) {
	for _, t := range tokens {
		if e.guarded[t] <= 1 {
			delete(e.guarded, t)
		} else {
			e.guarded[t]--
		}
	}
}

// taskTokens is what "this task owns those fragments" looks like on disk: the
// bracketed id for a named link, the announced file stems when there is no id.
func taskTokens(t *Task) []string {
	if t == nil {
		return nil
	}
	if id := t.Meta.ExternalID; id != "" {
		return []string{naming.Marker(id)}
	}
	out := []string{}
	for _, p := range t.tmps {
		stem := strings.TrimSuffix(p, ".part")
		stem = strings.TrimSuffix(stem, filepath.Ext(stem))
		if stem != "" {
			out = append(out, stem)
		}
	}
	return out
}

// markFinishingLocked records the "结束并保存" request and immediately guards
// the task's fragments. The guard cannot wait for salvage() to start: that call
// sits behind finishSaved's 400 ms handle-release sleep, and a sweep landing in
// that window deletes exactly the bytes the user asked to keep (缺陷#1).
// Callers hold e.mu.
func (e *Engine) markFinishingLocked(id string) {
	e.finishing[id] = true
	tokens := taskTokens(e.tasks[id])
	if len(tokens) == 0 {
		return
	}
	e.finishingTokens[id] = tokens
	for _, t := range tokens {
		e.guarded[t]++
	}
}

// clearFinishing drops the request and, with it, the fragment guard. Every path
// that forgets a finishing flag has to come through here, or the tokens would
// stay protected forever and no cleanup could ever sweep those files again.
func (e *Engine) clearFinishing(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clearFinishingLocked(id)
}

func (e *Engine) clearFinishingLocked(id string) {
	delete(e.finishing, id)
	if tokens, ok := e.finishingTokens[id]; ok {
		e.releaseLocked(tokens)
		delete(e.finishingTokens, id)
	}
	// 任务没了，日志节流的时间戳也跟着走——不然长会话里这张表只增不减。
	delete(e.logEmitAt, id)
}

// guardedHit is the delete gate: a path a salvage still owns is never a
// leftover, even though it looks exactly like one.
func (e *Engine) guardedHit(path string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.guardedHitLocked(path)
}

func (e *Engine) guardedHitLocked(path string) bool {
	if len(e.guarded) == 0 {
		return false
	}
	for tok := range e.guarded {
		// marker 可能落在**目录名**上（一条目一文件夹），只比文件名会漏；
		// containsMarker 看整条路径，与 salvage 扫描同一判据（layout.go）。
		if strings.HasPrefix(path, tok) || containsMarker(path, tok) {
			return true
		}
	}
	return false
}

// ClearList empties the task list. Running downloads are kept (they are already
// writing files); queued ones disappear before a worker can pick them up.
func (e *Engine) ClearList() (removed, kept int) {
	e.mu.Lock()
	for id, t := range e.tasks {
		if t.Status == "running" {
			kept++
			continue
		}
		delete(e.tasks, id)
		delete(e.cancelled, id)
		e.clearFinishingLocked(id)
		removed++
	}
	e.mu.Unlock()
	e.save()
	return removed, kept
}

// PruneList keeps only tasks that still need attention — queued and running —
// and discards the terminal ones (finished / error / canceled / interrupted).
// It exists because a long session leaves the queue full of finished rows.
func (e *Engine) PruneList() (removed, kept int) {
	e.mu.Lock()
	for id, t := range e.tasks {
		switch t.Status {
		case "queued", "running":
			kept++
			continue
		}
		delete(e.tasks, id)
		delete(e.cancelled, id)
		e.clearFinishingLocked(id)
		removed++
	}
	e.mu.Unlock()
	e.save()
	e.emit(Event{Kind: "cleared"})
	return removed, kept
}

// RemoveTask deletes a single task from the queue list — the per-item
// equivalent of PruneList. An active download (queued/running) is stopped first
// so no orphan yt-dlp/ffmpeg is left behind; the record itself is dropped
// regardless of status. It returns false when the task never existed.
func (e *Engine) RemoveTask(id string) bool {
	e.mu.Lock()
	t := e.tasks[id]
	if t == nil {
		e.mu.Unlock()
		return false
	}
	// 删"正在跑"的图片集时，取消标志不能跟着删：HTTP 侧的下载循环每张图前
	// 都查一次 Stopped，标志没了它就永远看不见"已删除"，会把整组图下完，
	// 再落一份幽灵 provenance 记录。只有本轮没有置位的（终态旧残留）才按原
	// 样清掉；视频路运行中删除的标志无人消费，滞留到程序退出，量级一条
	// map 项，有意接受（PROJECT-STATE.md §7.6）。
	active := false
	if t.Status == "queued" || t.Status == "running" {
		active = true
		e.cancelled[id] = true
		cmd := e.procs[id]
		if cmd != nil && cmd.Process != nil && cmd.ProcessState == nil {
			killTree(cmd)
		}
	}
	delete(e.tasks, id)
	if !active {
		delete(e.cancelled, id)
	}
	e.clearFinishingLocked(id)
	e.mu.Unlock()
	e.save()
	e.emit(Event{Kind: "cleared"})
	return true
}

// Snapshot returns newest-first public tasks.
func (e *Engine) Snapshot() []Task {
	e.mu.Lock()
	list := make([]*Task, 0, len(e.tasks))
	for _, t := range e.tasks {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].order > list[j].order })
	out := make([]Task, 0, len(list))
	for _, t := range list {
		out = append(out, publicCopy(t))
	}
	e.mu.Unlock()
	return out
}

// TaskByID returns a copy of one task, or nil when it no longer exists.
func (e *Engine) TaskByID(id string) *Task {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.tasks[id]
	if t == nil {
		return nil
	}
	cp := publicCopy(t)
	return &cp
}

// Stats 是队列摘要。11-02 只留下 `paused` 一个字段：前端读的就只有它
// （`app.js` 里 `d.queue.paused`），而 active/queued/running/workers/finished/failed
// 五个数**没有任何消费者** —— 队列那颗计数是从本地任务列表算的，不是从这里。
// 留着它们的代价不是"占地方"，而是**必须与状态机同步维护**：`need_attention`、
// `interrupted`、`canceled` 三种状态从来没进过这些桶，于是这几个数与列表之和
// 永远对不上，谁看到都会当成 bug 查一遍。删掉之后这个假问题不可能再出现。
// 以后界面真要在顶栏显示队列计数，正确做法是**从已有的任务列表算**，或者那时候
// 再按状态机补一份完整的桶 —— 而不是把这份残缺的捡回来。
type Stats struct {
	Paused bool `json:"paused"`
}

// Stats counts the queue without leaking internal state.
func (e *Engine) Stats() Stats {
	e.mu.Lock()
	defer e.mu.Unlock()
	return Stats{Paused: e.paused}
}

// ---------- mutation helpers ----------

func (e *Engine) update(id string, fn func(*Task)) {
	e.mu.Lock()
	t := e.tasks[id]
	if t == nil {
		e.mu.Unlock()
		return
	}
	fn(t)
	cp := publicCopyLite(t)
	e.mu.Unlock()
	e.emit(Event{Kind: "progress", Task: &cp})
	e.saveThrottled()
}

func (e *Engine) setStage(id, key string) {
	e.mu.Lock()
	t := e.tasks[id]
	if t == nil || t.StageKey == key {
		e.mu.Unlock()
		return
	}
	now := nowF()
	if t.StageKey != "" {
		if start, ok := t.StageSpans[t.StageKey+"_t0"]; ok {
			t.StageSpans[t.StageKey] = round1(now - start)
		}
	}
	// 启动分阶段计时（只写内部诊断字段，界面不读）：把原来混在 open 里的
	// 「起进程 / 重新提取 / 等首字节」拆开，后续优化按数据决策。
	if key == "download" {
		if _, seen := t.StageSpans["extract"]; !seen {
			if start, ok := t.StageSpans["spawn_t0"]; ok {
				t.StageSpans["extract"] = round1(now - start)
			}
		}
	}
	if t.StageKey == "download" {
		if _, seen := t.StageSpans["transfer"]; !seen {
			if start, ok := t.StageSpans["first_byte_t0"]; ok {
				t.StageSpans["transfer"] = round1(now - start)
			}
		}
	}
	t.StageSpans[key+"_t0"] = now
	t.StageKey = key
	t.Stage = stageLabel(key)
	cp := publicCopyLite(t)
	e.mu.Unlock()
	e.emit(Event{Kind: "progress", Task: &cp})
	e.emit(Event{Kind: "stage", Task: &cp})
	e.saveThrottled()
}

// markSpawned 记录从进入 open 到子进程真正启动的耗时（spawn）。只写内部
// StageSpans，供诊断用；重复 spawn（重试/回落）只保留第一次。
func (e *Engine) markSpawned(id string) {
	now := nowF()
	e.mu.Lock()
	if t := e.tasks[id]; t != nil && t.StageSpans != nil {
		if _, seen := t.StageSpans["spawn"]; !seen {
			if start, ok := t.StageSpans["open_t0"]; ok {
				t.StageSpans["spawn"] = round1(now - start)
			}
			t.StageSpans["spawn_t0"] = now
		}
	}
	e.mu.Unlock()
}

// markDest 记录下载器第一次报出输出文件（yt-dlp 的 Destination）的时刻，
// 作为 extract 与 first_byte 的分界。只保留第一次。
func (e *Engine) markDest(id string) {
	now := nowF()
	e.mu.Lock()
	if t := e.tasks[id]; t != nil && t.StageSpans != nil {
		if _, seen := t.StageSpans["dest_t0"]; !seen {
			t.StageSpans["dest_t0"] = now
		}
	}
	e.mu.Unlock()
}

// markFirstByte 记录开始写文件（有 Destination 就以它为界，没有就退回
// download 阶段起点）到第一条进度之间的等待。直播/ffmpeg 直下没有独立的
// Destination，会得到接近 0 的值，这正是它们的真实情况。
func (e *Engine) markFirstByte(id string) {
	now := nowF()
	e.mu.Lock()
	if t := e.tasks[id]; t != nil && t.StageSpans != nil {
		if _, seen := t.StageSpans["first_byte"]; !seen {
			base, ok := t.StageSpans["dest_t0"]
			if !ok {
				base, ok = t.StageSpans["download_t0"]
			}
			if ok {
				t.StageSpans["first_byte"] = round1(now - base)
			}
			t.StageSpans["first_byte_t0"] = now
		}
	}
	e.mu.Unlock()
}

func (e *Engine) setLog(id string, lines []string) {
	e.mu.Lock()
	t := e.tasks[id]
	if t == nil {
		e.mu.Unlock()
		return
	}
	t.Log = append([]string{}, lines...)
	tail := t.Log
	if len(tail) > 15 {
		tail = tail[len(tail)-15:]
	}
	// 节流：录制时 yt-dlp/ffmpeg 每秒刷好几行，每行都发一次 8 KB 的日志包 ——
	// 实测 32 次/12 秒、22 KB/s，而日志面板根本不需要这个刷新率。
	// 丢掉的中间帧没有损失：状态始终是最新的，任务结束时 finished 事件还会带一次完整尾巴。
	now := time.Now()
	if last, ok := e.logEmitAt[id]; ok && now.Sub(last) < logEmitInterval {
		e.mu.Unlock()
		return
	}
	if e.logEmitAt == nil {
		e.logEmitAt = map[string]time.Time{}
	}
	e.logEmitAt[id] = now
	payload := map[string]any{"id": id, "log": tail}
	e.mu.Unlock()
	e.emit(Event{Kind: "log", Task: payload})
}

// logEmitInterval 是日志事件的最小间隔。1 秒足够看"卡在哪一行"，
// 再快只是把同样的 15 行反复发一遍。
const logEmitInterval = time.Second

func (e *Engine) isCancelled(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cancelled[id] || (e.tasks[id] != nil && e.tasks[id].Status == "canceled")
}

// ---------- persistence ----------

type tasksDoc struct {
	UpdatedAt string `json:"updated_at"`
	Tasks     []Task `json:"tasks"`
}

func (e *Engine) load() {
	raw, err := os.ReadFile(config.TasksFile())
	if err != nil {
		return
	}
	var doc tasksDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		// 读不懂就静默当空表是最坏的走法：紧接着的第一次 save 会用只剩
		// 一条记录的台账把整个历史覆盖掉（缺陷#3）。这里至少把原件留一份。
		log.Printf("台账 tasks.json 解析失败（%v），已保留备份，本次按空列表启动；"+
			"下一次保存会覆盖原文件，恢复请从备份复制", err)
		e.backupLedger()
		return
	}
	sort.Slice(doc.Tasks, func(i, j int) bool { return doc.Tasks[i].CreatedAt < doc.Tasks[j].CreatedAt })
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range doc.Tasks {
		t := doc.Tasks[i]
		if t.Status == "running" || t.Status == "queued" {
			t.Status = "interrupted"
			t.Stage = ""
			// stage 和 stage_key 是一对：只清 stage 会留下 running 时代的旧 key，
			// 前端就得自己加「状态优先」那道补偿（web/app.js 的 pipeEl）。
			// 数据自己说清楚，别靠调用方兜。
			t.StageKey = ""
			t.ErrorText = "服务重启时该任务被中断，可重新提交"
		}
		if t.StageSpans == nil {
			t.StageSpans = map[string]float64{}
		}
		// 老台账里的 dest 是绝对路径。文件夹改名/换盘搬走以后，卡片上「打开所在
		// 文件夹」指的是那条路径 —— 读进来时按当前根接一次，文件跟着文件夹搬走
		// 的话就还指得对（接不上才原样留着，界面照实说不在）。
		if t.Dest != "" {
			t.Dest = config.ProductPath(t.Dest)
		}
		if t.Log == nil {
			t.Log = []string{}
		}
		e.seq++
		t.order = e.seq
		t.runSeq = e.seq
		e.tasks[t.ID] = &t
	}
}

// backupLedger copies an unreadable tasks.json to tasks.json.bad-<stamp>,
// skipping the copy when a previous startup already kept one.
func (e *Engine) backupLedger() {
	path := config.TasksFile()
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if matches, _ := filepath.Glob(path + ".bad-*"); len(matches) > 0 {
		log.Printf("台账备份已存在：%s", matches[0])
		return
	}
	kept := fmt.Sprintf("%s.bad-%d", path, time.Now().Unix())
	if err := os.WriteFile(kept, raw, 0o644); err != nil {
		log.Printf("台账备份失败：%v", err)
		return
	}
	log.Printf("台账原文件已保留在：%s", kept)
}

func (e *Engine) saveThrottled() {
	e.mu.Lock()
	if time.Since(e.lastSave) < 2*time.Second {
		e.mu.Unlock()
		return
	}
	e.lastSave = time.Now()
	e.mu.Unlock()
	e.save()
}

func (e *Engine) save() {
	// 取快照与写盘必须同在一把写锁里：先解锁再排队拿 saveMu 时，两次并发
	// save 的落盘顺序可以倒挂，旧快照后写会把较新的台账覆盖回退一步。
	// 锁序固定为 saveMu → e.mu，与调用方不持 e.mu 调 save() 的既有约定一致。
	e.saveMu.Lock()
	defer e.saveMu.Unlock()
	e.mu.Lock()
	list := make([]Task, 0, len(e.tasks))
	for _, t := range e.tasks {
		list = append(list, saveSnapshot(t))
	}
	sort.Slice(list, func(i, j int) bool { return list[i].order < list[j].order })
	if len(list) > 400 {
		// 只留最后 400 条 —— 但**在跑和在排队的**一条都不能裁：它们的 order 可能
		// 很老（一场直播从早上录到晚上），被裁掉之后重启就再没人知道盘上那个
		// .part 归谁写。裁掉的都只是已经收尾的历史记录。
		cut := len(list) - 400
		active := make([]Task, 0, cut)
		for _, t := range list[:cut] {
			if t.Status == "running" || t.Status == "queued" {
				active = append(active, t)
			}
		}
		// active 的 order 都比 list[cut] 小，拼在前面仍是升序。
		list = append(active, list[cut:]...)
	}
	doc := tasksDoc{UpdatedAt: nowS(), Tasks: list}
	e.mu.Unlock()

	raw, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return
	}
	// saveMu, not e.mu: the write has to be exclusive, but it must not happen
	// while the queue is locked up.
	err = config.WriteFileAtomic(config.TasksFile(), raw, 0o644)
	if os.IsNotExist(err) {
		config.EnsureDirs()
		err = config.WriteFileAtomic(config.TasksFile(), raw, 0o644)
	}
	if err != nil {
		log.Printf("台账写入失败：%v", err)
	}
}

// ---------- misc ----------

func publicCopy(t *Task) Task {
	cp := saveSnapshot(t)
	if len(cp.Log) > 15 {
		cp.Log = cp.Log[len(cp.Log)-15:]
	}
	return cp
}

// publicCopyLite 是推给 SSE 的那一版：不带日志。
//
// 进度事件里 89% 的体积是日志尾巴（实测单条 10.6 KB，其中 9.5 KB 是 log），而日志
// 本来就有自己的事件通道，等于同一份内容每秒重复发两三遍。直播一录就是几小时，
// 这部分是纯粹的浪费 —— 每小时上百 MB 全推给浏览器。
// 前端收到不带 log 的整条任务时必须保留已有的日志（app.js 的 upsertLive），
// 否则"整条替换"会把它抹掉。
func publicCopyLite(t *Task) Task {
	cp := publicCopy(t)
	cp.Log = nil
	return cp
}

// saveSnapshot detaches the two fields the workers keep mutating in place.
// A plain *t is not enough: Log shares its backing array with the live task,
// and StageSpans is the very same map. Both encoders (the ledger write here,
// the SSE write in the event loop) run after e.mu has been released, so a
// worker that appends a log line or records a stage span during that window is
// writing memory something else is reading. For the map that is not a benign
// torn value — Go raises `concurrent map read and map write` as a fatal error
// that no recover() can catch, and the process dies mid-recording.
func saveSnapshot(t *Task) Task {
	cp := *t
	cp.Log = append([]string{}, t.Log...)
	cp.StageSpans = make(map[string]float64, len(t.StageSpans))
	for k, v := range t.StageSpans {
		cp.StageSpans[k] = v
	}
	return cp
}

func metaFromPreview(p map[string]any, rawURL string) model.Meta {
	m := model.Meta{SourceURL: rawURL}
	if p == nil {
		// 批量入队没有解析环节，preview 是 nil。以前这样进来的直播任务 Meta.Live
		// 一直是 false：卡片不显示「录制中/已录」，防撞也永远认不出它（#55）。
		// 没有解析结果可依，就退回按 URL 形态判断。
		m.Live = errorsx.IsLiveURL(rawURL)
		return m
	}
	m.Title = textutil.AnyString(p["title"])
	m.Creator = textutil.AnyString(p["creator"])
	m.Platform = textutil.AnyString(p["platform"])
	m.Duration = textutil.AnyString(p["duration"])
	m.DurationSec = asFloat(p["duration_sec"])
	m.Published = textutil.AnyString(p["published"])
	m.ExternalID = textutil.AnyString(p["id"])
	m.Thumbnail = textutil.AnyString(p["thumbnail"])
	m.Live = asBool(p["is_live"])
	m.LiveStat = textutil.AnyString(p["live_status"])
	m.LiveCap = textutil.AnyString(p["live_cap"])
	m.OutName = textutil.AnyString(p["out_name"])
	m.SplitTracks = asBool(p["split_tracks"])
	m.Manifest = textutil.AnyString(p["manifest"])
	m.HandoffAudio = textutil.AnyString(p["handoff_audio"])
	if !m.Live {
		m.Live = m.LiveStat == "is_live" || m.LiveStat == "is_upcoming"
	}
	if src := textutil.AnyString(p["source_url"]); src != "" {
		m.SourceURL = src
	}
	if w, ok := p["window"]; ok && w != nil {
		raw, err := json.Marshal(w)
		if err == nil {
			_ = json.Unmarshal(raw, &m.Window)
		}
	}
	return m
}

func asBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true" || x == "1"
	case float64:
		return x != 0
	}
	return false
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case string:
		var f float64
		fmt.Sscanf(x, "%f", &f)
		return f
	}
	return 0
}

func newID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%012x", time.Now().UnixNano()&0xffffffffffff)
	}
	return hex.EncodeToString(b[:])
}

func nowF() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func nowS() string { return time.Now().Format("2006-01-02 15:04:05") }

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func killTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	proc.KillTree(cmd.Process.Pid)
	_ = cmd.Process.Kill()
}

// mediaExt is the whitelist used when locating the produced file. Sidecars like
// .info.json / .jpg get newer mtimes and must never be mistaken for the video.
var mediaExt = map[string]bool{
	".mp4": true, ".mkv": true, ".webm": true, ".m4a": true, ".mp3": true,
	".opus": true, ".ogg": true, ".wav": true, ".flac": true, ".aac": true,
	".flv": true, ".ts": true, ".mov": true, ".avi": true, ".wmv": true,
}

var (
	rePct      = regexp.MustCompile(`\[download\]\s+(\d{1,3}(?:\.\d+)?)%`)
	reETA      = regexp.MustCompile(`ETA\s*([0-9:]+)`)
	reSpeed    = regexp.MustCompile(`at\s+([0-9.]+\s*\w+)/s`)
	reDone     = regexp.MustCompile(`has already been (?:downloaded|recorded in the archive)`)
	reSkipID   = regexp.MustCompile(`\[download\] (\S+): has already been`)
	reDest     = regexp.MustCompile(`\[download\] Destination: (.+)$`)
	rePlaylist = regexp.MustCompile(`^\[(\w+)(?::\w+)?\]\s+(\d+)/(\d+)`)
	reFFTime   = regexp.MustCompile(`time=\s*(\d+):(\d+):(\d+)`)
	reFFSize   = regexp.MustCompile(`size=\s*([\d.]+)\s*(KiB|MiB|GiB)`)
	reFFSpeed  = regexp.MustCompile(`speed=\s*([\d.]+)x`)
	reOfSize   = regexp.MustCompile(`of ~?\s*([\d.]+)\s*(KiB|MiB|GiB)`)
	reFmtCount = regexp.MustCompile(`Downloading (\d+) format\(s\)`)
	// 直播没有总大小，yt-dlp 打的是这一句而不是 `[download] 12% of ~ 1.2MiB`：
	// `[download]  22.80MiB at  742.00KiB/s (00:00:31)`。老解析表里一个都不认它，
	// 于是 B 站直播录了半分钟，卡片上「已录」和字节数一直空着（10-30 用户报）。
	reLiveDl      = regexp.MustCompile(`\[download\]\s+([\d.]+)\s*(KiB|MiB|GiB|TiB)\s+at\s+[^\s]+\s+\((\d+):(\d+):(\d+)\)`)
	reMerge       = regexp.MustCompile(`Merging formats into "(.+?)"`)
	reFFOut       = regexp.MustCompile(`out_time_ms=(\d+)`)
	reFFTotalSize = regexp.MustCompile(`^total_size=(\d+)`)
	reFFEnd       = regexp.MustCompile(`^progress=(end|continue)`)
	// ffmpeg -progress 吐的键值行。只列真正会出现的键：宁可漏收一行噪音，
	// 也别把一行正常日志误吞进"不进日志"那一支。
	reProgressKV = regexp.MustCompile(`^(bitrate|total_size|out_time_us|out_time_ms|out_time|dup_frames|drop_frames|speed|progress|stream_\d+_\d+_q)=`)
)

// isProgressKV reports whether a line is one of ffmpeg's -progress key=value
// records. They feed the clock, not the log: the panel is for "what happened",
// and twelve of these per second push the real messages out of the tail.
func isProgressKV(line string) bool { return reProgressKV.MatchString(line) }

// sizeMultiplier converts the units yt-dlp and ffmpeg print into bytes. Both
// spell those units with a capital B — KiB/MiB/GiB/TiB — which are powers of 1024,
// not 1000. Reading them as 1e3/1e6/1e9 made "已下多少" about 7 % short on a
// GiB-sized stream, and that number is what the card and the quit dialog show.
// TiB 不是纸上谈兵：reLiveDl 的捕获组就写了它（yt-dlp 直播那行 ` 22.80MiB at
// …` 涨过 1024 GiB 就会换单位），落进 default 会让卡片字节数小 1024^4 倍。
// 其余不是这两个工具会打出来的单位（含 kB 这类千进制写法）一律按 1 处理，
// 宁可少算也别把没认出来的单位当成已认出来。
func sizeMultiplier(unit string) float64 {
	switch unit {
	case "KiB":
		return 1 << 10
	case "MiB":
		return 1 << 20
	case "GiB":
		return 1 << 30
	case "TiB":
		return 1 << 40
	}
	return 1
}
