package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"nagi/internal/engine"
)

// ---------- SSE ----------

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "不支持流式响应", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := s.eng.Subscribe()
	defer s.eng.Unsubscribe(ch)

	// 连接身份：/api/log-watch 的 POST 走的是另一条 TCP 连接，靠 hello 里这个 id
	// 认领"哪个标签页开着日志面板"。断线重连会换新 id，前端在 hello 后重新认领。
	connID, err := newSSEID()
	if err != nil {
		connID = fmt.Sprintf("c%d", time.Now().UnixNano())
	}
	s.logMu.Lock()
	s.logWatch[connID] = false
	s.logMu.Unlock()
	defer func() {
		s.logMu.Lock()
		delete(s.logWatch, connID)
		s.logMu.Unlock()
	}()

	hello, _ := json.Marshal(map[string]any{
		"kind": "hello", "at": float64(time.Now().UnixNano()) / 1e9, "id": connID,
	})
	if _, err := fmt.Fprintf(w, "data: %s\n\n", hello); err != nil {
		return
	}
	flusher.Flush()

	keep := time.NewTicker(15 * time.Second)
	defer keep.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-ch:
			// 日志只在有人展开面板时才推（§5.9）：没开的标签页不吃这 ~8 KB/s，
			// 展开后前端会拉一次 /api/tasks 补齐错过的尾巴。
			if !s.ssePass(ev, connID) {
				continue
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
				return
			}
			flusher.Flush()
		case <-keep.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func newSSEID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (s *Server) watchingLogs(connID string) bool {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	return s.logWatch[connID]
}

// ssePass 是 SSE 转发的闸门：log 事件只放行给声明了"在看日志"的连接，其余照过。
func (s *Server) ssePass(ev engine.Event, connID string) bool {
	return ev.Kind != "log" || s.watchingLogs(connID)
}

// handleLogWatch 是日志按需推送的客户端信号（§5.9）：日志面板展开时
// {id, on:true}，收起时 on:false。REST 那一路 /api/tasks 始终带完整日志。
func (s *Server) handleLogWatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
		On bool   `json:"on"`
	}
	// 与其它写接口同款限长：这条体积极小，限它只是保持纪律一致。
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" {
		writeErr(w, http.StatusBadRequest, "缺少连接 id")
		return
	}
	s.logMu.Lock()
	if _, ok := s.logWatch[body.ID]; !ok {
		// 不认识这个 id：连接已经断了，或者根本不是我们发出去的。收下来就等于
		// 在表里留一条永远没人删的项（连接自己那条断线时会删，别人塞的不会）。
		s.logMu.Unlock()
		writeErr(w, http.StatusNotFound, "这个连接已经不在了")
		return
	}
	s.logWatch[body.ID] = body.On
	s.logMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
