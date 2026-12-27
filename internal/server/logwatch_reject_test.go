package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// log-watch 只认自己发出去的连接 id：收下陌生 id 等于留一条永不回收的表项。
func TestLogWatchRejectsUnknownConnectionID(t *testing.T) {
	s := &Server{logWatch: map[string]bool{"known": false}}
	post := func(id string) int {
		body := strings.NewReader(`{"id":"` + id + `","on":true}`)
		req := httptest.NewRequest("POST", "/api/log-watch", body)
		w := httptest.NewRecorder()
		s.handleLogWatch(w, req)
		return w.Code
	}
	if code := post("known"); code != 200 {
		t.Fatalf("认识的 id 被拒了：%d", code)
	}
	if !s.logWatch["known"] {
		t.Error("认识的 id 没被置为在看")
	}
	if code := post("stranger"); code != 404 {
		t.Errorf("陌生 id 回了 %d，应为 404", code)
	}
	if _, ok := s.logWatch["stranger"]; ok {
		t.Error("陌生 id 被写进了连接表（永不回收）")
	}
}
