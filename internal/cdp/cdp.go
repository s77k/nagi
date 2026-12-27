// Package cdp drives the system Chrome/Edge over the DevTools protocol so the
// browser fallback and the cookie export work without Playwright or any add-on.
//
// Chrome 136+ refuses a debugging port on the default profile, so every launch
// uses the dedicated data/browser-profile directory. A stale debug port file is
// cleared first; the port itself is chosen by Chrome (--remote-debugging-port=0).
package cdp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"nagi/internal/browsers"
	"nagi/internal/config"
	"nagi/internal/guard"
	"nagi/internal/proc"
	"nagi/internal/proxy"
	"nagi/internal/textutil"
)

var m3u8Suffix = ".m3u8"

// Resolved is the browser channel's answer to "give me the media playlist".
type Resolved struct {
	OK         bool              `json:"ok"`
	Error      string            `json:"error,omitempty"`
	Playlist   string            `json:"playlist,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	CookieLine string            `json:"cookie_line,omitempty"`
	PageTitle  string            `json:"page_title,omitempty"`
	HTTPProxy  string            `json:"http_proxy,omitempty"`
}

// One profile directory means one browser at a time: serialize every launch.
var browserMu sync.Mutex

// lockedBuf 是启动日志的内存捕获（前 8KB 封顶）：浏览器秒退时读它当错误文案。
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b.Len() < 8192 {
		l.b.Write(p)
	}
	return len(p), nil
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type browserProc struct {
	cmd   *exec.Cmd
	wsURL string
	done  chan struct{}
}

func (b *browserProc) exited() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

func (b *browserProc) stop() {
	if !b.exited() && b.cmd.Process != nil {
		proc.KillTree(b.cmd.Process.Pid)
		_ = b.cmd.Process.Kill()
	}
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
	}
	if b.cmd.Process != nil {
		untrack(b.cmd.Process.Pid)
	}
}

// ---------- spawned browser registry ----------
//
// Tracking only the browsers this process launched is what makes "end leftover
// browser processes" safe: the user's own Chrome window is never in here, so
// sweeping the registry cannot touch it.

var (
	spawnMu sync.Mutex
	spawned = map[int]*browserProc{}
)

func track(b *browserProc) {
	if b == nil || b.cmd == nil || b.cmd.Process == nil {
		return
	}
	spawnMu.Lock()
	spawned[b.cmd.Process.Pid] = b
	spawnMu.Unlock()
}

func untrack(pid int) {
	spawnMu.Lock()
	delete(spawned, pid)
	spawnMu.Unlock()
}

// ProcInfo is one browser this process started and that is still alive.
type ProcInfo struct {
	PID int    `json:"pid"`
	Exe string `json:"exe,omitempty"`
}

// ActivePIDs reports the tracked browsers that have not exited yet.
func ActivePIDs() []ProcInfo {
	spawnMu.Lock()
	list := make([]*browserProc, 0, len(spawned))
	for _, b := range spawned {
		list = append(list, b)
	}
	spawnMu.Unlock()

	out := []ProcInfo{}
	for _, b := range list {
		if b.exited() || b.cmd.Process == nil {
			continue
		}
		out = append(out, ProcInfo{PID: b.cmd.Process.Pid, Exe: filepath.Base(b.cmd.Path)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PID < out[j].PID })
	return out
}

// KillSpawned terminates every tracked browser and reports how many it ended.
// Processes that already exited were removed from the registry by their waiter.
func KillSpawned() int {
	n := 0
	for _, p := range ActivePIDs() {
		proc.KillTree(p.PID)
		n++
	}
	// Give Windows a moment to reap; the registry is the source of truth.
	time.Sleep(150 * time.Millisecond)
	for _, p := range ActivePIDs() {
		untrack(p.PID)
	}
	return n
}

// cdpTargets / launchBrowser 是两道给测试留的缝：真扫注册表和真起浏览器都不适合放进
// 单测（起一个窗口当测试副作用是不可接受的），但"挨个试、失败就换下一个"这段逻辑
// 必须被钉住 —— 它是这个功能能不能在别人机器上跑通的关键。
var (
	cdpTargets    = browsers.CdpTargets
	launchBrowser = launchRealBrowser
)

// startBrowser 依次试 browsers 给的那几个 Chromium 路径。
//
// 为什么不是"找到第一个就用"：**找得到 exe 和开得出调试端口是两件事**。国产壳子最常
// 见的问题就是忽略 --remote-debugging-port —— 进程起来了、窗口也弹出来了，DevTools
// 端口永远不等，用户看到的是"点了没反应"。所以一个开不出来就换下一个，并把每一个
// 的失败原因留在错误里。
func startBrowser(s config.Settings, headless bool, timeout time.Duration) (*browserProc, error) {
	cands := cdpTargets()
	if len(cands) == 0 {
		return nil, errors.New("没找到能用的 Chromium 系浏览器（Chrome / Edge / Chromium / 国产壳子都算）。" +
			"直播解析和「去登录」窗口要一个 Chromium 系浏览器；视频下载不走它，登录态走设置页「导入 cookies.txt」也不依赖它")
	}
	why := []string{}
	for _, t := range cands {
		b, err := launchBrowser(t.Path, s, headless, timeout)
		if err == nil {
			return b, nil
		}
		// 报的是显示名而不是 exe 名："QQ浏览器：等待调试端口超时"比
		// "QQBrowser.exe：…"更像人能看懂的一句话。
		why = append(why, t.Label+"："+err.Error())
	}
	return nil, fmt.Errorf("试了 %d 个浏览器都没开出调试端口（%s）。"+
		"直播解析和「去登录」窗口暂时用不了；视频下载不依赖浏览器，cookies.txt 照常可用", len(cands), strings.Join(why, "；"))
}

// Available 报告这台机器上有没有一个能拿来自动化的浏览器（只看找不找得到候选，
// 不真起进程 —— 它每次打开设置页都要问一遍）。
func Available() bool { return len(cdpTargets()) > 0 }

// CandidateNames 给设置页那行提示用："会依次试谁"。写清楚是谁有两个用处：只装国产
// 壳子的机器上，用户能看出我们准备用的是哪个；真出问题时，"Chrome 起不来"和
// "QQ浏览器起不来"是完全不同的两件事。
func CandidateNames() []string {
	out := []string{}
	for _, t := range cdpTargets() {
		out = append(out, t.Label)
	}
	return out
}

// ClearProfile wipes the private browser profile, i.e. every site login that
// was made inside the project's own window.
func ClearProfile() error {
	dir := config.ProfileDir()
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("有文件被占用，先把登录窗口关掉再试：%w", err)
	}
	return nil
}

func chromeProxy(raw string) string {
	raw = strings.TrimSpace(raw)
	low := strings.ToLower(raw)
	for _, prefix := range []string{"socks5h://", "socks5://"} {
		if strings.HasPrefix(low, prefix) {
			return "socks5://" + raw[len(prefix):]
		}
	}
	return raw
}

// launchRealBrowser 用给定路径起一个带 DevTools 端口的浏览器实例，等它把
// DevToolsActivePort 写出来才算起来成功。
func launchRealBrowser(exe string, s config.Settings, headless bool, timeout time.Duration) (*browserProc, error) {
	profile := config.ProfileDir()
	if err := os.MkdirAll(profile, 0o755); err != nil {
		return nil, err
	}
	devtools := filepath.Join(profile, "DevToolsActivePort")
	// 不撕旧纸条：登录窗可能正活着用同一目录，撕了等于撕活浏览器的端口凭据。
	// 改为只认**本次启动之后**写出的纸条（mtime 闸）：崩溃残留的旧纸条 mtime
	// 早于启动时刻，自然被跳过；Chrome 每次启动都会重写它（11-29 功能审计）。
	started := time.Now()

	args := []string{
		"--remote-debugging-port=0",
		"--user-data-dir=" + profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-session-crashed-bubble",
		"--hide-crash-restore-bubble",
		"--mute-audio",
		"--autoplay-policy=no-user-gesture-required",
	}
	if headless {
		args = append(args, "--headless=new")
	}
	if p := strings.TrimSpace(s.Proxy); p != "" {
		args = append(args, "--proxy-server="+chromeProxy(p))
	}

	cmd := exec.Command(exe, args...)
	cmd.Dir = config.Root
	cmd.Env = config.ChildEnv()
	if headless {
		proc.Hide(cmd)
	}
	// stderr 捕获进内存锁缓冲：浏览器「启动即退出」时这段日志就是错误文案本体。
	// （11-29 审查 M4 收窄：只删了 struct 的 stderr 字段——赋进结构体后无人读，
	// 诊断走的是这里的局部 buf；捕获本体保留。）
	buf := &lockedBuf{}
	cmd.Stderr = buf
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b := &browserProc{cmd: cmd, done: make(chan struct{})}
	track(b)
	guard.Go("浏览器进程回收", func() {
		_ = cmd.Wait()
		close(b.done)
		untrack(cmd.Process.Pid)
	})

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if st, serr := os.Stat(devtools); serr == nil && !st.ModTime().Before(started) {
			if raw, err := os.ReadFile(devtools); err == nil {
				lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
				if len(lines) >= 2 && strings.TrimSpace(lines[0]) != "" && strings.TrimSpace(lines[1]) != "" {
					port := strings.TrimSpace(lines[0])
					path := strings.TrimSpace(lines[1])
					b.wsURL = "ws://127.0.0.1:" + port + path
					return b, nil
				}
			}
		}
		select {
		case <-b.done:
			// 启动日志是浏览器的 stdout，混着 CRLF 与前后空白：先归一再按字头
			// 截，否则把 Windows 换行劈成半个字符就是一串替换符（缺陷#10）。
			return nil, fmt.Errorf("浏览器启动即退出：%s",
				textutil.Clip(strings.TrimSpace(strings.ReplaceAll(buf.String(), "\r", "")), 300, ""))
		case <-time.After(120 * time.Millisecond):
		}
	}
	b.stop()
	return nil, errors.New("等待调试端口超时（可能有别的窗口正占用同一配置目录）")
}

// ---------- JSON-RPC client ----------

type rpcResult struct {
	raw json.RawMessage
	err error
}

type client struct {
	ws     *wsConn
	mu     sync.Mutex
	seq    int
	pages  map[int]chan rpcResult
	events func(method, session string, params json.RawMessage)
	done   chan struct{}
	once   sync.Once
}

func newClient(wsURL string, timeout time.Duration,
	events func(method, session string, params json.RawMessage)) (*client, error) {
	ws, err := dialWS(wsURL, timeout)
	if err != nil {
		return nil, err
	}
	c := &client{ws: ws, pages: map[int]chan rpcResult{}, done: make(chan struct{}), events: events}
	guard.Go("CDP 读循环", c.run)
	return c, nil
}

func (c *client) finish() {
	c.once.Do(func() {
		close(c.done)
		c.mu.Lock()
		for id, ch := range c.pages {
			delete(c.pages, id)
			ch <- rpcResult{err: errors.New("调试连接已断开")}
		}
		c.mu.Unlock()
	})
}

func (c *client) run() {
	defer c.finish()
	for {
		data, err := c.ws.readMessage()
		if err != nil {
			return
		}
		var msg struct {
			ID        int             `json:"id"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			SessionID string          `json:"sessionId"`
			Result    json.RawMessage `json:"result"`
			Error     *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if msg.Method != "" {
			if c.events != nil {
				c.events(msg.Method, msg.SessionID, msg.Params)
			}
			continue
		}
		c.mu.Lock()
		ch := c.pages[msg.ID]
		delete(c.pages, msg.ID)
		c.mu.Unlock()
		if ch == nil {
			continue
		}
		if msg.Error != nil {
			ch <- rpcResult{err: fmt.Errorf("%s", msg.Error.Message)}
		} else {
			ch <- rpcResult{raw: msg.Result}
		}
	}
}

func (c *client) call(method string, params any, session string, timeout time.Duration) (json.RawMessage, error) {
	c.mu.Lock()
	c.seq++
	id := c.seq
	ch := make(chan rpcResult, 1)
	c.pages[id] = ch
	c.mu.Unlock()

	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if session != "" {
		msg["sessionId"] = session
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if err := c.ws.writeFrame(opText, raw); err != nil {
		c.mu.Lock()
		delete(c.pages, id)
		c.mu.Unlock()
		return nil, err
	}
	select {
	case r := <-ch:
		return r.raw, r.err
	case <-time.After(timeout):
		c.mu.Lock()
		delete(c.pages, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("调试调用超时：%s", method)
	case <-c.done:
		return nil, errors.New("调试连接已断开")
	}
}

func (c *client) callJSON(method string, params any, session string, timeout time.Duration, out any) error {
	raw, err := c.call(method, params, session, timeout)
	if err != nil {
		return err
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (c *client) close() {
	_ = c.ws.writeFrame(opClose, nil)
	c.ws.close()
	c.finish()
}

// ---------- browser fallback ----------

type cdpCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	Secure   bool    `json:"secure"`
	HTTPOnly bool    `json:"httpOnly"`
}

// openSession 走完一次浏览器通路的开局：起浏览器 → 连调试端口 → 自动附着 →
// 开一个 about:blank 目标 → 附着到它 → 开 Page / Network 两个域，返回可导航
// 的 session id。
//
// 以前 Resolve 与 ScanImages 各抄了一份这 55 行（连四条错误文案都逐字相同），
// 收成一份；图文通道 11-21 换 gallery-dl 后 ScanImages 退役，现在只剩 Resolve
// 一个调用者。当年的两个分叉参数按原语义保留：
//   - waitForDebuggerOnStart：抓流要在子框架的**第一帧**处停下等放行，否则
//     播放器的首个 m3u8 请求会在 Network.enable 生效前就发完。
//   - events：关心的事件由调用方给（请求/响应嗅探）。随 newClient 注入、泵
//     启动前就位（goroutine 创建自带 happens-before）：Target.attachedToTarget
//     完全可能赶在 setAutoAttach 的应答之前到达。
//
// 成功时 b / cl 交给调用方收尾（defer b.stop() / defer cl.close()）；中途失败
// 的路这里自己收干净，不留悬挂的浏览器进程。
func openSession(s config.Settings, waitForDebuggerOnStart bool,
	events func(method, session string, params json.RawMessage)) (b *browserProc, cl *client, sid string, err error) {
	b, err = startBrowser(s, true, 25*time.Second)
	if err != nil {
		return nil, nil, "", fmt.Errorf("浏览器通道启动失败：%w", err)
	}
	defer func() {
		if err != nil {
			b.stop()
		}
	}()

	cl, err = newClient(b.wsURL, 15*time.Second, events)
	if err != nil {
		return nil, nil, "", fmt.Errorf("浏览器通道连接失败：%w", err)
	}
	defer func() {
		if err != nil {
			cl.close()
		}
	}()

	_, _ = cl.call("Target.setAutoAttach", map[string]any{
		"autoAttach": true, "waitForDebuggerOnStart": waitForDebuggerOnStart, "flatten": true,
	}, "", 10*time.Second)

	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := cl.callJSON("Target.createTarget", map[string]any{"url": "about:blank"}, "", 15*time.Second, &created); err != nil || created.TargetID == "" {
		if err != nil {
			return nil, nil, "", fmt.Errorf("浏览器通道打开页面失败：%w", err)
		}
		return nil, nil, "", errors.New("浏览器通道打开页面失败")
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := cl.callJSON("Target.attachToTarget", map[string]any{
		"targetId": created.TargetID, "flatten": true,
	}, "", 15*time.Second, &attached); err != nil || attached.SessionID == "" {
		if err != nil {
			return nil, nil, "", fmt.Errorf("浏览器通道附着页面失败：%w", err)
		}
		return nil, nil, "", errors.New("浏览器通道附着页面失败")
	}

	_, _ = cl.call("Page.enable", map[string]any{}, attached.SessionID, 10*time.Second)
	_, _ = cl.call("Network.enable", map[string]any{}, attached.SessionID, 10*time.Second)
	return b, cl, attached.SessionID, nil
}

// Resolve opens the page in a headless browser and returns the first media
// playlist (.m3u8) the player requests, plus the request headers and cookies
// needed to pull it with ffmpeg.
func Resolve(targetURL string, s config.Settings, wait time.Duration) Resolved {
	browserMu.Lock()
	defer browserMu.Unlock()

	scoped := proxy.ForSettings(s)
	out := Resolved{}
	if strings.TrimSpace(scoped.Proxy) != "" {
		out.HTTPProxy = proxy.HTTPForm(scoped.Proxy)
	}

	var netMu sync.Mutex
	reqHeaders := map[string]map[string]string{}
	playlist := ""
	var playlistHeaders map[string]string

	sniff := func(params json.RawMessage) {
		var p struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"request"`
			Response struct {
				URL      string            `json:"url"`
				Status   float64           `json:"status"`
				MimeType string            `json:"mimeType"`
				Headers  map[string]string `json:"headers"`
			} `json:"response"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		if p.RequestID == "" {
			return
		}
		netMu.Lock()
		defer netMu.Unlock()
		if len(p.Request.Headers) > 0 {
			reqHeaders[p.RequestID] = p.Request.Headers
		}
		if p.Response.URL != "" && isPlaylistURL(p.Response.URL, p.Response.MimeType) {
			playlist = p.Response.URL
			playlistHeaders = reqHeaders[p.RequestID]
		}
	}

	// cl 必须先有声明：事件回调里 Target.attachedToTarget 这一支要用它给跨域
	// 播放器子框架补 Network.enable，而回调是作为参数传进 openSession 的 ——
	// 同一条短变量声明里的变量，在函数字面量里还不可见。真调用回调时它已被赋值。
	var cl *client
	b, cl, sid, err := openSession(scoped, true, func(method, session string, params json.RawMessage) {
		switch method {
		case "Network.requestWillBeSent", "Network.responseReceived":
			sniff(params)
		case "Target.attachedToTarget":
			var p struct {
				SessionID          string `json:"sessionId"`
				WaitingForDebugger bool   `json:"waitingForDebugger"`
			}
			if json.Unmarshal(params, &p) != nil || p.SessionID == "" {
				return
			}
			// A cross-site player iframe gets its own session; enable Network on
			// it first, then let it run so its very first request is captured.
			// 起协程前先把这一帧的两个值快照下来（go.mod 是 1.27，range 变量
			// 本就独立，这里仍按原来的参数传递习惯写清楚）。
			sid, waiting := p.SessionID, p.WaitingForDebugger
			guard.Go("CDP 子会话", func() {
				// 事件可能抢在 openSession 返回前到达，此刻 cl 还是 nil：
				// 宁可丢这一个 iframe 的嗅探，也不让协程把整个进程带走。
				if cl == nil {
					return
				}
				_, _ = cl.call("Network.enable", map[string]any{}, sid, 10*time.Second)
				if waiting {
					_, _ = cl.call("Runtime.runIfWaitingForDebugger", nil, sid, 5*time.Second)
				}
			})
		}
	})
	if err != nil {
		out.Error = err.Error()
		return out
	}
	defer b.stop()
	defer cl.close()

	navErr := ""
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	if err := cl.callJSON("Page.navigate", map[string]any{"url": targetURL}, sid, 45*time.Second, &nav); err != nil {
		navErr = err.Error()
	} else if nav.ErrorText != "" {
		navErr = nav.ErrorText
	}

	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		netMu.Lock()
		got := playlist
		netMu.Unlock()
		if got != "" || b.exited() {
			break
		}
		select {
		case <-cl.done:
			deadline = time.Now()
		case <-time.After(200 * time.Millisecond):
		}
	}

	title := ""
	var ev struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := cl.callJSON("Runtime.evaluate", map[string]any{
		"expression": "document.title", "returnByValue": true,
	}, sid, 5*time.Second, &ev); err == nil {
		title = ev.Result.Value
	}

	var ck struct {
		Cookies []cdpCookie `json:"cookies"`
	}
	if err := cl.callJSON("Network.getCookies", map[string]any{
		"urls": []string{targetURL},
	}, sid, 10*time.Second, &ck); err == nil {
		out.CookieLine = cookieLine(ck.Cookies)
	}

	netMu.Lock()
	got := playlist
	headers := playlistHeaders
	netMu.Unlock()
	out.PageTitle = title

	if got == "" {
		hint := "（页面已打开：该站可能用 DASH 分片而不是 HLS 清单，浏览器通道只认 .m3u8）"
		if navErr != "" {
			hint = "（导航失败：" + navErr + "）"
		}
		out.Error = "在浏览器里也没抓到媒体清单" + hint
		return out
	}

	clean := map[string]string{}
	for k, v := range headers {
		switch strings.ToLower(k) {
		case "cookie", "accept-encoding":
			continue
		}
		clean[k] = v
	}
	out.OK = true
	out.Playlist = got
	out.Headers = clean
	return out
}

func isPlaylistURL(raw, mime string) bool {
	if strings.Contains(strings.ToLower(mime), "mpegurl") {
		return true
	}
	low := strings.ToLower(raw)
	if i := strings.IndexAny(low, "?#"); i >= 0 {
		low = low[:i]
	}
	return strings.HasSuffix(low, m3u8Suffix)
}

func cookieLine(list []cdpCookie) string {
	pairs := make([]string, 0, len(list))
	for _, c := range list {
		pairs = append(pairs, c.Name+"="+c.Value)
	}
	return strings.Join(pairs, "; ")
}
