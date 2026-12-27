package server

import (
	"context"
	"encoding/json"
	"fmt"
	"nagi/internal/textutil"
	"net/http"
	"os"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/engine"
	"nagi/internal/ytdlp"
)

// ---------- tasks ----------

type taskIn struct {
	URL      string  `json:"url"`
	Preset   string  `json:"preset"`
	Selector *string `json:"selector"`
	Playlist bool    `json:"playlist"`
	// FromStart asks yt-dlp to rewind a livestream to the moment it began.
	// Only meaningful where the site exposes it; the engine drops the flag
	// elsewhere rather than pretending it worked.
	FromStart bool           `json:"from_start"`
	Preview   map[string]any `json:"preview"`
}

// batchIn accepts either URLs[] (from a split textarea) or Text (raw paste).
type batchIn struct {
	URLs     []string `json:"urls"`
	Text     string   `json:"text"`
	Preset   string   `json:"preset"`
	Selector *string  `json:"selector"`
	Playlist bool     `json:"playlist"`
}

func (s *Server) handleAddTask(w http.ResponseWriter, r *http.Request) {
	extensionOrigin(w, r) // 同 handleParse：Firefox 的扩展入队路径要 ACAO
	var body taskIn
	if !decodeBody(w, r, &body) {
		return
	}
	u, ok := normalizeURL(w, body.URL)
	if !ok {
		return
	}
	if target := resolveShortLink(r.Context(), u, s.Settings()); target != u {
		u = ytdlp.CanonicalURL(target)
	}
	body.URL = u
	preset, selector := presetOf(body.Preset), selectorOf(body.Selector)
	if dup, ok := s.eng.LiveCollision(body.Preview); ok {
		writeErr(w, http.StatusConflict, fmt.Sprintf(
			"这场直播已经在录了（任务 %s，%s）—— 先结束那一段再接手，别让两个下载器抢同一个文件",
			dup.ID, dup.Stage))
		return
	}
	// 点播版的防撞与直播并列（#55）：同一条视频已经排队/在下载时，第二个任务
	// 只会和它抢同一个文件。判据见 engine.VodConflict 的注释。
	if dup, ok := s.eng.VodConflict(body.URL); ok {
		writeErr(w, http.StatusConflict, fmt.Sprintf(
			"这条已经在下载/排队中（任务 %s，%s）—— 别让两个下载器抢同一个文件", dup.ID, dup.Stage))
		return
	}
	task := s.eng.Add(body.URL, preset, selector, body.Playlist, body.FromStart, body.Preview)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "task": task})
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	tasks := s.eng.Snapshot()
	if tasks == nil {
		tasks = []engine.Task{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.eng.Cancel(id) {
		// 区分两种失败：任务根本不在（404），还是在但已经收尾态、没有可取消的东西
		//（409——前端拿这个码弹一句"已经结束的任务不用取消"比静默 ok:false 诚实）。
		if s.eng.TaskByID(id) == nil {
			writeErr(w, http.StatusNotFound, "任务不存在或已被清理："+id)
			return
		}
		writeErr(w, http.StatusConflict, "这个任务已经结束，没有正在跑的东西可取消")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleCancelClean stops a task and then deletes the partial files it left
// behind — the "彻底结束，不留后台占用和磁盘垃圾" action.
func (s *Server) handleCancelClean(w http.ResponseWriter, r *http.Request) {
	removed := s.eng.CancelClean(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

// handleFinishTask stops a running download and keeps what was written — the
// "结束并保存" action a live recording needs. Distinct from cancel-clean, which
// throws the partial away.
func (s *Server) handleFinishTask(w http.ResponseWriter, r *http.Request) {
	rep := s.eng.FinishAndWait(r.PathValue("id"), 90*time.Second)
	writeJSON(w, http.StatusOK, rep)
}

// handleRetry re-queues a failed / cancelled / interrupted task so the user
// does not have to re-paste and re-parse the link.
//
// 失败分两型：任务本身不可重试 → 409 原句；排不进队列（队列满/正在退出）→ 429 带
// engine 给的人话，与 record-again 同口径 —— 那不是"这个任务不能重试"，是"现在接不了"。
func (s *Server) handleRetry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ok, why := s.eng.Retry(id)
	if !ok {
		if why == "" {
			writeErr(w, http.StatusConflict, "只有失败、已取消或被中断的任务能重试")
		} else {
			writeErr(w, http.StatusTooManyRequests, why)
		}
		return
	}
	task := s.eng.TaskByID(id)
	if task == nil {
		// Retry 成功之后任务被并发删除是这个窗口里唯一能走到这里的路径。
		// TaskByID 返回的是 nil 指针而不是空结构体，直接 marshal 出去前端会
		// 收到 "task": null，看着像重试失败了。
		writeErr(w, http.StatusNotFound, "这个任务已不在列表里")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "task": task})
}

// handleRecordAgain starts another recording of the same live stream after a
// cut, without re-parsing the link.
//
// 为什么值得单开一个口子：以前"结束并保存"之后想接着录，只能把链接再粘一遍 ——
// 那要重新走一次解析，而现在解析正是最容易被"Sign in to confirm you're not a bot"
// 挡下来的那一步（见 §6.2：同一出口上一分钟还通、下一分钟就拒）。刚录完一场却因为
// 重新解析被挡住而接不上，是最亏的一种失败。这里用任务自己存的 Meta 重建一个最小
// preview 直接入队，整趟不再联网解析。真正的重建逻辑在 engine.RequeueLive，
// 「继续录制」和自动切片也走那一个入口（以前 server 里另写了一份，两份会长歪）。
func (s *Server) handleRecordAgain(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	nt, ok, why := s.eng.RequeueLive(id)
	if !ok {
		code := http.StatusConflict
		if nt.Status == "error" {
			code = http.StatusTooManyRequests // 队列满：换个说法才是人话
		}
		writeErr(w, code, why)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "task": nt})
}

// handleLiveContinue is the「保存这一段 + 继续录制」one-step action: stop the
// current recording, keep what was written, and immediately start the next
// segment. It is FinishAndWait plus requeueLive fused into one call — as two
// HTTP round-trips from the frontend, the window between them would let a
// manual refresh re-enable the buttons mid-save, and a dropped connection after
// the finish would leave the stream unrecorded with nobody the wiser.
func (s *Server) handleLiveContinue(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	prev := s.eng.TaskByID(id)
	if prev == nil {
		writeErr(w, http.StatusNotFound, "没有这个任务")
		return
	}
	if !prev.Meta.Live {
		writeErr(w, http.StatusConflict, "只有直播能这样接着录")
		return
	}
	// 「继续录制」也可能被点在**已经落地**的任务上：SSE 丢事件与前端 30 秒兜底
	// 校准之间有个窗口，卡片还显示"录制中"而任务其实已被断连自动保存收走。
	// 这时 FinishAndWait 回 not_running —— 素材早就保住了，报"没能保存这一段"
	// 是句假话，直接开下一片。
	rep := s.eng.FinishAndWait(id, 90*time.Second)
	saved := rep.OK
	if !rep.OK && rep.Code != "not_running" {
		if rep.Code == "pending" {
			// 转封装还没跑完，任务还占着"正在录"的身份。这时候入队会被
			// LiveCollision 拒掉，所以明确回一个可恢复的失败，前端提示稍后再续。
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "pending": true, "note": rep.Note})
			return
		}
		writeErr(w, http.StatusConflict, textutil.FirstNonEmpty(rep.ErrorText, "没能保存这一段"))
		return
	}
	// 保存成功后开下一段：RequeueLive 自己会再取一次任务（这时状态已落地，
	// finished / need_attention 都行，Meta 不变），并且挡住"同一场已经在录"。
	nt, ok, why := s.eng.RequeueLive(id)
	if !ok {
		code := http.StatusConflict
		if nt.Status == "error" {
			code = http.StatusTooManyRequests
		}
		writeErr(w, code, why)
		return
	}
	out := map[string]any{"ok": true, "task": nt}
	if saved {
		out["report"] = rep
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRemoveTask deletes a single task from the queue list — the per-item
// equivalent of prune. Active downloads are stopped first by the engine.
func (s *Server) handleRemoveTask(w http.ResponseWriter, r *http.Request) {
	if !s.eng.RemoveTask(r.PathValue("id")) {
		writeErr(w, http.StatusNotFound, "没有这个任务")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleForgetRescue 清掉两条记忆：这一轮出口下"PO token 也没用"的判断，和
// data/pot_skip.json 里那批"这条链接必须走救援回合"的记账。
//
// 现行口径：救援判决按**实测出口 IP** 分节点记账，dead 命中前还会同步补测一次出口
// （proxy.FirstEgressIPFresh，仅此一处等网）—— 他换节点立刻重跑时，量到新出口就按
// 新键继续救援，不再误拦。这颗手动按钮退为兜底（比如回显服务全答不上、按地址记了
// 一笔想清掉），保留不删；清掉之后一切照跑，这不是冷却，也不会拦住他重试（§2 第 11 条）。
func (s *Server) handleForgetRescue(w http.ResponseWriter, r *http.Request) {
	links := 0
	if raw, err := os.ReadFile(config.PotSkipFile()); err == nil {
		var doc struct {
			IDs []string `json:"ids"`
		}
		if json.Unmarshal(raw, &doc) == nil {
			links = len(doc.IDs)
		}
		_ = os.Remove(config.PotSkipFile())
	}
	ytdlp.ResetRescueMemory()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "links": links,
		"note": fmt.Sprintf("已清掉 %d 条链接的旧判定，和这一轮出口的\"PO token 没用\"判断；之后按新节点重新来", links)})
}

// handlePause holds the queue. Downloads already running are left alone on
// purpose: killing a half-written recording is worse than letting it finish.
func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	s.eng.SetPaused(true)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "paused": true})
}

// handleResume releases a paused queue and wakes the workers.
func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	s.eng.SetPaused(false)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "paused": false})
}

// handleReorder applies a drag-and-drop result: the given ids become the front
// of the queue in the order supplied.
func (s *Server) handleReorder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "moved": s.eng.Reorder(body.IDs)})
}

// handleAddBatch queues many links at once. It takes either a JSON array or a
// plain textarea blob (one link per line), matching how a batch is collected.
func (s *Server) handleAddBatch(w http.ResponseWriter, r *http.Request) {
	var body batchIn
	if !decodeBody(w, r, &body) {
		return
	}
	raw := body.URLs
	if len(raw) == 0 && strings.TrimSpace(body.Text) != "" {
		raw = splitLines(body.Text)
	}
	if len(raw) == 0 {
		writeErr(w, http.StatusBadRequest, "没有可入队的链接")
		return
	}
	const batchLimit = 200
	truncated := false
	if len(raw) > batchLimit {
		raw, truncated = raw[:batchLimit], true
	}
	preset, selector := presetOf(body.Preset), selectorOf(body.Selector)
	settings := s.Settings()
	// 批量里的分享短链先并发展开（最多 6 路），再走与单条口同一序幕：折规范形态
	// → 校验 → 防撞。整批共享一个时限，避免很多无响应短链逐轮叠加等待。
	resolveCtx, cancelResolve := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancelResolve()
	expanded := make([]string, len(raw))
	forEachIndexed(len(raw), 6, func(i int) {
		u := strings.TrimSpace(raw[i])
		if u == "" {
			return
		}
		u = ytdlp.CanonicalURL(u)
		if ok, _ := ytdlp.ValidateURL(u); ok {
			if target := resolveShortLink(resolveCtx, u, settings); target != u {
				u = target
			}
			u = ytdlp.CanonicalURL(u)
		}
		expanded[i] = u
	})
	added := make([]engine.Task, 0, len(raw))
	rejected := make([]string, 0)
	for _, u := range expanded {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if ok, why := ytdlp.ValidateURL(u); !ok {
			rejected = append(rejected, u+"："+why)
			continue
		}
		// 防撞在批量口也要做（#55）。这里没有解析结果，只能按 URL 形态判是不是直播，
		// 再和正在录的那条比对同一间房间 —— 同一场直播开两个录制器会互相抢 .part。
		if dup, ok := s.eng.LiveCollisionURL(u); ok {
			rejected = append(rejected, u+"：这条直播已经在录制中（"+
				textutil.FirstNonEmpty(dup.Meta.Title, dup.URL)+"）")
			continue
		}
		// 点播同一条已经排队/在下载也不许再排一个（#55），判据与单条口同一套。
		if dup, ok := s.eng.VodConflict(u); ok {
			rejected = append(rejected, u+"：这条已经在下载/排队中（任务 "+dup.ID+"）")
			continue
		}
		// 批量入队没有解析环节，拿不到「能不能回溯」的判断，一律按当前时刻录。
		added = append(added, s.eng.Add(u, preset, selector, body.Playlist, false, nil))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "tasks": added, "rejected": rejected, "truncated": truncated,
	})
}

func splitLines(s string) []string {
	out := []string{}
	for _, ln := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if v := strings.TrimSpace(ln); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (s *Server) handleClear(w http.ResponseWriter, r *http.Request) {
	removed, kept := s.eng.ClearList()
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed, "kept": kept})
}

// handlePrune drops tasks that already reached a terminal state, keeping
// anything still queued or downloading. It is the "clear the noise, keep the
// work" counterpart of handleClear.
func (s *Server) handlePrune(w http.ResponseWriter, r *http.Request) {
	removed, kept := s.eng.PruneList()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed, "kept": kept})
}
