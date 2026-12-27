package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"nagi/internal/config"
)

// 这一批是**契约测试**：57 个路由、此前只有 9 支测试。它们不验业务逻辑里的每一个
// 分支（那些属于各 handler 自己的测试），而是钉住接口这一层不该轻易变的四件事：
//   - 只读路由不需要写闸，也不该随手写什么；
//   - 所有写路由都被 localWriteGuard 盖住（当年 11 个写路由漏了这道闸，
//     /api/settings 能被外网页面 POST — 那就是本机任意程序启动）；
//   - 方法不对要回 405 / 路径不对要回 404，而不是掉到某个默认分支里；
//   - 写操作只碰绑定到临时根上的数据，绝不碰真实数据目录。
//
// 全部走 httptest.NewServer(s.Handler())：经过完整的 Handler 链（守卫 → 405/404
// → handler），不直接调 handler —— 直接调就绕开了守卫，那正是这些漏洞的形状。

// contractServer 起一台只活在内存里的服务，并把项目根绑到临时目录。
// 沿用 main_test.go 的沙箱约定：config.Root 是全局的，不绑住的测试会写真实数据。
func contractServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	config.EnsureDirs()

	s := New(config.Defaults(), mapFS("const X = 1;"))
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts
}

// call 发一个请求，返回状态码、解析成 map 的包体（可能是 nil）与响应头。
// 走真实的 http.Client，所以 Origin / 方法 / 状态码全都是真的。
func call(t *testing.T, ts *httptest.Server, method, path, body string, hdr map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, ts.URL+path, rdr)
	if err != nil {
		t.Fatalf("构造 %s %s 失败：%v", method, path, err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s 失败：%v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s %s 的包体不是 JSON：%q", method, path, raw)
		}
	}
	return res.StatusCode, out, res.Header
}

// ---------- 只读路由 ----------

func TestReadOnlyRoutesServeWithoutWriteGuard(t *testing.T) {
	_, ts := contractServer(t)
	// GET 一律放行：localWriteGuard 只闸写方法。这条同时保证了 SSE、轮询、
	// ping 这些高频只读请求不会因为少了 X-nagi 就全瘫。
	for _, p := range []string{"/api/env", "/api/tasks", "/api/files", "/api/ping"} {
		code, _, _ := call(t, ts, "GET", p, "", nil)
		if code != http.StatusOK {
			t.Errorf("GET %s 应为 200，实际 %d", p, code)
		}
	}
}

func TestEnvAndPingPayloadsKeepTheirShape(t *testing.T) {
	_, ts := contractServer(t)

	// ping 是扩展找本程序的方式：这两个字段就是契约本身。
	_, p, _ := call(t, ts, "GET", "/api/ping", "", nil)
	if p["app"] != "nagi" || p["ok"] != true {
		t.Errorf("/api/ping 回包不是 {\"app\":\"nagi\",\"ok\":true}：%v", p)
	}
	// 首屏靠这一发同步窗口三键，不等 /api/env 的三件慢探测。
	if _, ok := p["in_window"].(bool); !ok {
		t.Errorf("/api/ping 应带 in_window(bool) 供首屏同步窗口专属控件，实际 %v", p)
	}
	// env 是页面开机第一发请求，字段少一个前端就得判空：这里钉住顶层骨架。
	_, e, _ := call(t, ts, "GET", "/api/env", "", nil)
	for _, k := range []string{"checks", "settings", "root", "output_dir",
		"cookies", "presets", "pipeline", "proxy", "space", "workers", "queue", "sites"} {
		if _, ok := e[k]; !ok {
			t.Errorf("/api/env 少了 %s 字段，前端那一栏会变成 undefined：%v", k, e)
		}
	}
	// root 必须是当前项目根：前端拿它拼路径，写死的话搬家之后就全废了。
	if r, _ := e["root"].(string); r != config.Root {
		t.Errorf("/api/env 的 root 是 %q，应为 %q", r, config.Root)
	}
}

func TestTasksRouteReportsEmptyQueueAsArray(t *testing.T) {
	_, ts := contractServer(t)
	_, body, _ := call(t, ts, "GET", "/api/tasks", "", nil)
	tasks, ok := body["tasks"].([]any)
	if !ok {
		t.Fatalf("/api/tasks 的 tasks 不是数组：%v", body)
	}
	// 空队列必须是 [] 而不是 null —— 前端直接 tasks.length，null 会当场炸。
	if len(tasks) != 0 {
		t.Errorf("空队列回 %d 条", len(tasks))
	}
}

// files 返回的是**解析成当前绝对路径**的 output，前端的「打开文件夹」
// 与「删除记录」全按这条路径走。搬家之后老记录（存的是相对路径）也必须能对上。
func TestFilesRouteResolvesStoredPathToAbsolute(t *testing.T) {
	_, ts := contractServer(t)

	// 成品放在当前沙箱根里：writeRec 存的是相对根的路径，这条测试顺便验了一趟
	// 相对 ↔ 绝对的换算。
	product := filepath.Join(config.Root, "成品.mp4")
	if err := os.WriteFile(product, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRec(t, "files-contract", "vid-files", product, "成品")

	_, body, _ := call(t, ts, "GET", "/api/files", "", nil)
	if body["total"] != float64(1) {
		t.Fatalf("该读到 1 条记录：%v", body)
	}
	recs, ok := body["records"].([]any)
	if !ok || len(recs) != 1 {
		t.Fatalf("records 不是一条记录的数组：%v", body)
	}
	rec, _ := recs[0].(map[string]any)
	if got := rec["output"]; got != product {
		t.Errorf("output 应解析成当前绝对路径 %q，实际 %v", product, got)
	}
	// 成品在盘上就该标 exists —— 被删掉的素材靠这个字段变灰。
	if rec["exists"] != true {
		t.Errorf("成品还在盘上，exists 却是 %v", rec["exists"])
	}
}

// ---------- 写闸 localWriteGuard ----------

// 这条是全套守卫的底线：不能在 /api 上做的写操作，一个都不漏。
// list 里特意放进 /api/quit 与 /api/settings ——前者会真的杀进程，后者当年就
// 是那个能被跨站 POST 改 ytdlp_cmd 的洞。
func TestWriteRoutesRejectedWithoutnagiHeader(t *testing.T) {
	_, ts := contractServer(t)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/quit"},
		{"POST", "/api/settings"},
		{"POST", "/api/tasks"},
		{"POST", "/api/tasks/clear"},
		{"POST", "/api/files/clear"},
		{"POST", "/api/files/reconcile"},
		{"POST", "/api/window"},
		{"POST", "/api/cookies/clear"},
		{"DELETE", "/api/tasks/abc"},
		{"DELETE", "/api/files/abc"},
		{"PUT", "/api/window"},
	} {
		code, body, _ := call(t, ts, c.method, c.path, `{}`, nil)
		if code != http.StatusForbidden {
			t.Errorf("%s %s 缺 X-nagi 头应回 403，实际 %d（%v）", c.method, c.path, code, body)
		}
	}
}

// X-nagi 一个字符串谁都能猜到，所以头只在是不够的：Origin 说了才算。
// 「来源不是本机」这条是第二道锁，挡的是"猜一个头就能穿透"。
func TestWriteGuardJudgesByOriginNotJustHeader(t *testing.T) {
	_, ts := contractServer(t)
	cases := []struct {
		origin string
		want   int
		why    string
	}{
		{"http://127.0.0.1:8765", http.StatusOK, "本机页面"},
		{"http://localhost:5173", http.StatusOK, "本机 dev server"},
		{"http://[::1]:8765", http.StatusOK, "本机 IPv6"},
		{"chrome-extension://abcdef", http.StatusOK, "自家扩展弹窗"},
		{"moz-extension://abcdef", http.StatusOK, "Firefox 扩展"},
		{"https://evil.example", http.StatusForbidden, "外网页面"},
		{"http://192.168.1.9:8765", http.StatusForbidden, "局域网另一台机器"},
		{"null", http.StatusForbidden, "沙箱 iframe / file://"},
		{"http://127.0.0.1.example.com", http.StatusForbidden, "长得像本机的外网域名"},
	}
	for _, c := range cases {
		code, _, _ := call(t, ts, "POST", "/api/window",
			`{"action":"theme","dark":true}`,
			map[string]string{"X-nagi": "test", "Origin": c.origin})
		if code != c.want {
			t.Errorf("Origin=%s（%s）应回 %d，实际 %d", c.origin, c.why, c.want, code)
		}
	}
}

// 不带 Origin 的老客户端（curl、扩展的 fetch）不能被误伤 —— 守卫只在 Origin
// **给出了**且不是本机时才拦。
func TestWriteGuardAllowsRequestsWithoutOrigin(t *testing.T) {
	_, ts := contractServer(t)
	code, _, _ := call(t, ts, "POST", "/api/window", `{"action":"theme"}`,
		map[string]string{"X-nagi": "test"})
	if code != http.StatusOK {
		t.Errorf("带 X-nagi 且没带 Origin 的老客户端应放行，实际 %d", code)
	}
}

// GET 的 force 自检会踢掉缓存重跑一轮子进程探测，属于能被 <img> 跨站轰走的那个口子。
func TestEnvForceProbeRequiresnagiHeader(t *testing.T) {
	_, ts := contractServer(t)
	if code, _, _ := call(t, ts, "GET", "/api/env?force=1", "", nil); code != http.StatusForbidden {
		t.Errorf("force=1 没有 X-nagi 头应回 403，实际 %d", code)
	}
	if code, _, _ := call(t, ts, "GET", "/api/env?force=1", "", map[string]string{"X-nagi": "test"}); code != http.StatusOK {
		t.Errorf("带 X-nagi 头的 force=1 应回 200，实际 %d", code)
	}
}

// ---------- 写操作：POST /api/window ----------

// 顶栏那三颗键 + 托盘 + 记偏好 + 切主题，全都走这一个路由。
// 测试环境没有真实窗口（webview 包里 mainHWND/wailsWin 都是空的），所以这里的
// 断言是"接口承认了这个动作、而且没有崩"，不是"窗口真的动了"。
//
// ⚠ drag 与 close 已于 11-01 移除，不再属于合法动作 —— 见另一支测试
// TestWindowRouteRejectsRetiredActions。原因是它们都不会再被前端调用：
// 拖拽改由 Go 侧 WM_NCHITTEST 接管，× 改由网页自己弹确认框。
func TestWindowRouteAcceptsEveryKnownAction(t *testing.T) {
	_, ts := contractServer(t)
	for _, c := range []struct{ action, value string }{
		{"min", ""},
		{"max", ""},
		{"tray", ""},
		{"remember", "tray"},
		{"remember", "quit"},
		{"theme", ""},
	} {
		body := `{"action":"` + c.action + `"`
		if c.value != "" {
			body += `,"value":"` + c.value + `"`
		}
		code, out, _ := call(t, ts, "POST", "/api/window", body+`}`,
			map[string]string{"X-nagi": "test"})
		if code != http.StatusOK || out["ok"] != true {
			t.Errorf("action=%s value=%q 应回 200 + ok，实际 %d %v", c.action, c.value, code, out)
		}
	}
}

// 未知动作必须回 400 并把 error 带回给前端 toast —— 静默当成成功的话，
// 页面顶栏点下去毫无反应，事后查不到任何痕迹。
func TestWindowRouteRejectsUnknownAction(t *testing.T) {
	_, ts := contractServer(t)
	for _, body := range []string{
		`{"action":"explode"}`,
		`{}`,            // 忘了给 action
		``,              // 空 body
		`这不是 json`,      // 坏包体（handler 忽略解码错误，落进 default）
		`{"action":""}`, // 空串
	} {
		code, out, _ := call(t, ts, "POST", "/api/window", body,
			map[string]string{"X-nagi": "test"})
		if code != http.StatusBadRequest {
			t.Errorf("body=%q 应回 400，实际 %d", body, code)
			continue
		}
		if out["error"] == nil {
			t.Errorf("body=%q 回了 400 却没带原因：%v", body, out)
		}
	}
}

// ---------- 写操作：POST /api/quit ----------

// × 与托盘「退出」都走这里。**那条真的会退出的分支不能测** —— 它 300ms 后
// os.Exit(0)，会把整个测试进程带走（这个形状的意图是让响应先发到页面）。
// 所以只钉住"有活儿在跑时必须先问"这一半：不经确认就退，等于把正在下载的任务
// 悄悄杀掉，而页面上一个字都不会提。

// × 与托盘「退出」都走这里。**那条真的会退出的分支不能测** —— QuitNow 会在
// 300ms 后 os.Exit(0)，把整个测试进程一起带走（这个形状的意图是让响应先发到
// 页面）。这里只钉住"有活儿在跑时必须先问"这一半：不经确认就退，等于把正在
// 下载的任务悄悄杀掉，而页面上一个字都不会提。
func TestQuitAsksConfirmationWhileTasksAreInFlight(t *testing.T) {
	s, ts := contractServer(t)
	// 走 Engine().Add 而不是往 tasks.json 里写：台账载入时 queued/running 一律
	// 被改写成 interrupted（进程重启时它们确实已经断了），写文件根本造不出
	// "在跑"的任务。Add 不 Start 就是纯入队 —— 没有 worker 取活，不会起子进程。
	queued := s.Engine().Add("https://www.youtube.com/watch?v=contract000001", "", "", false, false, nil)
	s.Engine().Add("https://www.youtube.com/watch?v=contract000002", "", "", false, false, nil)

	for _, body := range []string{``, `{"mode":"ask"}`, `{"mode":"ASK"}`} {
		code, out, _ := call(t, ts, "POST", "/api/quit", body, map[string]string{"X-nagi": "test"})
		if code != http.StatusOK {
			t.Fatalf("body=%q 应回 200，实际 %d", body, code)
		}
		if out["ok"] != false || out["need_confirm"] != true {
			t.Fatalf("body=%q 没要求确认就直接退了：%v", body, out)
		}
		tasks, ok := out["tasks"].([]any)
		if !ok || len(tasks) != 2 {
			t.Fatalf("该报出在跑的 2 条，实际 %v", out["tasks"])
		}
		ids := map[string]bool{}
		for _, it := range tasks {
			m, _ := it.(map[string]any)
			ids[m["id"].(string)] = true
		}
		if !ids[queued.ID] || len(ids) != 2 {
			t.Errorf("确认清单该正好是那两条在队列里的：%v", ids)
		}
		// 要求确认的时候，队列一条都不许动：回答之前不存在"默认已经退了"。
		if n := len(s.Engine().Snapshot()); n != 2 {
			t.Errorf("还没确认就动了队列：剩 %d 条", n)
		}
	}
}

// 没有任务在跑时才会走到真正的退出分支（上面那条测试绕开了它），所以这里
// 只验证守卫：缺头就回 403，永远到不了 handler。
func TestQuitIsReachedOnlyThroughTheGuard(t *testing.T) {
	_, ts := contractServer(t)
	code, _, _ := call(t, ts, "POST", "/api/quit", ``, nil)
	if code != http.StatusForbidden {
		t.Errorf("缺 X-nagi 头的 /api/quit 应被守卫拦成 403，实际 %d", code)
	}
}

// ---------- 路由形状：405 / 404 ----------

// 方法不对要明确的 405，且 Allow 头要告诉前端正确的动词；
// 掉进某个默认分支（比如当作 GET 处理）就是"页面看起来能用但其实错了"。
func TestMethodMismatchReturnsNotAllowed(t *testing.T) {
	_, ts := contractServer(t)
	cases := []struct{ method, path, allow string }{
		{"GET", "/api/window", "POST"}, // 只读 GET 打写路由
		{"PUT", "/api/window", "POST"}, // 写方法但动词不对
		{"PATCH", "/api/settings", "POST"},
		{"GET", "/api/tasks/reorder", "POST"},
		{"GET", "/api/files/reconcile", "POST"},
		{"PUT", "/api/files/reconcile", "POST"},
	}
	for _, c := range cases {
		// PUT/PATCH 要先过写闸才到得了路由匹配，所以带上 X-nagi。
		code, _, hdr := call(t, ts, c.method, c.path, `{}`, map[string]string{"X-nagi": "test"})
		if code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s 应回 405，实际 %d", c.method, c.path, code)
			continue
		}
		if got := hdr.Get("Allow"); !strings.Contains(got, c.allow) {
			t.Errorf("%s %s 的 Allow 头应含 %s，实际 %q", c.method, c.path, c.allow, got)
		}
	}
}

// 404 而不是 405/500：拼错路径要能被一眼认出来。
func TestUnknownApiPathReturnsNotFound(t *testing.T) {
	_, ts := contractServer(t)
	if code, _, _ := call(t, ts, "GET", "/api/没有这个接口", "", nil); code != http.StatusNotFound {
		t.Errorf("未知路径应回 404，实际 %d", code)
	}
}

// TestWindowRouteRejectsRetiredActions 钉住三条已退役的动作。
// drag：拖拽现由 Go 侧窗口过程的 WM_NCHITTEST 接管；从 HTTP goroutine 调
// Win32 的 ReleaseCapture/SendMessage 是无效的，留着只是让人误以为有第二条路。
// resize：原生边框拉伸缩放已由 Go 侧窗口过程接管，不再从页面发指令。
// close：前端早就不再发它 —— 顶栏 × 走网页自己的确认框（原生对话框不跟主题，
// 也给不出「保留素材 / 删除素材」这道选择）。
// 这三个如果哪天被加回 handleWindow，说明有人重新接了旧路，测试会拦一下。
func TestWindowRouteRejectsRetiredActions(t *testing.T) {
	_, ts := contractServer(t)
	for _, action := range []string{"drag", "resize", "close"} {
		code, out, _ := call(t, ts, "POST", "/api/window",
			`{"action":"`+action+`"}`, map[string]string{"X-nagi": "test"})
		if code != http.StatusBadRequest {
			t.Errorf("已退役的 %q 应回 400，实际 %d", action, code)
		}
		if out["error"] == nil {
			t.Errorf("已退役的 %q 应给出错误说明，实际 %v", action, out)
		}
	}
}

// TestCleanupTempOnlyRemovesLeftovers 钉住「清理残留」不能被当成「删 data/」。
// /api/cleanup/temp 的 paths 来自请求体，而 cleanup.Roots() 里含整个 DataDir；
// 只靠 Allowed 的前缀闸，一条 {"paths":["<root>/data"]} 就能把登录态、设置、
// 台账、出处记录连锅端。变异体：把 handleCleanupTemp 里的 Cleanable 过滤换成
// 直接放行 paths，这支必须红。
func TestCleanupTempOnlyRemovesLeftovers(t *testing.T) {
	_, ts := contractServer(t)
	s := config.Defaults()

	cookiesDir := filepath.Join(config.DataDir(), "cookies")
	if err := os.MkdirAll(cookiesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(cookiesDir, "niconico.txt")
	if err := os.WriteFile(session, []byte("session"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.SettingsFile(), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := config.OutputPath(s)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	frag := filepath.Join(out, "半截.part")
	if err := os.WriteFile(frag, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]any{"paths": []string{
		config.DataDir(), cookiesDir, config.SettingsFile(), frag,
	}})
	code, res, _ := call(t, ts, "POST", "/api/cleanup/temp", string(body),
		map[string]string{"X-nagi": "test"})
	if code != http.StatusOK {
		t.Fatalf("清理接口应回 200，实际 %d（%v）", code, res)
	}
	if got := res["removed"]; got != float64(1) {
		t.Fatalf("只该删掉 1 个碎片，实际 %v（errors=%v）", got, res["errors"])
	}
	if _, err := os.Stat(session); err != nil {
		t.Fatalf("登录态被清理接口删了：%v", err)
	}
	if _, err := os.Stat(config.SettingsFile()); err != nil {
		t.Fatalf("settings.json 被清理接口删了：%v", err)
	}
	if _, err := os.Stat(frag); !os.IsNotExist(err) {
		t.Fatalf("正常碎片反而没删掉：%v", err)
	}
}

// ---------- 前端源码契约（11-04 那批小改的回归断言） ----------
//
// 这一批不验运行时行为，而是直接读源码树里的 web/app.js：Go 的 httptest
// 够不到页面上的按钮与文案，而这些改动全是「按钮调了哪条路由 / 同一句话写成
// 几份 / 提示里有没有那半句」。改前端必须能立刻在 go test 里被拦住。
// 注意路径：go test 以包目录为 cwd，../../web/app.js 才是源码树里那一份。

// contractFrontendSource 读真实前端源码（不是 go:embed 的内存副本）。
func contractFrontendSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "app.js"))
	if err != nil {
		t.Fatalf("读 web/app.js 失败：%v", err)
	}
	return string(raw)
}

// contractSection 把断言限定在某一段按钮/函数逻辑内：from 与 to 都是源码里的
// 锚点，取 [from, to) 之间的片段。整份文件下全局禁令会误伤合法分支。
func contractSection(t *testing.T, src, from, to string) string {
	t.Helper()
	i := strings.Index(src, from)
	if i < 0 {
		t.Fatalf("前端源码里找不到锚点 %q", from)
	}
	rest := src[i:]
	if j := strings.Index(rest, to); j >= 0 {
		return rest[:j]
	}
	return rest
}

// D1：图片集「取消」以前调的是 POST /api/tasks/{id}/cancel —— 路由表里从来
// 没有这一条，点下去必定 404。钉住它现在走 DELETE /api/tasks/{id}，且旧的
// /cancel 不再出现；同时反向对账路由表。
func TestFrontendImageSetCancelUsesDeleteRoute(t *testing.T) {
	app := contractFrontendSource(t)
	srvRaw, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("读 server.go 失败：%v", err)
	}
	routes := string(srvRaw)

	sec := contractSection(t, app,
		`const cancel = el("button", "btn ghost sm", "取消")`,
		"acts.append(cancel)")
	want := "api(`/api/tasks/${t.id}`, { method: \"DELETE\" })"
	if !strings.Contains(sec, want) {
		t.Errorf("图片集「取消」应走 %s，实际这一段是：%s", want, sec)
	}

	// 带闭合反引号精确匹配：合法的 /cancel-clean 也含 /cancel 前缀，别误伤。
	dead := "`/api/tasks/${t.id}/cancel`"
	if strings.Contains(app, dead) {
		t.Errorf("前端又调回了不存在的 %s", dead)
	}
	if !strings.Contains(routes, `mux.HandleFunc("DELETE /api/tasks/{id}"`) {
		t.Error("路由表少了 DELETE /api/tasks/{id}，前端那条 DELETE 会落空")
	}
	if strings.Contains(routes, `"POST /api/tasks/{id}/cancel"`) {
		t.Error("路由表里不该存在 POST /api/tasks/{id}/cancel（这条从来没注册过）")
	}
}

// §7.10 要求同一句话只留一份口径。三处「这就是当前正在用的目录，没改动。」
// 必须逐字一致、且恰好 3 处（commitDir 早退、dir-preview 判同一目录、选目录
// 选回当前目录）。
func TestFrontendSameDirWordingIsIdentical(t *testing.T) {
	app := contractFrontendSource(t)
	const line = "这就是当前正在用的目录，没改动。"
	if n := strings.Count(app, line); n != 3 {
		t.Errorf("「%s」应恰好 3 处且逐字一致，实际 %d 处", line, n)
	}
}

// 「按非窗口收起」必须放在顶层启动块、只执行
// 一次 —— loadEnv 有 6 个调用点（切页 / 重新自检 / cookie 导入 / SSE hello
// 重连），放函数体内会让顶栏三键每次刷新闪一下。钉三件事：全文恰好 1 次、
// 紧邻顶层 loadEnv() 启动调用之前、loadEnv 函数体内不再有这句；后半部按
// in_window 放开的调用仍在。
func TestFrontendLoadEnvHidesWindowRowsAndHintsStay(t *testing.T) {
	app := contractFrontendSource(t)

	if n := strings.Count(app, "syncWindowOnlyRows(false);"); n != 1 {
		t.Errorf("按非窗口收起应恰好 1 次，实际 %d 次", n)
	}
	iHide := strings.Index(app, "syncWindowOnlyRows(false);")
	iCall := strings.Index(app, "\nloadEnv()")
	// 距离上限是关键：把收起挪回 loadEnv 函数体时，全文仍是 1 次、静态位置
	// 仍在启动调用之前，纯计数/纯先后都拦不住 —— 只有「必须紧邻启动调用」能挡。
	if iHide < 0 || iCall < 0 || iHide > iCall || iCall-iHide > 200 {
		t.Error("syncWindowOnlyRows(false) 应紧邻顶层 loadEnv() 启动调用之前，不能挪回函数体")
	}
	body := contractSection(t, app, "async function loadEnv() {", "\nfunction ")
	if strings.Contains(body, "syncWindowOnlyRows(false)") {
		t.Error("loadEnv 函数体内不该再收起：6 个调用点会让顶栏三键反复闪")
	}
	if !strings.Contains(body, "syncWindowOnlyRows(!!(d && d.in_window))") {
		t.Error("loadEnv 后半部丢了按 in_window 放开窗口键的调用")
	}
	if n := strings.Count(app, "syncWindowOnlyRows(!!(d && d.in_window))"); n != 1 {
		t.Errorf("按 in_window 放开应恰好 1 次，实际 %d 次", n)
	}

	// 11-21 图文通道换 gallery-dl 后，失败话术收进后端（超时/登录失效各有专项
	// 处置；门槛拒绝是确定性问题，再叫人「稍等几分钟再试」是把人往沟里带）：
	// 前端只做前缀拼接。旧后缀钉死为 0 —— 哪天又硬拼回去这里会红。
	const legacyHint = "。稍等几分钟再试，或确认链接能公开打开"
	if n := strings.Count(app, legacyHint); n != 0 {
		t.Errorf("图片识别失败提示不该再硬拼 cdp 时代的「稍等几分钟再试」（话术已收进后端），实际 %d 处", n)
	}
	if n := strings.Count(app, `"图片识别没成功：" + d.error`); n != 1 {
		t.Errorf("d.ok=false 分支该原样透出后端话术，实际 %d 处", n)
	}
	if n := strings.Count(app, `"图片识别失败：" + e.message`); n != 1 {
		t.Errorf("catch 分支该原样透出错误，实际 %d 处", n)
	}
}

// 断言 4 + D6：图片集取消与 stopOnly 的 .then 里不许再出现 if (!d.ok) 死分支
// （后端对这两条不回 200+ok:false），但 /api/parse 与 /api/images/scan 那两处
// 是合法的，只在这两段里禁、并反向钉住全文恰好剩 2 处。顺带钉 D6：stopOnly
// 成功时既给 toast 又刷新队列。
func TestFrontendStaleOkGuardsAreGone(t *testing.T) {
	app := contractFrontendSource(t)

	for _, c := range []struct{ name, from, to string }{
		{"图片集取消", `const cancel = el("button", "btn ghost sm", "取消")`, "acts.append(cancel)"},
		{"stopOnly", "const stopOnly = () =>", "const stopAndClean"},
	} {
		sec := contractSection(t, app, c.from, c.to)
		if strings.Contains(sec, "if (!d.ok)") {
			t.Errorf("%s 里又出现已删的 if (!d.ok) 死分支：%s", c.name, sec)
		}
	}
	if n := strings.Count(app, "if (!d.ok)"); n != 2 {
		t.Errorf("if (!d.ok) 应恰好剩 /api/parse 与 /api/images/scan 两处合法分支，实际 %d 处", n)
	}

	sec := contractSection(t, app, "const stopOnly = () =>", "const stopAndClean")
	if !strings.Contains(sec, `toast("已停止下载，半成品保留")`) {
		t.Error("stopOnly 缺成功 toast —— 点了没反馈")
	}
	if !strings.Contains(sec, "refreshTasksOnce()") {
		t.Error("stopOnly 缺 refreshTasksOnce —— 列表不刷新")
	}
}

// 断言 5：DELETE /api/tasks/{id} 的契约。Add 不 Start 造纯入队的 queued 任务，
// 没有 worker 取活、不会起子进程。顺带钉住 404/409 的 body 形状与中文原因。
func TestCancelTaskRouteContract(t *testing.T) {
	s, ts := contractServer(t)
	hdr := map[string]string{"X-nagi": "test"}
	task := s.Engine().Add("https://www.youtube.com/watch?v=cancelcontract01", "", "", false, false, nil)

	code, body, _ := call(t, ts, "DELETE", "/api/tasks/"+task.ID, "", hdr)
	if code != http.StatusOK || body["ok"] != true {
		t.Fatalf("DELETE 排队中的任务应回 200 {\"ok\":true}，实际 %d %v", code, body)
	}
	if !s.Engine().Stopped(task.ID) {
		t.Error("DELETE 之后 eng.Stopped(id) 应为 true")
	}

	code, body, _ = call(t, ts, "DELETE", "/api/tasks/"+task.ID, "", hdr)
	if code != http.StatusConflict {
		t.Errorf("取消已收尾的任务应回 409，实际 %d %v", code, body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "已经结束") {
		t.Errorf("409 该给一句「已经结束」，实际 %q", detail)
	}

	code, body, _ = call(t, ts, "DELETE", "/api/tasks/no-such-task", "", hdr)
	if code != http.StatusNotFound {
		t.Errorf("不存在的任务应回 404，实际 %d %v", code, body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "任务不存在或已被清理") {
		t.Errorf("404 该说明「任务不存在或已被清理」，实际 %q", detail)
	}
}

// ---------- B-2：decodeLooseBody 六处的统一口径 ----------
//
// 清理临时文件 / 开文件夹 / 开链接 / 浏览器商店 / 清登录态 / 缓存回收这六个
// 端点都允许裸 POST 走默认行为（以前各家手写"空 body 放行、坏 JSON 回 400"，
// 六份几乎一样的管道代码各改各的就迟早分叉——本轮收成 decodeLooseBody）。钉住
// 口径的两头：空 body 放行（绝不能当成坏 JSON 拒掉），坏 JSON 回 400 且 detail
// 是那句与严格版一致的固定话。变异体：decodeLooseBody 把空 body 改成回 400，
// 这两支必须红。

func TestLooseBodyEndpointsAcceptEmptyBody(t *testing.T) {
	_, ts := contractServer(t)
	hdr := map[string]string{"X-nagi": "test"}

	// 空的 POST /api/cleanup/temp = 全扫（paths 缺省为空列表），回全扫形状：
	// ok/removed/freed/errors 一个不能少，前端靠它们渲染结果行。
	code, body, _ := call(t, ts, "POST", "/api/cleanup/temp", ``, hdr)
	if code != http.StatusOK {
		t.Fatalf("空 body 的 /api/cleanup/temp 应放行回 200，实际 %d（%v）", code, body)
	}
	for _, k := range []string{"ok", "removed", "freed", "errors"} {
		if _, has := body[k]; !has {
			t.Errorf("空 body 全扫回包缺 %s 字段：%v", k, body)
		}
	}
	if body["removed"] != float64(0) {
		t.Errorf("空 body 全扫应 removed=0，实际 %v", body["removed"])
	}

	// 空的 POST /api/open-url 落进 handler 自己的语义（缺 url → 400），不是解码
	// 那层的「请求体不是合法 JSON」。两句话谁回的必须分得清。（不用 /api/open-folder
	// 做这支：它的空 body 缺省开产物目录，测试里会真的弹出资源管理器窗口。）
	code, body, _ = call(t, ts, "POST", "/api/open-url", ``, hdr)
	if code != http.StatusBadRequest {
		t.Fatalf("空 body 的 /api/open-url 应回 handler 自己的 400，实际 %d（%v）", code, body)
	}
	if detail, _ := body["detail"].(string); detail != "缺少 url" {
		t.Errorf("空 body 该被 handler 的「缺少 url」接住，不得当成坏 JSON，实际 %q", detail)
	}
}

func TestLooseBodyEndpointsRejectBrokenJSONWithFixedWording(t *testing.T) {
	_, ts := contractServer(t)
	hdr := map[string]string{"X-nagi": "test"}
	for _, p := range []string{"/api/cleanup/temp", "/api/open-folder"} {
		code, body, _ := call(t, ts, "POST", p, `{bad json`, hdr)
		if code != http.StatusBadRequest {
			t.Errorf("%s 坏 JSON 应回 400，实际 %d（%v）", p, code, body)
			continue
		}
		if detail, _ := body["detail"].(string); detail != "请求体不是合法 JSON" {
			t.Errorf("%s 坏 JSON 的 detail 应是固定话术，实际 %q", p, detail)
		}
	}
}

// TestFrontendApiTaskPathsAreRegistered 对账前端 api() 路径与后端注册表。
// 口径（§7.16 deadcode3.mjs 误报 9 条的教训）：目标是「不得出现后端不存在
// 的路径」，不是「每条 api() 都字面匹配到注册路由」；检查范围只限 /api/tasks/
// 这一族（本轮 D1 断路所在），${...} 归一成 {id} 后与注册表精确比对。
//
// 白名单逐条写清理由：
//   - 六个任务动作是模板串动态拼（/finish /retry /again /continue /remove
//     /cancel-clean），归一后都能在注册表精确找到，不算误报；
//   - GET /{$} 是页面本身、OPTIONS 是预检、POST /api/handoff 走浏览器扩展，
//     都不在 /api/tasks/ 族，本就不进检查范围；
//   - dir-preview 之类的 ?query 串提前剥掉，不参与路径比对。
func TestFrontendApiTaskPathsAreRegistered(t *testing.T) {
	app := contractFrontendSource(t)
	srvRaw, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("读 server.go 失败：%v", err)
	}
	routes := string(srvRaw)

	registered := map[string]bool{}
	for _, m := range regexp.MustCompile(`mux\.Handle(?:Func)?\("(\w+) ([^"]+)"`).FindAllStringSubmatch(routes, -1) {
		registered[m[2]] = true
	}

	// 只抽 api() 调用里反引号包围的 /api/tasks/... 模板串，避开注释里的字样。
	re := regexp.MustCompile("api\\(\\s*`(/api/tasks/[^`]*)`")
	norm := regexp.MustCompile(`\$\{[^}]+\}`)
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(app, -1) {
		p := m[1]
		if i := strings.IndexByte(p, '?'); i >= 0 {
			p = p[:i]
		}
		p = norm.ReplaceAllString(p, "{id}")
		if seen[p] {
			continue
		}
		seen[p] = true
		if !registered[p] {
			t.Errorf("前端调了后端没注册的 %s —— 这就是 D1 那种断路", p)
		}
	}
	if len(seen) == 0 {
		t.Fatal("没从 app.js 抽到任何 /api/tasks/ 模板串路径，归一化口径可能失配")
	}
	// 反向钉死 D1 的老路：后端确实没有 /api/tasks/{id}/cancel。
	if registered["/api/tasks/{id}/cancel"] {
		t.Error("后端不该注册 /api/tasks/{id}/cancel")
	}
	// 自证白名单口径没失效：这几个动态动作必须仍能在注册表精确找到。
	for _, p := range []string{
		"/api/tasks/{id}", "/api/tasks/{id}/remove", "/api/tasks/{id}/cancel-clean",
	} {
		if !registered[p] {
			t.Errorf("白名单动作 %s 应仍在注册表（归一化口径可能失效）", p)
		}
	}
}

// ---------- 素材库与选择器相关前端改动的源码契约 ----------
//
// 沿用上面的锚点法：不跑页面，直接钉 web/app.js 源码里不该被抹掉的形状。
// 运行时那半由 nagi-rounds/scripts/round-verify.mjs 的沙箱走查承担，这里管
// 「go test 一跑就能拦住前端改坏」。每支都注明它的变异体该红在哪。

// 素材库文本搜索：state 键、三字段子串过滤、关键词空态文案。
// 变异体：过滤条件改成恒真（`.some(...) || true`）—— 精确锚点失配，这支红。
func TestFrontendLibrarySearchFiltersByTitleCreatorPlatform(t *testing.T) {
	app := contractFrontendSource(t)
	if !strings.Contains(app, "libQuery: \"\"") {
		t.Error("state 里丢了 libQuery，搜索框打字没有落点")
	}
	sec := contractSection(t, app, "function renderLibrary() {", "function libSearchBox()")
	const filter = "return [r.title, r.creator, r.platform].some(v => (v || \"\").toLowerCase().includes(q));"
	if !strings.Contains(sec, filter) {
		t.Errorf("素材库过滤必须按标题/发布者/平台三字段做大小写不敏感子串匹配，实际这一段是：%s", sec)
	}
	if !strings.Contains(sec, "没有匹配这个关键词的成品。") {
		t.Error("搜索无命中时空态文案该说「没有匹配这个关键词的成品。」，不是「这一类下还没有成品」")
	}
}

// 「重新取这份」：图片记录的闸、请求体形状、libImageCard 不挂载。
// 变异体：删掉 `if (r.kind === "images") return null;` 这行闸 —— 精确锚点失配，这支红。
func TestFrontendRetakeButtonGatedForImagesAndShapedForVideos(t *testing.T) {
	app := contractFrontendSource(t)
	sec := contractSection(t, app, "function libRetakeBtn(r) {", "async function refreshBoth()")
	const gate = `if (r.kind === "images") return null;`
	if !strings.Contains(sec, gate) {
		t.Errorf("libRetakeBtn 丢了图片闸（图片 source 是扫描页地址，喂 /api/tasks 会走错管道），实际这一段是：%s", sec)
	}
	if !strings.Contains(sec, "safeHref(r.source)") {
		t.Error("重取链接必须先过 safeHref，没有合法 http(s) 来源就不摆钮")
	}
	const body = `{ url: u, preset: "best" }`
	if !strings.Contains(sec, body) {
		t.Errorf("重取请求体该是 %s，实际这一段是：%s", body, sec)
	}
	// 图片卡片不许挂这颗钮。函数体里的说明注释会提到
	// 这名字，断言只认调用形态 `libRetakeBtn(r)`。
	card := contractSection(t, app, "function libImageCard(r) {", "function libCard(r) {")
	if strings.Contains(card, "libRetakeBtn(r)") {
		t.Error("libImageCard 里不该挂载 libRetakeBtn(r) —— 图片记录没有「重新取这份」")
	}
}

// 图片选择器「看原图」：链接构造过 safeImgSrc、压住 label 的默认行为。
// 变异体：把 safeImgSrc(it.full || it.thumb) 换成裸 it.thumb —— 锚点失配，这支红。
func TestFrontendPickerViewFullLinkUsesSafeSrcAndStopsPropagation(t *testing.T) {
	app := contractFrontendSource(t)
	sec := contractSection(t, app, "function renderPickerGrid() {", "function closePicker()")
	if !strings.Contains(sec, "const full = safeImgSrc(it.full || it.thumb);") {
		t.Errorf("「看原图」的 href 必须经 safeImgSrc 白名单（items 来自站点页面），实际这一段是：%s", sec)
	}
	if !strings.Contains(sec, "a.href = full;") || !strings.Contains(sec, `a.target = "_blank";`) ||
		!strings.Contains(sec, `a.rel = "noreferrer";`) {
		t.Error("「看原图」该开新标签页且不带 referrer")
	}
	if !strings.Contains(sec, "a.onclick = ev => ev.stopPropagation();") {
		t.Error("「看原图」的点击必须 stopPropagation —— 点一下不能同时开图和改勾选")
	}
}

// 门控提示渲染裸文案：quality_locked 的完整句子由后端 text 给，前端不再拼
// 「画质受限 · 」前缀（档位号与物理像素是两套刻度，前缀会和正文打架）。
// 变异体：把 g.text 换回 `画质受限 · ${g.text}` 拼接 —— 禁词断言这支红。
func TestFrontendGateHintsRenderBareText(t *testing.T) {
	app := contractFrontendSource(t)
	sec := contractSection(t, app, "(p.gating || []).forEach", "const presets = p.presets")
	if !strings.Contains(sec, `""), g.text);`) {
		t.Errorf("门控提示该把 g.text 裸着喂给 el()，实际这一段是：%s", sec)
	}
	if strings.Contains(sec, "画质受限 ·") {
		t.Error("前端不许再给门控提示拼「画质受限 · 」前缀 —— 后端 text 已是完整句子")
	}
}

// 保存后回显清洗值：name_template / limit_rate 两键按响应灌回、持焦点跳过。
// 变异体：删掉 flushSave 里的回显块 —— 锚点失配，这支红。
func TestFrontendSaveEchoesSanitizedValues(t *testing.T) {
	app := contractFrontendSource(t)
	sec := contractSection(t, app, "async function flushSave(extra) {", "async function commitDir()")
	const loop = `for (const [k, id] of [["name_template", "setNameTemplate"], ["limit_rate", "setLimitRate"]]) {`
	if !strings.Contains(sec, loop) {
		t.Errorf("flushSave 成功路径丢了清洗值回显表（name_template / limit_rate），实际这一段是：%s", sec)
	}
	if !strings.Contains(sec, "document.activeElement === e") {
		t.Error("回显必须跳过正持焦点的输入框 —— 用户在打字时灌值会打断他")
	}
	if !strings.Contains(sec, "e[f.to] = f.put(r[k])") {
		t.Error("回显灌的必须是响应里的生效值（f.put(r[k])），不是原文")
	}
}

// ---------- A-1 / B-2：本轮源码与载荷契约（11-06） ----------

// A-1 「其他」chip 过滤：renderLibrary 的过滤表达式必须把无分类记录归一成
// 「其他」，与 renderLibFilter 的计数口径一致 —— 裸 libCategory 对三分类之外
// 的 output 返回 ""，永远比不中 "其他"，点「其他 N」chip 会得到一个空列表。
// 变异体：过滤行去掉 `|| "其他"` 归一退回裸比较 —— 精确锚点失配，这支红。
func TestFrontendLibraryOtherChipFilterNormalizesMissingCategory(t *testing.T) {
	app := contractFrontendSource(t)
	// 锚 renderLibrary→libSearchBox 这一段：过滤行（1705）在这段里，而计数行
	// （renderLibFilter 里同形的 `libCategory(r.output) || "其他"`）在段外 ——
	// 用段边界把两行分开，别误中计数行。
	sec := contractSection(t, app, "function renderLibrary() {", "function libSearchBox()")
	const filter = `if (state.libCat && (libCategory(r.output) || "其他") !== state.libCat) return false;`
	if !strings.Contains(sec, filter) {
		t.Errorf("素材库过滤必须把无分类记录归一成「其他」（与 chip 计数同口径），否则点「其他 N」得到空列表，实际这一段是：%s", sec)
	}
	// 自证锚点没漂到计数行：这段里不许出现计数行的句尾形态（`|| "其他";`），
	// 否则说明段边界变了，上面的断言钉错了行。
	if strings.Contains(sec, `libCategory(r.output) || "其他";`) {
		t.Error("锚定段里混进了 renderLibFilter 的计数行 —— 段边界漂移，这支测试钉错了行")
	}
}

// B-2 /api/files 死字段：响应记录键不再含 is_dir / bytes_on_disk（前端与测试
// 都不读，手扫两遍目录的字节也不再算），total 键仍在 —— 「一共多少条、截断前
// 取数」这条契约不许跟着一起松。
// 变异体：handleFiles 里把 rec["is_dir"] = ... 加回去 —— 键集合断言红。
func TestFilesRouteDropsDeadKeysButKeepsTotal(t *testing.T) {
	_, ts := contractServer(t)
	// 两条记录：一条 output 是**目录**且在盘上（旧代码会为它写 is_dir=true），
	// 一条 output 指向不存在的东西（旧代码压根不写这两个键）。键集合断言对
	// 两种形态都要成立。
	dir := filepath.Join(config.Root, "media", "图", "某图集 [id1]")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.ProvenanceDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	writeRec := func(id, output string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"task_id": id, "recorded_at": "2026-11-06 00:00:00",
			"output": config.StorePath(filepath.FromSlash(output)),
			"bytes":  int64(7), "title": "条目 " + id, "platform": "测试台",
		})
		if err := os.WriteFile(filepath.Join(config.ProvenanceDir(), id+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeRec("ondisk1", config.Root+"/media/图/某图集 [id1]")
	writeRec("missing1", config.Root+"/media/图/早没了 [id2]")

	code, body, _ := call(t, ts, "GET", "/api/files", "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/files 应为 200，实际 %d", code)
	}
	recs, ok := body["records"].([]any)
	if !ok || len(recs) != 2 {
		t.Fatalf("/api/files 应回 2 条记录，实际 %v", body["records"])
	}
	for _, r := range recs {
		m, _ := r.(map[string]any)
		for _, dead := range []string{"is_dir", "bytes_on_disk"} {
			if _, has := m[dead]; has {
				t.Errorf("/api/files 记录里出现死字段 %s（前端与测试都不读，已删）：%v", dead, m)
			}
		}
		if _, has := m["exists"]; !has {
			t.Errorf("/api/files 记录丢了 exists 键（前端靠它摆「文件已丢」）：%v", m)
		}
	}
	if _, has := body["total"]; !has {
		t.Error("/api/files 的 total 键丢了 —— 截断前计数，前端拿它区分「全部就这些」")
	}
	if n, _ := body["total"].(float64); int(n) != 2 {
		t.Errorf("total 应为 2，实际 %v", body["total"])
	}
}

func contractStyleSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "style.css"))
	if err != nil {
		t.Fatalf("读 web/style.css 失败：%v", err)
	}
	return string(raw)
}

func contractPopupCSSSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "extension", "popup.css"))
	if err != nil {
		t.Fatalf("读 extension/popup.css 失败：%v", err)
	}
	return string(raw)
}

// TestFrontendBootstrapsTopBarWithoutWaitingForEnv 钉住首屏顶栏不空窗：
// 窗口三键先用 /api/ping（不跑探测）同步，环境条摆占位等慢自检回来再清。
func TestFrontendBootstrapsTopBarWithoutWaitingForEnv(t *testing.T) {
	app := contractFrontendSource(t)

	const quick = `api("/api/ping").then(p => syncWindowOnlyRows(!!(p && p.in_window)))`
	if !strings.Contains(app, quick) {
		t.Error("首屏应先用 /api/ping 同步窗口三键，不能只等慢 /api/env")
	}
	if !strings.Contains(app, `el("span", "chip", "自检中…")`) {
		t.Error("自检期间环境条应有占位，否则右上角只剩主题切换键")
	}
	iPing := strings.Index(app, quick)
	iHide := strings.Index(app, "syncWindowOnlyRows(false);")
	if iPing < 0 || iHide < 0 || iPing > iHide {
		t.Error("ping 快速同步应在保守收起之前发起，否则会被同步收起盖掉又等下一发 env")
	}
	if !strings.Contains(app, `chipJump("warn", "warning", "自检未就绪"`) {
		t.Error("自检失败时应把占位换成明确状态，别一直挂着「自检中…」")
	}
}

// TestOnAccentTokenSyncedAcrossDarkThemes 钉住压在强调色/危险色实底上的字色：
// 浅色纯白、两套深色同时换近黑页面底，少一块就会出现深浅读不清。
func TestOnAccentTokenSyncedAcrossDarkThemes(t *testing.T) {
	css := contractStyleSource(t)

	if n := strings.Count(css, "--on-accent:"); n != 3 {
		t.Errorf("--on-accent 应在 :root 与两套深色各定义一次，实际 %d 次", n)
	}
	if n := strings.Count(css, "--on-accent:var(--bg);"); n != 2 {
		t.Errorf("两套深色块都要把 --on-accent 换成近黑页面底，实际 %d 处", n)
	}
	if !strings.Contains(css, "--on-accent:#fff;") {
		t.Error("浅色块丢了纯白定义（对 --accent 5.07:1）")
	}
	// 清单式断言：原有 8 处（主按钮 / 选中胶囊 / 开关 / 勾选角标 / 缺失标记 …）加上
	// 服务断开横幅那一条 —— 它在 --bad 实底上，12-13 之前写死 #fff。往后只要新增
	// "实底上的字"，这里就要跟着 +1，别让它悄悄退回硬编码白。
	if n := strings.Count(css, "var(--on-accent)"); n != 9 {
		t.Errorf("压在强调/危险实底上的白字应全部走 token，实际 %d 处引用", n)
	}
	for _, dead := range []string{
		".preset.on{background:var(--sel);color:var(--bg);",
		".btn.ghost.on{background:var(--sel);color:var(--bg);",
		".langchip.on{background:var(--sel);border-color:var(--sel);color:var(--bg)}",
	} {
		if strings.Contains(css, dead) {
			t.Errorf("选中态仍在用淡紫 --bg 压紫实底（3.84:1，不够 4.5）：%s", dead)
		}
	}
	if !strings.Contains(css, ".btn.primary:active{box-shadow:var(--shadow-s)}") ||
		!strings.Contains(css, ".btn.danger{color:var(--bad);border-color:var(--bad)}") {
		t.Error("按钮按下反馈或 danger 红边丢了")
	}
}

var popupAccentRe = regexp.MustCompile(`--accent:\s*(#[0-9a-fA-F]{3,8})`)

// TestPopupAccentMirrorsMainStyle 钉住扩展弹窗与本体 style.css 的强调色同源。
// 先例：本体换色时弹窗没人跟着改，停在退役的蓝 —— 两个窗口并排就是两种强调
// 色，断连横幅的重试链接（弹窗里唯一点 --accent 的地方）最显眼。此后本体再
// 换色、弹窗没跟上，这里就红。不钉具体色值：单一事实源在本体，弹窗只须从
// 本体的色板里取值。
func TestPopupAccentMirrorsMainStyle(t *testing.T) {
	popup := contractPopupCSSSource(t)
	style := contractStyleSource(t)

	popupMatches := popupAccentRe.FindAllStringSubmatch(popup, -1)
	// popup：浅色 :root 与深色媒体查询各定义一次，且都得是字面十六进制 ——
	// 只数定义处数会被 var() 形态绕过（处数对得上、正则却提不出值）。
	if n := strings.Count(popup, "--accent:"); n != 2 || len(popupMatches) != 2 {
		t.Errorf("popup.css 的 --accent 应浅深各一处定义，实际 %d 处 / 正则提出 %d 个值", n, len(popupMatches))
	}

	styleMatches := popupAccentRe.FindAllStringSubmatch(style, -1)
	styleVals := map[string]bool{}
	var styleList []string
	for _, m := range styleMatches {
		if !styleVals[m[1]] {
			styleVals[m[1]] = true
			styleList = append(styleList, m[1])
		}
	}
	// style：:root 浅色 + 媒体深色 + 手动深色共三处定义，落在恰两个色值上
	// （两套深色共用同一个值）。
	if n := strings.Count(style, "--accent:"); n != 3 || len(styleVals) != 2 {
		t.Errorf("style.css 的 --accent 应 :root 浅色+媒体深色+手动深色共 3 处（恰 2 个值），实际 %d 处 / %d 个值", n, len(styleVals))
	}

	// 弹窗的每个值都必须出自本体的色板：本体换色在前、弹窗跟进在后，顺序
	// 反了（或忘改）就在这里红。
	popupVals := map[string]bool{}
	for _, m := range popupMatches {
		popupVals[m[1]] = true
	}
	for _, m := range popupMatches {
		if !styleVals[m[1]] {
			t.Errorf("弹窗强调色 %s 不在本体色板里（本体现有 %v）——本体换色后弹窗停在退役旧值，两个窗口就是两种强调色", m[1], styleList)
			break
		}
	}
}

// ---------- Retry 的失败分型：409 与 429 ----------

// Retry 撞上排满的队列不再是 409"只有失败、已取消或被中断的任务能重试"：任务本身
// 是 error 卡、完全可重试，只是队列接不下 —— engine 带回人话，这里按 429 转述
// （与 record-again 同口径）。灌满的方式就是走真的 POST /api/tasks：contractServer
// 不调 eng.Start()，没有 worker 在跑，队列只进不出。
func TestRetryOnFullQueueAnswers429WithPlainReason(t *testing.T) {
	_, ts := contractServer(t)
	hdr := map[string]string{"X-nagi": "1"}

	var fullID string
	for i := 0; i < 600; i++ { // 600 上限只是防呆：容量若改，循环照常停在 error 卡上
		code, body, _ := call(t, ts, "POST", "/api/tasks",
			fmt.Sprintf(`{"url":"https://www.youtube.com/watch?v=q%04d","preset":"best"}`, i), hdr)
		if code != http.StatusOK {
			t.Fatalf("第 %d 条 Add 意外失败：%d %v", i+1, code, body)
		}
		task, _ := body["task"].(map[string]any)
		if task == nil {
			t.Fatalf("第 %d 条 Add 没回任务卡：%v", i+1, body)
		}
		if task["error_code"] == "queue_full" {
			if task["status"] != "error" {
				t.Fatalf("排不进去该落成 error 卡，实际 %v", task["status"])
			}
			fullID, _ = task["id"].(string)
			break
		}
	}
	if fullID == "" {
		t.Fatal("灌了 600 条都没撞上排满的队列，测试前提不成立")
	}

	code, body, _ := call(t, ts, "POST", "/api/tasks/"+fullID+"/retry", "", hdr)
	if code != http.StatusTooManyRequests {
		t.Fatalf("队列排满时重试该回 429，实际 %d %v", code, body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "排满") {
		t.Errorf("429 该带上队列满的人话，got %q", detail)
	}
}
