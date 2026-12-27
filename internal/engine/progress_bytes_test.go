package engine

import (
	"testing"

	"nagi/internal/model"
)

// yt-dlp 的进度是每条轨各自 0→100%；卡片要显示总和，不能只显示最后一条
// 音频轨。下一条 Destination 出现时把上一条封进 bytesBase。
func TestMultiFormatBytesAccumulate(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "bytes"
	e.tasks[id] = &Task{ID: id, Status: "running", Meta: model.Meta{}, StageSpans: map[string]float64{}}

	var cur, errs []string
	e.parseLine(id, "[download] Destination: a.f137.mp4", &cur, &errs)
	e.parseLine(id, "[download] 100% of   10.00MiB at 1.00MiB/s ETA 00:00", &cur, &errs)
	if got := e.TaskByID(id).BytesDone; got != 10*1024*1024 {
		t.Fatalf("第一条轨应为 10 MiB，实际 %d", got)
	}

	e.parseLine(id, "[download] Destination: a.f140.m4a", &cur, &errs)
	e.parseLine(id, "[download] 100% of    2.00MiB at 1.00MiB/s ETA 00:00", &cur, &errs)
	if got := e.TaskByID(id).BytesDone; got != 12*1024*1024 {
		t.Fatalf("两条轨合计应为 12 MiB，实际 %d", got)
	}
}

// 直播的进度行既没有百分比也没有总大小：
// `[download]  22.80MiB at  742.00KiB/s (00:00:31)`。老的解析表一条都不认它，于是
// B 站直播录了半分钟，卡片上「已录」和字节数全是空的（10-30 用户报）。
func TestParseLineReadsLiveProgressWithoutPercent(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "livebytes"
	e.tasks[id] = &Task{ID: id, Status: "running", Meta: model.Meta{Live: true}, StageSpans: map[string]float64{}}

	var cur, errs []string
	e.parseLine(id, "[download]  22.80MiB at  742.00KiB/s (00:00:31)", &cur, &errs)
	got := e.TaskByID(id)
	sizeMiB := 22.80
	want := int64(sizeMiB * float64(1024*1024))
	if got.BytesDone != want {
		t.Errorf("字节数应为 %d（22.80 MiB），实际 %d", want, got.BytesDone)
	}
	if got.RecordedSec != 31 {
		t.Errorf("已录时钟应为 31 秒，实际 %v", got.RecordedSec)
	}
	if got.Speed == "" {
		t.Error("速度没解析出来，卡片上会少一项")
	}
	if got.Progress != 0 {
		t.Errorf("直播没有分母，不许从这行造出百分比：%v", got.Progress)
	}
}

// 有终点的回放（X Space 回放等）带总时长：yt-dlp 委托 ffmpeg 时进度行只有
// time= 没有百分比，卡片要靠「已录时钟 / 总时长」算出真进度；正在播的直播
// DurationSec=0，仍不许造百分比。
func TestReplayProgressUsesKnownDuration(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "replay"
	e.tasks[id] = &Task{ID: id, Status: "running",
		Meta: model.Meta{DurationSec: 100}, StageSpans: map[string]float64{}}
	var cur, errs []string
	e.parseLine(id, "size=    2304KiB time=00:00:25.00 bitrate=  92.5kbits/s speed=56.5x elapsed=0:00:03.61", &cur, &errs)
	got := e.TaskByID(id)
	if got.Progress != 25 {
		t.Errorf("已录 25s / 总长 100s 应为 25%%，实际 %v", got.Progress)
	}
	if got.RecordedSec != 25 || got.BytesDone == 0 {
		t.Errorf("时钟/字节没记下：%v %d", got.RecordedSec, got.BytesDone)
	}

	const live = "liveonly"
	e.tasks[live] = &Task{ID: live, Status: "running", Meta: model.Meta{Live: true}, StageSpans: map[string]float64{}}
	e.parseLine(live, "[download]  22.80MiB at  742.00KiB/s (00:00:31)", &cur, &errs)
	if got := e.TaskByID(live); got.Progress != 0 {
		t.Errorf("直播没有分母，不许从这行造百分比：%v", got.Progress)
	}

	const replay2 = "replaydl"
	e.tasks[replay2] = &Task{ID: replay2, Status: "running", Meta: model.Meta{DurationSec: 100}, StageSpans: map[string]float64{}}
	e.parseLine(replay2, "[download]  22.80MiB at  742.00KiB/s (00:00:50)", &cur, &errs)
	if got := e.TaskByID(replay2); got.Progress != 50 {
		t.Errorf("无百分比进度行在已知总时长下应算 50%%，实际 %v", got.Progress)
	}
}

// 启动分阶段计时：spawn / extract / first_byte / transfer 都写进 StageSpans，
// 且只在第一次出现时落值；界面只读 queued/open/download/merge/archive，
// 多出来的键不会影响流水线渲染。
func TestStartupTimingsRecorded(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const id = "timing"
	e.tasks[id] = &Task{ID: id, Status: "running", StageKey: "open",
		StageSpans: map[string]float64{"open_t0": nowF() - 2}}
	e.markSpawned(id)
	e.mu.Lock()
	// 模拟子进程 1.2 秒前才启动，便于断言 extract 区间。
	e.tasks[id].StageSpans["spawn_t0"] = nowF() - 1.2
	e.mu.Unlock()

	var cur, errs []string
	e.parseLine(id, "[download] Destination: C:\\tmp\\a.mp4", &cur, &errs)
	e.parseLine(id, "[download]  10.0% of 10.00MiB at 1.00MiB/s ETA 00:09", &cur, &errs)
	e.setStage(id, "merge")

	e.mu.Lock()
	sp := e.tasks[id].StageSpans
	e.mu.Unlock()
	for _, k := range []string{"spawn", "extract", "first_byte", "transfer"} {
		if _, ok := sp[k]; !ok {
			t.Errorf("缺少计时项 %q：%v", k, sp)
		}
	}
	if sp["spawn"] < 1.5 {
		t.Errorf("spawn 应约 2 秒，实际 %v", sp["spawn"])
	}
	if sp["extract"] < 1.0 {
		t.Errorf("extract 应约 1.2 秒，实际 %v", sp["extract"])
	}
}
