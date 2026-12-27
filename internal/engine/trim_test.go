package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"nagi/internal/config"
)

// 台账只留最后 400 条（engine.save）。但**在跑/排队的不能裁**：一场直播的
// order 可能很老，被裁掉之后重启就没人知道盘上那个 .part 归谁写。
// 这条路径以前从没被执行过（他从没有过 400 条）。
func TestSaveKeepsActiveTasksWhenTrimming(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.mu.Lock()
	for i := 0; i < 405; i++ {
		id := fmt.Sprintf("t%03d", i)
		st := "finished"
		if i == 3 { // 老 order，落在被裁区间里
			st = "running"
		}
		if i == 2 { // 同样落在被裁区间里
			st = "queued"
		}
		e.tasks[id] = &Task{ID: id, Status: st, order: int64(i), StageSpans: map[string]float64{}}
	}
	e.mu.Unlock()

	e.save()

	raw, err := os.ReadFile(config.TasksFile())
	if err != nil {
		t.Fatalf("台账没写出来：%v", err)
	}
	var doc struct {
		Tasks []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("台账不是合法 JSON：%v", err)
	}
	if len(doc.Tasks) != 402 {
		t.Errorf("应是 400 条历史 + 2 条活跃 = 402，实际 %d", len(doc.Tasks))
	}
	got := map[string]string{}
	for _, x := range doc.Tasks {
		got[x.ID] = x.Status
	}
	if got["t003"] != "running" {
		t.Errorf("正在跑的任务 t003 被裁掉了（重启后 .part 就没人认领）")
	}
	if got["t002"] != "queued" {
		t.Errorf("排队中的任务 t002 被裁掉了")
	}
	// 最老的已收尾记录该被裁掉，不许因为"捞活跃"把它们一起带上。
	if _, ok := got["t000"]; ok {
		t.Errorf("最老的已收尾记录 t000 不该留")
	}
	// 尾部（最新）仍在。
	if got["t404"] != "finished" {
		t.Errorf("最新一条 t404 丢了")
	}
}
