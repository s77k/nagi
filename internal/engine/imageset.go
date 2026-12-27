package engine

import "nagi/internal/model"

// 图片集是"一批图"的队列卡片与出处的载体。
//
// 为什么借用 Task：队列里两张卡（视频 / 图片）必须是同一套视觉与同一套动作
// （取消、打开文件夹、删除记录），另造一个类型等于把卡片、SSE、台账各抄一遍。
// 差别只在 Kind 与"进度按张数算" —— 图片没有总字节，百分比只能靠张数。

// AddImageSet 给一批图片建一条**正在跑**的任务卡。
//
// 它不进 worker 队列：真正的下载由 HTTP handler 在同一次请求里做完（几秒到
// 一分钟），这里只是让卡片立刻出现在队列里，让人看见"在存哪几张"。
func (e *Engine) AddImageSet(sourceURL, title, site string, total int, folder string) Task {
	now := nowS()
	t := &Task{
		ID: newID(), URL: sourceURL, Site: site, Status: "running",
		Stage: "下载图片", StageKey: "download", Progress: 0,
		Kind: "images", ImagesTotal: total, Dest: folder,
		CreatedAt: now, StageSpans: map[string]float64{"download_t0": nowF()},
		Meta:    model.Meta{Title: title, SourceURL: sourceURL},
		Log:     []string{},
		Attempt: 1, MaxAttempts: 1,
	}
	e.mu.Lock()
	e.seq++
	t.order = e.seq
	e.tasks[t.ID] = t
	cp := publicCopy(t)
	e.mu.Unlock()
	e.save()
	e.emit(Event{Kind: "added", Task: &cp})
	return cp
}

// ImageSetProgress 更新"已存 N 张 / 共 M 张"和累计字节。
func (e *Engine) ImageSetProgress(id string, done int, bytes int64) {
	e.update(id, func(t *Task) {
		t.ImagesDone = done
		t.BytesDone = bytes
		if t.ImagesTotal > 0 {
			p := float64(done) * 100 / float64(t.ImagesTotal)
			if p > 100 {
				p = 100
			}
			t.Progress = round1(p)
		}
		t.LastProgress = nowF()
	})
}

// EndImageSet 收尾：finished / canceled / error 三选一。
func (e *Engine) EndImageSet(id, status, text, advice string) string {
	final := "canceled" // 中途移除的任务不再有可更新的卡片。
	e.update(id, func(t *Task) {
		if t.Status == "canceled" {
			status, text, advice = "canceled", "", ""
		}
		final = status
		t.Status = status
		t.Stage, t.StageKey = "", ""
		t.FinishedAt = nowS()
		t.ErrorText, t.Advice = text, advice
		if status == "finished" {
			t.Progress = 100
		}
	})
	// 卫生项：收尾时行已经被删（中途 RemoveTask）的话，取消标志没有任何人再
	// 消费 —— 图片路没有 runTask 守卫，会永久滞留。这里必须放在 update 之外
	// 自取 e.mu：update 的 fn 是持锁回调的，塞进去会自锁死。
	e.mu.Lock()
	if _, ok := e.tasks[id]; !ok {
		delete(e.cancelled, id)
	}
	e.mu.Unlock()
	return final
}

// Stopped 给"长循环里每张图开始前检查一次"用（图片下载没有子进程可杀）。
func (e *Engine) Stopped(id string) bool { return e.isCancelled(id) }
