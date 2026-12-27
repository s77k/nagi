package server

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nagi/internal/config"
)

// 口径③：队列和素材库是两本账 —— 队列里的条目被清掉了，只要文件还在，
// 素材库那条记录就该还在（记录存在 data/provenance，队列只管 tasks.json）。
func TestLibrarySurvivesQueueClearing(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	item := filepath.Join(dir, "media", "纯视频", "youtube", "节目 [vid1]")
	product := filepath.Join(item, "节目.mp4")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(product, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	boom := time.Now().Add(-time.Hour)
	if err := os.Chtimes(product, boom, boom); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{
		"task_id": "gone1", "recorded_at": "2026-10-30 00:00:00",
		"output": config.StorePath(product), "bytes": int64(7), "title": "节目",
		"platform": "Youtube", "external_id": "vid1", "via": "yt-dlp", "tool": "yt-dlp",
	}
	raw, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.ProvenanceDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.ProvenanceDir(), "gone1.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	s := New(config.Defaults(), mapFS("const X = 1;"))

	list := func() (int, bool) {
		w := httptest.NewRecorder()
		s.handleFiles(w, httptest.NewRequest("GET", "/api/files", nil))
		body, _ := io.ReadAll(w.Result().Body)
		var d struct {
			Total   int              `json:"total"`
			Records []map[string]any `json:"records"`
		}
		if err := json.Unmarshal(body, &d); err != nil {
			t.Fatalf("列表回的东西不是 JSON：%s", string(body)[:120])
		}
		exists := len(d.Records) > 0 && d.Records[0]["exists"] == true
		return d.Total, exists
	}

	// 队列里一条任务都没有，记录照样在、照样算"在盘上"。
	if n, ok := list(); n != 1 || !ok {
		t.Fatalf("队列空时素材库该仍有这 1 条且在盘上，实得 total=%d exists=%v", n, ok)
	}
	// 清队列（prune / 清空 / 单条移除）都不许碰记录。
	s.Engine().PruneList()
	s.Engine().ClearList()
	if n, ok := list(); n != 1 || !ok {
		t.Errorf("清完队列后记录不见了：total=%d exists=%v", n, ok)
	}
	if _, err := os.Stat(filepath.Join(config.ProvenanceDir(), "gone1.json")); err != nil {
		t.Errorf("出处记录被队列操作删掉了：%v", err)
	}
}
