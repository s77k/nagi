package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 点播防撞（#55 的 VOD 半边）落到 HTTP 口上的表现：单条入队回 409 与同款文案，
// 批量口进 rejected 列表。判定本身（含 finished 不拦、query 不许剥）在 engine
// 包的 TestVodConflictCatchesDoublePaste 钉着，这里只钉两件事：码与话。

// 单条口：直调 handleAddTask（library_test.go 的 recorder 先例）。撞上的任务
// 用 Engine().Add 纯入队造出来 —— 不 Start 就没有 worker，不会起子进程。
func TestAddTaskVodConflictReturns409(t *testing.T) {
	s, _ := contractServer(t)
	const vod = "https://www.youtube.com/watch?v=conflict409"
	s.Engine().Add(vod, "balanced", "", false, false, nil)

	w := httptest.NewRecorder()
	body := `{"url":"` + vod + `","preset":"balanced"}`
	s.handleAddTask(w, httptest.NewRequest("POST", "/api/tasks", strings.NewReader(body)))
	if w.Code != http.StatusConflict {
		t.Fatalf("重复入队同一条点播应回 409，实际 %d：%s", w.Code, w.Body.String())
	}
	var d struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatalf("错误包体不是 JSON：%s", w.Body.String())
	}
	if !strings.Contains(d.Detail, "这条已经在下载/排队中（任务") || !strings.Contains(d.Detail, "别让两个下载器抢同一个文件") {
		t.Errorf("文案不对：%q", d.Detail)
	}
}

// 批量口与 /api/parse、/api/tasks 单条口同一序幕：页面壳地址先折成规范形态，
// 否则抖音 modal_id 这类链接批量入队后 yt-dlp 不认（Unsupported URL）。
func TestBatchCanonicalizesDouyinModalURL(t *testing.T) {
	_, ts := contractServer(t)
	body := `{"urls":["https://www.douyin.com/user/self?from_tab_name=main&modal_id=7700104667904199936&showTab=post"]}`
	code, out, _ := call(t, ts, "POST", "/api/tasks/batch", body, map[string]string{"X-nagi": "test"})
	if code != http.StatusOK {
		t.Fatalf("批量口应为 200，实际 %d", code)
	}
	tasks, _ := out["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("应入队 1 条，实际 %v（rejected=%v）", tasks, out["rejected"])
	}
	first, _ := tasks[0].(map[string]any)
	if got, _ := first["url"].(string); got != "https://www.douyin.com/video/7700104667904199936" {
		t.Fatalf("批量入队应折成规范形态，实际 %q", got)
	}
}

// 批量口：撞上的进 rejected，没撞的照常入队。走完整 Handler 链，守卫头带上。
func TestBatchVodConflictRejectsDuplicateURL(t *testing.T) {
	s, ts := contractServer(t)
	const vod = "https://www.youtube.com/watch?v=conflict409"
	queued := s.Engine().Add(vod, "balanced", "", false, false, nil)

	body := `{"urls":["` + vod + `/","https://www.youtube.com/watch?v=fresh00000001"]}`
	code, out, _ := call(t, ts, "POST", "/api/tasks/batch", body, map[string]string{"X-nagi": "test"})
	if code != http.StatusOK {
		t.Fatalf("批量口应为 200（撞的进 rejected 不报错），实际 %d", code)
	}
	rejected, _ := out["rejected"].([]any)
	if len(rejected) != 1 {
		t.Fatalf("该拒掉 1 条，实际 %v", rejected)
	}
	rj, _ := rejected[0].(string)
	if !strings.Contains(rj, vod+"/") || !strings.Contains(rj, "这条已经在下载/排队中（任务 "+queued.ID+"）") {
		t.Errorf("rejected 文案不对：%q", rj)
	}
	tasks, _ := out["tasks"].([]any)
	if len(tasks) != 1 {
		t.Fatalf("没撞的那条该照常入队，实际 %v", tasks)
	}
}
