package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/engine"
)

// §5.9 日志按需推送：log 事件只发给声明了「在看日志」的那条 SSE 连接，
// 其余事件照常转发。声明的唯一入口是 POST /api/log-watch（带 hello 里的连接 id），
// 断开连接要摘掉自己的那份，别让已死的标签页一直占着「在看」。
func TestSSELogWatchGatesLogEvents(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	s := New(config.Defaults(), mapFS("const X = 1;"))

	// 闸门本体：默认关（不认识的身份一律不放行 log），非 log 事件永远放行。
	if s.ssePass(engine.Event{Kind: "log"}, "nobody") {
		t.Fatal("没声明在看日志，log 事件不该放行")
	}
	if !s.ssePass(engine.Event{Kind: "progress"}, "nobody") {
		t.Fatal("非 log 事件不该被闸门拦下")
	}

	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	readEvent := func(want string) map[string]any {
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m); err != nil {
				t.Fatalf("坏事件：%v", err)
			}
			if m["kind"] == want {
				return m
			}
		}
		t.Fatalf("SSE 流提前结束（等 %s）", want)
		return nil
	}

	hello := readEvent("hello")
	id, _ := hello["id"].(string)
	if id == "" {
		t.Fatalf("hello 必须带连接 id，实际 %v", hello)
	}
	if s.watchingLogs(id) {
		t.Fatal("刚连上就当在看，等于没有按需推送")
	}

	// 非日志事件不闸：prune 一次空列表，cleared 应当原样到达这条「没在看」的连接。
	s.Engine().PruneList()
	readEvent("cleared")

	// 声明开关：on 打开、再 on:false 收回，都按最后一声算。
	post := func(on bool) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"id": id, "on": on})
		req, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/api/log-watch", bytes.NewReader(body))
		req.Header.Set("X-nagi", "test")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("/api/log-watch 回 %d", res.StatusCode)
		}
	}
	post(true)
	if !s.watchingLogs(id) || !s.ssePass(engine.Event{Kind: "log"}, id) {
		t.Fatal("on:true 之后 log 事件该放行")
	}
	post(false)
	if s.watchingLogs(id) || s.ssePass(engine.Event{Kind: "log"}, id) {
		t.Fatal("on:false 之后闸门该重新关上")
	}

	// 缺 id 的请求是客户端的错，回 400，不动状态。
	req2, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/api/log-watch", strings.NewReader(`{"on":true}`))
	req2.Header.Set("X-nagi", "test")
	res2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	res2.Body.Close()
	if res2.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺 id 应回 400，实际 %d", res2.StatusCode)
	}

	// 写接口的规矩一样不少：没有 X-nagi 头照样 403（localWriteGuard 包住所有 POST）。
	req3, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/api/log-watch", strings.NewReader(`{"id":"x","on":true}`))
	res3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	res3.Body.Close()
	if res3.StatusCode != http.StatusForbidden {
		t.Fatalf("缺 X-nagi 头应被守卫拦成 403，实际 %d", res3.StatusCode)
	}

	// 连接断开：handler 的 defer 要把这份「在看」摘掉。
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.logMu.Lock()
		_, still := s.logWatch[id]
		s.logMu.Unlock()
		if !still {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("连接断开后没摘掉 log-watch 登记")
}
