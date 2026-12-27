package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 出处记录是整个素材库唯一的凭据。它以前存绝对路径，于是"把文件夹改名搬到别处"
// 这一步会让所有记录指向一个不存在的老位置 —— 文件明明跟着文件夹一起搬走了。
// 现在存的是相对项目根的路径，读的人（server.handleFiles）按当前根拼回去。
func TestProvenanceStoresPathRelativeToRoot(t *testing.T) {
	root := tempRoot(t)
	s := config.Defaults()
	e := New(func() config.Settings { return s })

	media := mustOutDir(t, s)
	item := filepath.Join(media, "纯视频", "youtube", "节目 [abc]")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(item, "节目.mp4")
	if err := os.WriteFile(dest, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}

	e.mu.Lock()
	e.tasks["p1"] = &Task{ID: "p1", Status: "finished", Dest: dest,
		Meta: model.Meta{ExternalID: "abc", Title: "节目", Platform: "youtube"}}
	e.mu.Unlock()
	e.provenance("p1", dest)

	raw, err := os.ReadFile(filepath.Join(config.ProvenanceDir(), "p1.json"))
	if err != nil {
		t.Fatalf("记录没写出来：%v", err)
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	stored, _ := rec["output"].(string)
	if stored == "" {
		t.Fatal("output 是空的")
	}
	if filepath.IsAbs(stored) {
		t.Errorf("项目内的成品该存相对路径，实际存了 %q", stored)
	}
	wantRel := filepath.Join("media", "纯视频", "youtube", "节目 [abc]", "节目.mp4")
	if filepath.Clean(stored) != wantRel {
		t.Errorf("相对形式不对：期望 %q，实际 %q", wantRel, stored)
	}
	// 读的人拿到的必须是真能打开的那个文件
	if got := config.ProductPath(stored); got != filepath.Clean(dest) {
		t.Errorf("按当前根拼回去后不是那个文件：%q ≠ %q", got, filepath.Clean(dest))
	}
	if size, ok := rec["bytes"].(float64); !ok || int64(size) != 10 {
		t.Errorf("bytes 该是实测的 10，实际 %v", rec["bytes"])
	}

	// 输出目录被用户设到项目外时，那条路径本来就不归这个文件夹管：存绝对才对，
	// 相对化它等于编一个不存在的位置。
	outside := filepath.Join(filepath.Dir(root), "D-素材", "x.mp4")
	if err := os.MkdirAll(filepath.Dir(outside), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(outside)) })
	e.mu.Lock()
	e.tasks["p2"] = &Task{ID: "p2", Status: "finished", Dest: outside,
		Meta: model.Meta{ExternalID: "x2", Title: "外"}}
	e.mu.Unlock()
	e.provenance("p2", outside)
	raw2, err := os.ReadFile(filepath.Join(config.ProvenanceDir(), "p2.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rec2 map[string]any
	if json.Unmarshal(raw2, &rec2) != nil {
		t.Fatal(rec2)
	}
	if got, _ := rec2["output"].(string); !filepath.IsAbs(got) {
		t.Errorf("项目外的成品该存绝对路径，实际 %q", got)
	}
	// 读回来不能被拼到根下面去
	if got := config.ProductPath(rec2["output"].(string)); got != filepath.Clean(outside) {
		t.Errorf("项目外的路径读回来变了：%q", got)
	}
}
