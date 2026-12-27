package engine

import (
	"strconv"
)

// clockSecs 把 HH:MM:SS 折成秒。yt-dlp 的直播进度行与 ffmpeg 的时间戳行原来各写
// 一遍三连 Atoi（11-29 审查 V4 收拢）。
func clockSecs(h, m, s string) float64 {
	hh, _ := strconv.Atoi(h)
	mm, _ := strconv.Atoi(m)
	ss, _ := strconv.Atoi(s)
	return float64(hh*3600 + mm*60 + ss)
}

func (e *Engine) viaOf(id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t := e.tasks[id]; t != nil {
		return t.Via
	}
	return ""
}

func (e *Engine) extIDOf(id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t := e.tasks[id]; t != nil {
		return t.Meta.ExternalID
	}
	return ""
}

func (e *Engine) emitTask(kind, id string) {
	e.mu.Lock()
	t := e.tasks[id]
	var cp Task
	if t != nil {
		cp = publicCopy(t)
	}
	e.mu.Unlock()
	if t != nil {
		e.emit(Event{Kind: kind, Task: &cp})
	}
}

// ---------- small helpers ----------

func tailLast(list []string, n int) []string {
	if len(list) <= n {
		return list
	}
	return list[len(list)-n:]
}
