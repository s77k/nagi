package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
)

// 用户 10-30 23:45：「需要刷新也跑一次」。素材库那颗「刷新」以前只重读两本账，
// 他在资源管理器里删了素材夹之后，点不开的卡片要等到重启才消失。现在它走
// POST /api/files/reconcile，跑的是开机那同一套 ReconcileRecords + SweepStale。
//
// 这条测试钉的是**接口这一层**（引擎侧的判定另有 sweep_test.go）：数字回得对、
// 守卫生效、而且三样东西一根手指都不许碰 —— 媒体文件、data/archive.txt、
// 以及"没录成"那些还要留着给人重试的卡片。
func TestRefreshReconcileDropsGhostsNotFiles(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	config.EnsureDirs()

	// 真成品 + 它自己的出处记录：对账之后必须一个字节都没变。
	item := filepath.Join(dir, "media", "纯视频", "youtube", "在的 [vid1]")
	product := filepath.Join(item, "在的.mp4")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("payload")
	if err := os.WriteFile(product, body, 0o644); err != nil {
		t.Fatal(err)
	}
	writeRec(t, "keep", "vid1", product, "在的")

	// 幽灵记录：成品已经被删了（他 23:22 删那两条就是这个形状）。
	missing := filepath.Join(dir, "media", "纯视频", "youtube", "没了 [vid2]", "没了.mp4")
	writeRec(t, "gone1", "vid2", missing, "没了")

	// 第三本账：yt-dlp 的下载台账。删了它，同一条链接在"文件还在别处"时会被重下一遍。
	archive := config.ArchiveFile()
	if err := os.MkdirAll(filepath.Dir(archive), 0o755); err != nil {
		t.Fatal(err)
	}
	archBody := []byte("youtube vid1\nyoutube vid2\n")
	if err := os.WriteFile(archive, archBody, 0o644); err != nil {
		t.Fatal(err)
	}

	// 队列三条：成品在的、成品没了的、根本没录成的（后者留着才谈得上重试）。
	seed := map[string]any{"tasks": []map[string]any{
		{"id": "keep", "status": "finished", "dest": product, "bytes_done": len(body),
			"created_at": "2026-10-30 20:00:00", "meta": map[string]any{"external_id": "vid1", "title": "在的"}},
		{"id": "gone", "status": "finished", "dest": missing,
			"created_at": "2026-10-30 21:00:00", "meta": map[string]any{"external_id": "vid2", "title": "没了"}},
		{"id": "failed", "status": "error", "dest": missing,
			"created_at": "2026-10-30 22:00:00", "meta": map[string]any{"external_id": "vid3", "title": "没录成"}},
	}}
	raw, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.TasksFile(), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	s := New(config.Defaults(), mapFS("const X = 1;"))
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	post := func(guarded bool) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest("POST", ts.URL+"/api/files/reconcile", nil)
		if err != nil {
			t.Fatal(err)
		}
		if guarded {
			req.Header.Set("X-nagi", "test")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		out := map[string]any{}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &out)
		}
		return res.StatusCode, out
	}

	code, d := post(true)
	if code != http.StatusOK {
		t.Fatalf("对账接口回 %d：%v", code, d)
	}
	// 四个数字都要回：前端的 toast 靠它们写清到底动了几条，少一个就只能含糊其辞。
	for _, k := range []string{"added", "repaired", "records", "tasks"} {
		if _, ok := d[k]; !ok {
			t.Errorf("回包里没有 %s，前端就报不出数：%v", k, d)
		}
	}
	if d["records"] != float64(1) || d["tasks"] != float64(1) {
		t.Fatalf("该清掉素材库 1 条 + 队列 1 条，实得 %v", d)
	}
	// 这份台账是干净的（成品在的记录已存在、大小也对），不该顺手补登记或改路径。
	if d["added"] != float64(0) || d["repaired"] != float64(0) {
		t.Errorf("干净的台账不该有补登记/改正，实得 added=%v repaired=%v", d["added"], d["repaired"])
	}

	// 幽灵记录没了，真记录还在。
	if _, err := os.Stat(filepath.Join(config.ProvenanceDir(), "gone1.json")); !os.IsNotExist(err) {
		t.Error("成品已经不在盘上，那条出处记录还留着")
	}
	if _, err := os.Stat(filepath.Join(config.ProvenanceDir(), "keep.json")); err != nil {
		t.Errorf("成品还在，它的记录被误删了：%v", err)
	}

	// 三样不许碰的东西。
	got, err := os.ReadFile(product)
	if err != nil || !bytes.Equal(got, body) {
		t.Errorf("媒体文件被动了（err=%v，%d 字节）—— 对账只许删记录", err, len(got))
	}
	if got, err := os.ReadFile(archive); err != nil || !bytes.Equal(got, archBody) {
		t.Errorf("data/archive.txt 被动了（err=%v）—— 那是第三本账，对账不碰", err)
	}
	if got := s.Engine().TaskByID("failed"); got == nil {
		t.Error("没录成的那条卡片被删了 —— 它留着才谈得上重试")
	} else if got.Status != "error" {
		t.Errorf("没录成的那条状态被改了：%s", got.Status)
	}
	if s.Engine().TaskByID("gone") != nil {
		t.Error("成品已经没了，队列卡片还留着")
	}
	if s.Engine().TaskByID("keep") == nil {
		t.Error("成品还在，队列卡片被误删了")
	}

	// 幂等：再点一次不该又报删了东西（否则 toast 每次都吓人一跳）。
	if _, d2 := post(true); d2["records"] != float64(0) || d2["tasks"] != float64(0) {
		t.Errorf("第二次对账该什么都不删，实得 %v", d2)
	}

	// 写接口的规矩一样不少：localWriteGuard 包住所有 POST，缺头就是 403。
	if code, _ := post(false); code != http.StatusForbidden {
		t.Fatalf("缺 X-nagi 头该被守卫拦成 403，实际 %d", code)
	}
}

func writeRec(t *testing.T, id, extID, output, title string) {
	t.Helper()
	rec := map[string]any{
		"task_id": id, "external_id": extID, "title": title,
		"recorded_at": "2026-10-30 20:00:00",
		"output":      config.StorePath(output),
		"platform":    "Youtube", "via": "yt-dlp", "tool": "yt-dlp",
	}
	raw, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.ProvenanceDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.ProvenanceDir(), id+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}
