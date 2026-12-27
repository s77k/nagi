// Package server exposes the local HTTP API and the embedded UI. It only ever
// listens on 127.0.0.1: this is a single-user desktop tool, not a web service.
package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/engine"
	"nagi/internal/envcheck"
)

// Server keeps the mutable state the UI shares.
type Server struct {
	mu       sync.RWMutex
	settings config.Settings
	eng      *engine.Engine
	web      fs.FS

	// settingsWriteMu 只护 handleSettings 的「读 cur → Save → 换内存」那一段，
	// 与 s.mu（护 settings 的读写本身）分开：搬运文件和回滚都在它外面，
	// §7.14「先落设置再动盘」的顺序边界不能卷进临界区。
	settingsWriteMu sync.Mutex

	// 前端资源的内容指纹（见 assets.go）：按实例算，测试里换一份 FS 就是换一个版本。
	avOnce sync.Once
	av     string

	// 日志按需推送：SSE 连接 id → 那个标签页有没有展开日志面板（§5.9）。
	// 没人看日志就不推 log 事件（实测 ~8 KB/s），REST /api/tasks 的日志不受影响。
	logMu    sync.Mutex
	logWatch map[string]bool

	// 解析单飞闸：同一条链接的重叠请求只跑一次 yt-dlp（12-11 全修）。前端
	// 的 parse() 已有单飞闸，但扩展 / 多窗口 / 双击仍能同时打进来；一次解析
	// 最长 240 秒，重叠就是往同一出口叠请求，正是撞上 429 时最不该发生的事。
	// ⚠ 只在**重叠期间**生效，不做时间冷却：用户明确否掉过会拦住他重试的
	// 冷却 / 计时器（见 errorsx 的 HTTP Error 412 注释）。
	parseMu       sync.Mutex
	parseInFlight map[string]bool

	// 正监听的那个 socket。记住它是为了**进程重启**时能把它关掉：新进程要
	// bind 同一个端口，旧的监听不关，新进程就起不来（11-01 加的自动重启）。
	ln net.Listener

	// 预热（Warmup）的两个信号，handleEnv 靠它决定要不要等：
	// started = 有人在跑，done = 跑完了。
	// ⚠ 没启动时**绝不能傻等**：测试里就没人调 Warmup，等下去会把每个 env
	// 请求白白拖成 5 秒。
	warmupOnce    sync.Once
	warmupStarted chan struct{}
	warmupDone    chan struct{}
}

// New builds the server around an embedded web directory.
func New(settings config.Settings, web fs.FS) *Server {
	s := &Server{
		settings:      settings,
		web:           web,
		logWatch:      map[string]bool{},
		parseInFlight: map[string]bool{},
		warmupStarted: make(chan struct{}),
		warmupDone:    make(chan struct{}),
	}
	s.eng = engine.New(s.Settings)
	// 弃扫的预览夹以前只有"再做一次扫描"才会被回收，用户走开一次就永远留在盘上。
	// 现在两个入口各收一轮：这里是开服务时，另一个在 /api/images 开扫前（images.go）
	// —— 两个都只认超过一天没动的夹子，正在进行的扫描 mtime 是新的，不会被误删。
	if n := dropStaleScanCaches(); n > 0 {
		log.Printf("图片通道：回收 %d 个弃扫的预览夹", n)
	}
	// 预热空间快照：自检整张表有 25 秒缓存，不预热的话开机后第一次看「空间余量」
	// 会显示"统计中"，要等下一轮才有数。
	envcheck.SpaceSnapshot(settings, true)
	return s
}

// Engine exposes the queue (used by tests and the launcher).
func (s *Server) Engine() *engine.Engine { return s.eng }

// Settings is the race-free getter the engine reads on every task.
func (s *Server) Settings() config.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

func (s *Server) setSettings(v config.Settings) {
	s.mu.Lock()
	s.settings = v
	s.mu.Unlock()
}

// Handler wires every route.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(s.web)))

	mux.HandleFunc("GET /api/env", s.handleEnv)
	mux.HandleFunc("POST /api/settings", s.handleSettings)
	mux.HandleFunc("GET /api/settings/dir-preview", s.handleDirPreview)
	mux.HandleFunc("POST /api/parse", s.handleParse)
	mux.HandleFunc("POST /api/tasks", s.handleAddTask)
	mux.HandleFunc("OPTIONS /api/tasks", s.handleCookieImportPreflight)
	mux.HandleFunc("OPTIONS /api/parse", s.handleCookieImportPreflight)
	mux.HandleFunc("OPTIONS /api/handoff", s.handleCookieImportPreflight)
	mux.HandleFunc("POST /api/tasks/batch", s.handleAddBatch)
	mux.HandleFunc("GET /api/tasks", s.handleTasks)
	mux.HandleFunc("DELETE /api/tasks/{id}", s.handleCancel)
	mux.HandleFunc("POST /api/tasks/{id}/cancel-clean", s.handleCancelClean)
	mux.HandleFunc("POST /api/tasks/{id}/finish", s.handleFinishTask)
	mux.HandleFunc("POST /api/tasks/{id}/retry", s.handleRetry)
	mux.HandleFunc("POST /api/tasks/{id}/again", s.handleRecordAgain)
	mux.HandleFunc("POST /api/tasks/{id}/continue", s.handleLiveContinue)
	mux.HandleFunc("POST /api/tasks/{id}/remove", s.handleRemoveTask)
	mux.HandleFunc("POST /api/images/scan", s.handleImageScan)
	mux.HandleFunc("POST /api/rescue/forget", s.handleForgetRescue)
	mux.HandleFunc("GET /api/updates", s.handleUpdates)
	mux.HandleFunc("POST /api/updates/check", s.handleUpdatesCheck)
	mux.HandleFunc("POST /api/updates/apply", s.handleUpdatesApply)
	mux.HandleFunc("GET /api/images/thumb", s.handleImageThumb)
	mux.HandleFunc("POST /api/images/download", s.handleImageDownload)
	mux.HandleFunc("POST /api/images/cancel", s.handleImageCancel)
	mux.HandleFunc("POST /api/tasks/pause", s.handlePause)
	mux.HandleFunc("POST /api/tasks/resume", s.handleResume)
	mux.HandleFunc("POST /api/tasks/reorder", s.handleReorder)
	mux.HandleFunc("POST /api/tasks/prune", s.handlePrune)
	mux.HandleFunc("POST /api/tasks/clear", s.handleClear)
	mux.HandleFunc("GET /api/files", s.handleFiles)
	mux.HandleFunc("POST /api/files/clear", s.handleFilesClear)
	mux.HandleFunc("POST /api/files/reconcile", s.handleFilesReconcile)
	mux.HandleFunc("DELETE /api/files/{id}", s.handleFileDelete)
	mux.HandleFunc("POST /api/open-folder", s.handleOpenFolder)
	mux.HandleFunc("GET /api/cleanup/scan", s.handleCleanupScan)
	mux.HandleFunc("POST /api/cleanup/temp", s.handleCleanupTemp)
	mux.HandleFunc("POST /api/cleanup/browser-cache", s.handleBrowserCache)
	mux.HandleFunc("GET /api/cleanup/browsers", s.handleBrowserList)
	mux.HandleFunc("POST /api/cleanup/browsers", s.handleBrowserKill)
	mux.HandleFunc("POST /api/cookies/import", s.handleCookieImport)
	mux.HandleFunc("OPTIONS /api/cookies/import", s.handleCookieImportPreflight)
	mux.HandleFunc("GET /api/ping", s.handlePing)
	mux.HandleFunc("POST /api/open-extension", s.handleOpenExtension)
	mux.HandleFunc("POST /api/open-url", s.handleOpenURL)
	mux.HandleFunc("POST /api/pick-dir", s.handlePickDir)
	mux.HandleFunc("GET /api/browsers", s.handleBrowserDetect)
	mux.HandleFunc("POST /api/browser/open", s.handleBrowserOpen)
	mux.HandleFunc("POST /api/cookies/clear", s.handleCookieClear)
	mux.HandleFunc("POST /api/quit", s.handleQuit)
	mux.HandleFunc("GET /api/thumb", s.handleThumb)
	mux.HandleFunc("GET /api/cover", s.handleCover)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("POST /api/log-watch", s.handleLogWatch)
	mux.HandleFunc("POST /api/handoff", s.handleHandoff)
	mux.HandleFunc("POST /api/window", s.handleWindow)
	mux.HandleFunc("GET /api/ui-prefs", s.handleUIPrefs)
	mux.HandleFunc("POST /api/ui-prefs", s.handleUIPrefs)
	mux.HandleFunc("GET /api/close-action", s.handleCloseAction)
	mux.HandleFunc("POST /api/close-action", s.handleCloseAction)
	return recoverToLog(s.localWriteGuard(mux))
}

// recoverToLog 把 handler 里的 panic 写进 logs/server.log 再回 500。
// net/http 自带的 recover 只往 stderr 打，而本程序是 -H=windowsgui 起的 ——
// stderr 没人收，等于静默（10-30 实测过一次"服务没了、页面只会点不动"）。
func recoverToLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panic %s %s: %v\n%s", r.Method, r.URL.Path, rec, debug.Stack())
				http.Error(w, "服务器内部错误", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// localWriteGuard puts the X-nagi check on every mutating request instead of
// trusting each handler to remember it. Eleven write routes had forgotten, and
// the one that mattered was /api/settings: a cross-site `text/plain` simple POST
// needs no preflight, so a random page could write ytdlp_cmd there and then make
// /api/tasks execute it — arbitrary program launch on this machine.
func (s *Server) localWriteGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Header.Get("X-nagi") == "" {
				writeErr(w, http.StatusForbidden, "缺少 X-nagi 头")
				return
			}
			// The header alone is guessable from any page; the Origin tells us
			// who actually sent it. Our own extension popup is a legitimate
			// sender, so chrome-extension:// passes alongside loopback.
			if o := r.Header.Get("Origin"); o != "" && !localOrigin(o) {
				writeErr(w, http.StatusForbidden, "来源不是本机")
				return
			}
			// GET 一律不闸：SSE、任务列表、ping 都走 GET，页面开着就得能读。
			// ⚠ 这里以前还写了一段"写请求重置空闲倒计时"，那个功能（空闲自动
			// 退出）11-01 整个删了，注释留着会让下一个人以为有个计时器要找。
		}
		next.ServeHTTP(w, r)
	})
}

func localOrigin(raw string) bool {
	// 两种扩展Origin：Chrome 系 chrome-extension://，Firefox 系 moz-extension://
	//（README 承诺 Firefox 128+ 基本可用，写闸不认它等于一进门就 403）。
	// "null" 不再放行：沙箱 iframe / file:// 页面发的是它，过去只靠 X-nagi 挡着，
	// 别给未来的自己留一道"少写一个头就穿透"的口子。
	if strings.HasPrefix(raw, "chrome-extension://") || strings.HasPrefix(raw, "moz-extension://") {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

// Serve starts the worker pool and serves on an existing listener.
func (s *Server) Serve(l net.Listener) error {
	s.eng.Start()
	s.mu.Lock()
	s.ln = l
	s.mu.Unlock()
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}
	return srv.Serve(l)
}

// CloseListener 关掉监听、让出端口。
// 只在**进程重启**那条路上用：WebView2 窗口打不开时我们会重新拉起自己，
// 而新进程要 bind 同一个 8765 —— 旧的监听不先关，新进程必定 bind 失败，
// 于是重启一次失败一次，最后还是掉回浏览器，白折腾。
func (s *Server) CloseListener() {
	s.mu.Lock()
	ln := s.ln
	s.ln = nil
	s.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
}

// ---------- helpers ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"detail":"序列化失败"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(raw)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"detail": msg})
}

func decodeBody(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(out); err != nil {
		// 超限和"不是 JSON"是两回事：前者要说清多大算大，别把人引去检查格式。
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "请求体超过 2 MB 上限，请分批提交")
			return false
		}
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return false
	}
	return true
}

// decodeLooseBody 解"空 body 放行"的那类接口：这些端点（清理临时文件、开文件夹、
// 开链接、浏览器商店、清登录态、缓存回收）都允许裸 POST 走默认行为，所以 body
// 为空（或只有空白）时不灌任何东西、直接返回 true；坏 JSON 写 400 并返回 false，
// 与严格版同一句报错。上限由调用方给（缓存回收是 1 MB，其余 2 MB）。
// 保存设置 / 退出程序那两处语义不同（空 body 就是错），继续走 decodeBody，别混。
func decodeLooseBody(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, limit))
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	if err := json.Unmarshal(raw, out); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
		return false
	}
	return true
}

// ---------- UI ----------

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.servePage(w, "index.html")
}

// servePage 吐一份 web/ 下的页面并替换 ASSETV 占位符。现在只有 index.html 一份；
// 曾经的 workbench（双区工作台）/ dock（任务坞）两个布局变体页与 nagi1/nagi2
// 两个窗口变体已在 11-01 一并撤掉，改前端不再需要同步三处。
func (s *Server) servePage(w http.ResponseWriter, name string) {
	raw, err := fs.ReadFile(s.web, name)
	if err != nil {
		http.Error(w, "界面文件缺失", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// 把占位符换成内容指纹：改前端不用再手动 bump 三处版本号（见 assets.go）。
	_, _ = w.Write(bytes.ReplaceAll(raw, []byte(assetVersionMarker), []byte(s.AssetVersion())))
}
