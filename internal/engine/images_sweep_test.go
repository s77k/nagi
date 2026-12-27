package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
)

// 图片集的 output 是**目录**。开机对账只认"文件在不在"时，刚存好的图片集会被
// 当成"成品没了"删掉记录（11-03 实测：程序重启一次，素材库那张卡就没了）。
func TestSweepKeepsImageRecordWhileFolderExists(t *testing.T) {
	tempRoot(t)
	dir := filepath.Join(t.TempDir(), "图集")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{"kind": "images", "output": dir, "count": 3, "title": "图集"}
	body, _ := json.Marshal(rec)
	p := filepath.Join(config.ProvenanceDir(), "imgs1.json")
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}

	if n := dropStaleRecords().Removed; n != 0 {
		t.Fatalf("目录还在，不该删记录：删了 %d 条", n)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("记录被删掉了")
	}

	// 目录真没了才算过期。
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if n := dropStaleRecords().Removed; n != 1 {
		t.Fatalf("目录没了应删 1 条，实际 %d", n)
	}
}

// 视频记录（没有 kind）指向目录时仍是过期 —— 不能把这条口径放宽。
func TestSweepStillDropsVideoRecordPointingAtDir(t *testing.T) {
	tempRoot(t)
	dir := filepath.Join(t.TempDir(), "someone")
	os.MkdirAll(dir, 0o755)
	body, _ := json.Marshal(map[string]any{"output": dir, "title": "x"})
	p := filepath.Join(config.ProvenanceDir(), "vid1.json")
	os.WriteFile(p, body, 0o644)
	if n := dropStaleRecords().Removed; n != 1 {
		t.Fatalf("普通记录指向目录应算过期，实际删了 %d 条", n)
	}
}

// 队列里的图片集卡片同理：目录在就不算过期。
func TestStaleTaskKeepsImageFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "图集")
	os.MkdirAll(dir, 0o755)
	img := &Task{Kind: "images", Status: "finished", Dest: dir}
	if staleTask(img) == pathMissing {
		t.Error("图片集的目录还在，卡片不该被当成过期")
	}
	vid := &Task{Status: "finished", Dest: dir}
	if staleTask(vid) != pathMissing {
		t.Error("普通任务的成品是目录时应算过期")
	}
	os.RemoveAll(dir)
	if staleTask(img) != pathMissing {
		t.Error("图片集目录没了应算过期")
	}
	// 不归对账管的两态既不删也不算"暂时访问不到"：空路径、还在跑的任务。
	if staleTask(&Task{Status: "finished"}) != pathPresent {
		t.Error("空路径不该参与删除判定")
	}
	if staleTask(&Task{Status: "running", Dest: dir}) != pathPresent {
		t.Error("进行中的任务不该参与删除判定")
	}
}
