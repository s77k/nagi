package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 用户手动删掉素材夹（或整条目进回收站）以后，队列卡片和素材库记录都还留着，
// 点上去全是打不开的幽灵（10-30 那次 lv351695531 就是这个形状）。
// 开机对账要把这两本账里"成品已经不在盘上"的记录扔掉 —— 只扔记录，不碰文件。
func TestSweepDropsQueueCardsWithoutProduct(t *testing.T) {
	dir := tempRoot(t)
	real := filepath.Join(dir, "media", "纯视频", "niconico", "节目 [so1]", "节目.mp4")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir, "media", "纯视频", "niconico", "没了 [so2]", "没了.mp4")

	e := newEngine()
	e.mu.Lock()
	e.tasks["keep"] = &Task{ID: "keep", Status: "finished", Dest: real, Meta: model.Meta{Title: "在的"}}
	e.tasks["gone"] = &Task{ID: "gone", Status: "finished", Dest: gone, Meta: model.Meta{Title: "没了"}}
	e.tasks["held"] = &Task{ID: "held", Status: "need_attention", Dest: gone, Meta: model.Meta{Title: "断流保存的"}}
	e.tasks["failed"] = &Task{ID: "failed", Status: "error", Dest: gone, Meta: model.Meta{Title: "没录成"}}
	e.tasks["live"] = &Task{ID: "live", Status: "running", Dest: gone, Meta: model.Meta{Title: "正在录"}}
	e.mu.Unlock()

	res := e.dropStaleTasks()
	if res.Removed != 2 {
		t.Fatalf("该删 2 条（finished + need_attention 各一条丢了成品），实际 %d：%v", res.Removed, res.Titles)
	}
	e.mu.Lock()
	for _, id := range []string{"keep", "failed", "live"} {
		if e.tasks[id] == nil {
			t.Errorf("%s 不该被删", id)
		}
	}
	for _, id := range []string{"gone", "held"} {
		if e.tasks[id] != nil {
			t.Errorf("%s 的成品已经没了，卡片还留着", id)
		}
	}
	e.mu.Unlock()

	if n := e.dropStaleTasks().Removed; n != 0 {
		t.Fatalf("第二次又删了 %d 条，不幂等", n)
	}

	// 删完必须落到 tasks.json：重启后不该又长出这两条幽灵。
	e3 := newEngine()
	e3.mu.Lock()
	defer e3.mu.Unlock()
	for _, id := range []string{"gone", "held"} {
		if e3.tasks[id] != nil {
			t.Fatalf("%s 重启后又回来了 —— 删除没持久化", id)
		}
	}
	if e3.tasks["keep"] == nil || e3.tasks["failed"] == nil {
		t.Fatal("该留的被删了")
	}
}

func TestSweepDropsProvenanceRecordsWithoutProduct(t *testing.T) {
	dir := tempRoot(t)
	if err := os.MkdirAll(config.ProvenanceDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	product := filepath.Join(dir, "media", "纯视频", "youtube", "节目 [abc]", "节目.mp4")
	if err := os.MkdirAll(filepath.Dir(product), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(product, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	write := func(id, out string) {
		raw, _ := json.Marshal(map[string]any{"external_id": id, "output": config.StorePath(out), "title": id})
		if err := os.WriteFile(filepath.Join(config.ProvenanceDir(), id+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("abc", product)
	write("zzz", filepath.Join(dir, "media", "纯视频", "youtube", "没了 [zzz]", "没了.mp4"))
	// 解不开的记录不动：半个文件不等于素材被扔了。
	if err := os.WriteFile(filepath.Join(config.ProvenanceDir(), "bad.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := dropStaleRecords()
	if res.Removed != 1 || len(res.Titles) != 1 || res.Titles[0] != "zzz" {
		t.Fatalf("该删 1 条（zzz），实际 %d：%v", res.Removed, res.Titles)
	}
	if _, err := os.Stat(filepath.Join(config.ProvenanceDir(), "zzz.json")); err == nil {
		t.Fatal("没了成品的出处记录还留在盘上")
	}
	for _, keep := range []string{"abc.json", "bad.json"} {
		if _, err := os.Stat(filepath.Join(config.ProvenanceDir(), keep)); err != nil {
			t.Errorf("%s 不该被删：%v", keep, err)
		}
	}
	if n := dropStaleRecords().Removed; n != 0 {
		t.Fatalf("第二次又删了 %d 条，不幂等", n)
	}
	// 素材库读的是这个目录，记录删了库里就不该再显示。
	if _, err := os.Stat(filepath.Join(config.ProvenanceDir(), "zzz.json")); err == nil {
		t.Fatal("库列表还会读到这条记录")
	}
}
