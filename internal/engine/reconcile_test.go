package engine

import (
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
	"nagi/internal/naming"
)

// 口径①：下载收尾时就该把素材库那条记录写上 —— 不等任何"刷新"。
// 这里验的是最刁的那一支：台账命中（skipped）、stdout 没报回路径，但盘上有成品。
func TestReconcileRegistersFinishedProduct(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	id := "auto777"
	item := filepath.Join(outDir, "纯视频", "youtube", "节目"+naming.Marker(id))
	product := filepath.Join(item, "节目.mp4")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(product, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(func() config.Settings { return s })
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", Site: "youtube", Status: "error", // missing_output 那种收尾
		StageSpans: map[string]float64{},
		URL:        "https://www.youtube.com/watch?v=" + id,
		Meta:       model.Meta{ExternalID: id, Title: "节目"}}
	e.mu.Unlock()

	added, scanned := e.ReconcileRecords()
	if scanned != 1 {
		t.Errorf("扫过数不对：%d", scanned)
	}
	if len(added) != 1 || added[0] != "节目" {
		t.Fatalf("该补登记那一条，实得 %v", added)
	}
	// 再来一次不该补出第二条（反复开机/反复对账都要幂等）。
	if added, _ := e.ReconcileRecords(); len(added) != 0 {
		t.Errorf("第二次又补了 %v —— 不幂等", added)
	}
}

// 排队/进行中的任务不能算：那个文件可能正在被写。
func TestReconcileSkipsInFlightTasks(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, _ := config.OutputDir(s)
	item := filepath.Join(outDir, "纯视频", "youtube", "在跑"+naming.Marker("busy9"))
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item, "在跑.mp4.part"), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := New(func() config.Settings { return s })
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", Status: "running", Meta: model.Meta{ExternalID: "busy9"}}
	e.mu.Unlock()
	if added, _ := e.ReconcileRecords(); len(added) != 0 {
		t.Errorf("进行中的任务被登记了：%v", added)
	}
}
