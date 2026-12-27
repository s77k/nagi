package engine

import (
	"testing"

	"nagi/internal/model"
)

// 分轨直播的卡片以前只显示「已录 X 秒 · 0 B」：ffmpeg 的 -progress 把
// total_size 和 out_time_ms 分成两行，旧代码只读了时钟。这里用一个真进程
// 把两种进度行都喂进去，确认字节数也进了任务。
func TestSpawnFFmpegReadsTotalSize(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "ffsize"
	e.mu.Lock()
	e.tasks[id] = &Task{ID: id, Status: "running", Meta: model.Meta{}, StageSpans: map[string]float64{}}
	e.mu.Unlock()

	rc, errs, _ := e.spawnFFmpeg(id,
		[]string{"cmd.exe", "/c", "echo total_size=12345 & echo out_time_ms=1000000 & echo progress=end"})
	if rc != 0 {
		t.Fatalf("假 ffmpeg 应正常退出，rc=%d errs=%v", rc, errs)
	}
	got := e.TaskByID(id)
	if got == nil {
		t.Fatal("任务不见了")
	}
	if got.BytesDone != 12345 {
		t.Fatalf("total_size 应写进 BytesDone，实际 %d", got.BytesDone)
	}
	if got.RecordedSec != 1 {
		t.Fatalf("out_time_ms 仍应换算成秒，实际 %v", got.RecordedSec)
	}
}
