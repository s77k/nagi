package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"nagi/internal/config"
)

// 台账只留最后 400 条（save 的裁剪边界）。这条边界此前从没被真实数据碰到过，
// 但它一坏就是整本账丢历史——用 420 条假台账钉一次：裁得下、载得动、留下的
// 是最新那段（P6.5）。
func TestLedgerTrimsToFourHundredNewest(t *testing.T) {
	tempRoot(t)

	doc := tasksDoc{UpdatedAt: "2026-10-31 10:00:00"}
	for i := 0; i < 420; i++ {
		doc.Tasks = append(doc.Tasks, Task{
			ID:        fmt.Sprintf("t%03d", i),
			URL:       fmt.Sprintf("https://example.com/%d", i),
			Status:    "finished",
			CreatedAt: fmt.Sprintf("2026-10-31 00:%02d:%02d", i/60, i%60),
		})
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.TasksFile(), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	e := newEngine()
	if n := len(e.Snapshot()); n != 420 {
		t.Fatalf("载入应有 420 条（裁剪发生在保存侧），实际 %d", n)
	}
	e.save()

	kept := tasksDoc{}
	b, err := os.ReadFile(config.TasksFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &kept); err != nil {
		t.Fatalf("裁剪后的台账读不回来：%v", err)
	}
	if len(kept.Tasks) != 400 {
		t.Fatalf("应裁到 400 条，实际 %d", len(kept.Tasks))
	}
	// 留下的必须是最新那 400 条（t020..t419），最老的 20 条出账。
	// 内存里 420 条照常都在（进程活着不受影响），裁的只是落盘那份。
	if kept.Tasks[0].ID != "t020" || kept.Tasks[399].ID != "t419" {
		t.Fatalf("留下的不是最新段：头=%s 尾=%s", kept.Tasks[0].ID, kept.Tasks[399].ID)
	}
	if e.TaskByID("t419") == nil {
		t.Error("内存里最新的任务应该还在")
	}
	if e.TaskByID("t000") == nil {
		t.Error("内存里不该丢任务——裁剪只作用于台账文件")
	}
}
