package engine

import (
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 搬家那轮只改写了出处记录，队列里的 dest 还指着搬家前的平铺路径 ——
// 卡片上的「打开所在文件夹」于是打开一个不存在的文件（10-30 用户报的）。
// 多格式下载结束后，任务里的 BytesDone 还是最后一条轨（音频）的大小；
// 收尾态任务必须按盘上成品改正，否则卡片写 34.7 MB 而文件是 396 MB。
func TestRepairSizesUsesFinishedFile(t *testing.T) {
	dir := tempRoot(t)
	real := filepath.Join(dir, "media", "纯视频", "niconico", "节目 [so1]", "节目.mp4")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, make([]byte, 456), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newEngine()
	e.tasks["done"] = &Task{ID: "done", Status: "finished", Dest: real, BytesDone: 7}
	e.tasks["live"] = &Task{ID: "live", Status: "running", Dest: real, BytesDone: 7}
	e.tasks["missing"] = &Task{ID: "missing", Status: "finished", Dest: filepath.Join(dir, "nope.mp4"), BytesDone: 7}

	if n := e.repairSizes(); n != 1 {
		t.Fatalf("应修 1 条，实际 %d", n)
	}
	if e.tasks["done"].BytesDone != 456 {
		t.Fatalf("收尾任务没按文件大小改正：%d", e.tasks["done"].BytesDone)
	}
	if e.tasks["live"].BytesDone != 7 {
		t.Fatal("进行中的任务不该被改")
	}
	if n := e.repairSizes(); n != 0 {
		t.Fatalf("第二次又修了 %d 条，不幂等", n)
	}
}

func TestRepairDestsFillsFromProvenance(t *testing.T) {
	dir := tempRoot(t)
	real := filepath.Join(dir, "media", "纯视频", "youtube", "节目 [abc]", "节目.mp4")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.ProvenanceDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := `{"external_id":"abc","output":"media\\纯视频\\youtube\\节目 [abc]\\节目.mp4","recorded_at":"2026-10-30 01:00:00"}`
	if err := os.WriteFile(filepath.Join(config.ProvenanceDir(), "abc.json"), []byte(rec), 0o644); err != nil {
		t.Fatal(err)
	}

	e := newEngine()
	old := `D:\OldName\nagi\media\节目 [abc].mp4`
	e.tasks["done"] = &Task{ID: "done", Status: "finished", Dest: old, Meta: model.Meta{ExternalID: "abc"}}
	e.tasks["live"] = &Task{ID: "live", Status: "running", Dest: old, Meta: model.Meta{ExternalID: "abc"}}
	e.tasks["other"] = &Task{ID: "other", Status: "finished", Dest: old, Meta: model.Meta{ExternalID: "nope"}}

	if n := e.repairDests(); n != 1 {
		t.Fatalf("应修 1 条，实际 %d", n)
	}
	if e.tasks["done"].Dest != real {
		t.Errorf("队列路径没修好\n 想 %q\n 得 %q", real, e.tasks["done"].Dest)
	}
	if e.tasks["live"].Dest != old {
		t.Errorf("进行中的任务被动了：%q", e.tasks["live"].Dest)
	}
	if e.tasks["other"].Dest != old {
		t.Error("出处记录里没有这条，却被改了")
	}
	if n := e.repairDests(); n != 0 {
		t.Errorf("第二次又修了 %d 条，不幂等", n)
	}
}

// 修 dest 时自己也遍历了一遍 data/provenance/*.json；换成公共迭代器后，
// 「坏记录跳过 / 同一 ID 只取 recorded_at 最新且 os.Stat 命中 / 旧记录不回灌」
// 这几条口径都得原样留着，否则搬过家的卡片会指到一段更老的录像上去。
func TestRepairDestsIteratorKeepsRecordPolicy(t *testing.T) {
	dir := tempRoot(t)
	relOld := "media/纯视频/youtube/节目 [dup]/节目-p1.mp4"
	relNew := "media/纯视频/youtube/节目 [dup]/节目-p2.mp4"
	old := filepath.Join(dir, filepath.FromSlash(relOld))
	want := filepath.Join(dir, filepath.FromSlash(relNew))
	for _, p := range []string{old, want} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pdir := config.ProvenanceDir()
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 文件名升序即迭代顺序：坏文件、null、非 .json、时间戳类型不对，全都得跳过；
	// 同一 external_id 的 p1/p2 取 recorded_at 更晚的 p2；最后一条虽更新但盘上
	// 没有文件，stat 不命中不许把 idx 顶掉。
	records := map[string]string{
		"00-broken.json":  `{ not json`,
		"01-null.json":    `null`,
		"02-badtime.json": `{"external_id":"dup","output":"` + relOld + `","recorded_at":123}`,
		"03-old.json":     `{"external_id":"dup","output":"` + relOld + `","recorded_at":"2026-10-30 01:00:00"}`,
		"04-new.json":     `{"external_id":"dup","output":"` + relNew + `","recorded_at":"2026-10-30 02:00:00"}`,
		"05-gone.json":    `{"external_id":"dup","output":"media/nope.mp4","recorded_at":"2026-10-30 03:00:00"}`,
		"06-ignored.txt":  `{"external_id":"dup","output":"` + relOld + `"}`,
	}
	for name, body := range records {
		if err := os.WriteFile(filepath.Join(pdir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(pdir, "07-subdir.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "07-subdir.json", "in.json"),
		[]byte(`{"external_id":"dup","output":"`+relOld+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	e := newEngine()
	stale := `D:\OldName\nagi\media\节目 [dup].mp4`
	e.tasks["done"] = &Task{ID: "done", Status: "finished", Dest: stale, Meta: model.Meta{ExternalID: "dup"}}
	if n := e.repairDests(); n != 1 {
		t.Fatalf("应修 1 条，实际 %d", n)
	}
	if e.tasks["done"].Dest != want {
		t.Errorf("没按最新那条能用记录改\n 想 %q\n 得 %q", want, e.tasks["done"].Dest)
	}
	if n := e.repairDests(); n != 0 {
		t.Errorf("第二次又修了 %d 条，不幂等", n)
	}
}

// SweepStale 先修 Dest 再修字节数：Dest 刚按出处改正的任务，当轮就要按新路径
// 把 BytesDone 改正，不能拖到下一轮，也不会因此被当成「成品没了」删掉卡片。
func TestSweepStaleRepairsDestAndSizeInOnePass(t *testing.T) {
	dir := tempRoot(t)
	real := filepath.Join(dir, "media", "纯视频", "youtube", "节目 [one]", "节目.mp4")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, make([]byte, 456), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.ProvenanceDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := `{"external_id":"one","output":"media\\纯视频\\youtube\\节目 [one]\\节目.mp4","recorded_at":"2026-10-30 01:00:00"}`
	if err := os.WriteFile(config.ProvenanceFile("one"), []byte(rec), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newEngine()
	old := `D:\OldName\nagi\media\节目 [one].mp4`
	e.tasks["done"] = &Task{ID: "done", Status: "finished", Dest: old, BytesDone: 7, Meta: model.Meta{ExternalID: "one"}}
	e.SweepStale()
	got := e.tasks["done"]
	if got == nil || got.Dest != real || got.BytesDone != 456 {
		t.Fatalf("Dest 与字节数该在同一轮修好：%+v", got)
	}
}
