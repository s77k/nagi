// Package envcheck answers "what is missing on this machine" for the settings
// panel. Each row carries an actionable hint; results are cached briefly so
// opening the panel repeatedly does not spawn a process storm.
package envcheck

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/proxy"
	"nagi/internal/textutil"
)

// Item is one row of the environment checklist.
type Item struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Status   string `json:"status"`
	Detail   string `json:"detail"`
	Version  string `json:"version"`
	Required bool   `json:"required"`
	Hint     string `json:"hint"`
}

func item(id, label, status, detail, version string, required bool, hint string) Item {
	return Item{ID: id, Label: label, Status: status, Detail: detail,
		Version: version, Required: required, Hint: hint}
}

// 缺陷#9：这把锁以前罩住了整段 All —— 起 yt-dlp(25 秒)、逐个 ffmpeg(10 秒×N)、
// 代理探测(20 秒)、bgutil(10 秒)全在锁里跑，两个页签同时开设置页就串行等
// 将近一分钟。现在 mu 只保护缓存表，慢活一律在锁外；同一项并发只跑一次
// （singleflight），不同项互不阻塞。
var (
	mu      sync.Mutex
	agg     []Item
	aggTS   time.Time
	results = map[string][]Item{}
	expiry  = map[string]time.Time{}
	calls   = map[string]*call{}
)

const cacheTTL = 25 * time.Second

// 每项自己的到期时间：版本类慢但几乎不变，磁盘/cookie 便宜就刷得快一点。
var itemTTL = map[string]time.Duration{
	"ytdlp":   25 * time.Second,
	"ffmpeg":  25 * time.Second,
	"pot":     25 * time.Second,
	"proxy":   10 * time.Second,
	"cookies": 5 * time.Second,
	"disk":    5 * time.Second,
}

type call struct {
	ready chan struct{} // 关闭即代表 items 可读
	items []Item
}

// memo returns one checklist item group, cached for its own TTL. Concurrent
// callers of the same key share a single run instead of spawning a second
// process; force skips the cache but still shares the in-flight run.
func memo(key string, force bool, fn func() []Item) []Item {
	mu.Lock()
	if !force {
		if exp, ok := expiry[key]; ok && time.Now().Before(exp) {
			out := results[key]
			mu.Unlock()
			return out
		}
	}
	if c, ok := calls[key]; ok {
		mu.Unlock()
		<-c.ready
		return c.items
	}
	c := &call{ready: make(chan struct{})}
	calls[key] = c
	mu.Unlock()

	// 收尾必须在 defer 里：fn 在锁外裸跑，panic 被上层 recover 后若 calls[key]
	// 不删、ready 不关，同 key 的后来者就永久挂在 <-c.ready，/api/env 的 wg.Wait
	// 也永不返回（挂死比 500 糟）。与 maybeReverify 的 rvRunning 同一纪律。
	// panic 路径不写 results/expiry：不能把"没查出来"缓存成一个空结论。
	completed := false
	defer func() {
		mu.Lock()
		if completed {
			results[key] = c.items
			ttl := itemTTL[key]
			if ttl == 0 {
				ttl = cacheTTL
			}
			expiry[key] = time.Now().Add(ttl)
		}
		delete(calls, key)
		mu.Unlock()
		close(c.ready) // 只在 defer 里关一次；留在 mu 外，joiner 只等它
	}()

	c.items = fn()
	completed = true
	return c.items
}

// 测试缝：慢操作只有这两个入口。桩掉它们才能不起子进程、不碰网络地验证
// 并发编排 —— 缺陷#9 的要害是锁的粒度，不是每项检查的结论。
var (
	runQuiet    = config.RunQuiet
	detectProxy = proxy.Detect
)

func checkYtdlp(s config.Settings) Item {
	cmd := config.YtdlpCmd(s)
	args := append(append([]string{}, cmd[1:]...), "--version")
	rc, out := runQuiet(cmd[0], args, 25*time.Second)
	if rc == 0 && strings.TrimSpace(out) != "" {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		return item("ytdlp", "yt-dlp", "ready", "解析与下载可用",
			strings.TrimSpace(lines[len(lines)-1]), true, "")
	}
	detail := strings.TrimSpace(out)
	if detail == "" {
		detail = "无法执行"
	}
	// 走 textutil 而不是就地按 rune 切：同一份截断逻辑全项目已经收敛到那一个
	// 函数里，这里再手写一遍就是第四份拷贝。
	detail = textutil.Clip(detail, 160, "")
	return item("ytdlp", "yt-dlp", "missing", detail, "", true,
		"到「设置 → 维护 → 环境与更新」点「检查更新」后下载安装，或把 yt-dlp.exe 放进 bin\\ 目录（也可在命令行 pip install -U yt-dlp）")
}

func checkFfmpeg(s config.Settings) Item {
	exe := config.FfmpegExe(s)
	rc, out := runQuiet(exe, []string{"-version"}, 10*time.Second)
	if rc != 0 || strings.TrimSpace(out) == "" {
		return item("ffmpeg", "ffmpeg", "missing", "无法读取 FFmpeg 版本："+exe, "", true,
			"到「设置 → 维护 → 环境与更新」点「检查更新」后下载安装，或把 ffmpeg.exe / ffprobe.exe 放进 bin\\（也可在设置中手填路径）")
	}
	head, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	ver := textutil.Clip(head, 40, "")
	if _, tail, ok := strings.Cut(head, "version"); ok {
		if fields := strings.Fields(tail); len(fields) > 0 {
			ver = fields[0]
		}
	}
	return item("ffmpeg", "ffmpeg", "ready", "来源："+exe, ver, true, "")
}

func checkProxy(s config.Settings, force bool) Item {
	info := detectProxy(s, force)
	timing := fmt.Sprintf("（探测 %.1f 秒）", float64(info.ElapsedMS)/1000)
	if info.Checked && info.Proxy != "" {
		return item("proxy", "代理出口", "ready",
			fmt.Sprintf("%s → %s %s", info.Proxy, info.Note, timing), "", false, "")
	}
	if info.Checked {
		// No proxy, but foreign sites answered: a VPN, TUN adapter, or a
		// machine that simply does not need one.
		return item("proxy", "出口", "ready",
			fmt.Sprintf("%s %s", info.Note, timing), "", false, "")
	}
	return item("proxy", "代理出口", "warning", info.Note+timing, "", false,
		"境内站点可直接下；境外内容需要代理，且 niconico 直播的 wss 只认 socks5")
}

// checkPot reports on the PO-token sidecar. It is the one bundled dependency
// whose failure is invisible: yt-dlp parses happily without a token, so a wrong
// plugin layout reads forever as "this site wants you to sign in".
func checkPot(s config.Settings) Item {
	const id = "pot"
	if !s.PoToken {
		return item(id, "PO token 组件", "ready",
			"按设置关闭，解析不做 PO token 重试（YouTube 反复要求人机验证时可在设置页打开）", "", false, "")
	}
	exe, plug := config.PotExe(), config.PotPluginDir()
	switch {
	case exe == "":
		return item(id, "PO token 组件", "warning", "缺少 PO token 组件（bgutil-pot.exe）", "", false,
			"被人机验证挡住时没有重试手段；把 bgutil-pot.exe 放回程序目录的 bin 文件夹")
	case plug == "":
		return item(id, "PO token 组件", "warning",
			"PO token 插件目录结构不完整，yt-dlp 找不到它", "", false,
			"插件目录被改动过：请保持 plugins 文件夹原样，不要拍平里面的层级")
	}
	rc, out := runQuiet(exe, []string{"--version"}, 10*time.Second)
	ver := strings.TrimSpace(out)
	if i := strings.IndexByte(ver, '\n'); i >= 0 {
		ver = ver[:i]
	}
	if rc != 0 {
		return item(id, "PO token 组件", "warning", "PO token 组件无法执行（"+ver+"）", "", false,
			"可能被安全软件拦下，或这个程序与系统不匹配")
	}
	return item(id, "PO token 组件", "ready", ver+" · 插件已就位", ver, false, "")
}

func checkCookies() []Item {
	out := make([]Item, 0, len(cookies.Sites))
	for _, site := range cookies.Sites {
		st := cookies.Stats(site.Key)
		label := site.Label + " 登录态"
		switch {
		case !st.Exists:
			out = append(out, item("cookie_"+site.Key, label, "warning", "无 cookie 文件", "", false,
				"匿名可下的内容不需要；会员或需登录的内容，用扩展导出 cookies.txt 后导入"))
		case st.AgeDays != nil && *st.AgeDays > 10:
			out = append(out, item("cookie_"+site.Key, label, "warning",
				fmt.Sprintf("%d 条，已 %.0f 天未更新", st.Entries, *st.AgeDays), "", false,
				"登录态可能过期，重新导出 cookies.txt 再导入一次"))
		default:
			age := 0.0
			if st.AgeDays != nil {
				age = *st.AgeDays
			}
			out = append(out, item("cookie_"+site.Key, label, "ready",
				fmt.Sprintf("%d 条，%.1f 天前更新", st.Entries, age), "", false, ""))
		}
	}
	return out
}

func checkDisk(s config.Settings) Item {
	dir, err := config.OutputDir(s)
	if err != nil {
		return item("disk", "磁盘余量", "warning", "输出目录不可用："+err.Error(), "", true,
			"在设置里换一个可写目录")
	}
	free, err := diskFree(dir)
	if err != nil {
		return item("disk", "磁盘余量", "ready", dir, "", true, "")
	}
	gb := float64(free) / 1e9
	if gb < 5 {
		return item("disk", "磁盘余量", "warning", fmt.Sprintf("仅剩 %.1f GB", gb), "", true,
			"一期 720p 约 1 GB，先清出空间再批量下")
	}
	return item("disk", "磁盘余量", "ready", fmt.Sprintf("可用 %.0f GB", gb), "", true, "")
}

// All runs every check (cached for 25 seconds unless force is set).
//
// 编排上的三个约束（缺陷#9）：慢活不进锁、同一项并发只跑一次、
// 单项各自到期。所以两个页签同时打开设置页只起一套子进程，
// 而不是各等对方将近一分钟。
func All(s config.Settings, force bool) []Item {
	mu.Lock()
	if !force && agg != nil && time.Since(aggTS) < cacheTTL {
		out := append([]Item(nil), agg...)
		mu.Unlock()
		// cookie/磁盘/空间不吃总缓存（§17 口径「这三类永不缓存」）：总缓存只该
		// 罩住起子进程的慢三项。导入 cookie 后 25 秒内回设置页还看旧数字，就是
		// 总缓存越权盖了鲜度规矩（11-29 功能审计）。按 ID 原位替换，清单顺序不动。
		fresh := map[string]Item{}
		for _, it := range memo("cookies", true, checkCookies) {
			fresh[it.ID] = it
		}
		for _, it := range memo("disk", true, func() []Item { return []Item{checkDisk(s)} }) {
			fresh[it.ID] = it
		}
		if it, ok := budgetItem(s); ok {
			fresh[it.ID] = it
		}
		for i := range out {
			if it, ok := fresh[out[i].ID]; ok {
				out[i] = it
			}
		}
		return out
	}
	mu.Unlock()

	items := []Item{
		item("runtime", "nagi内核", "ready", "原生单文件程序", "", true, ""),
	}

	// 落盘缓存只喂"版本类"三项，而且必须插回它们原来的位置 —— 设置页的清单
	// 是按返回顺序画的（runtime/yt-dlp/ffmpeg/代理/PO/8 站 cookie/磁盘），
	// 把 pot 挪到 proxy 前面会让人以为代理那行没了。
	var snap envSnapshot
	haveSnap := false
	if !force {
		if snap, haveSnap = loadCache(s); haveSnap {
			maybeReverify(s, snap)
		}
	}
	byID := map[string]Item{}
	if haveSnap {
		for _, it := range snap.Items {
			byID[it.ID] = it
		}
	}

	// 后台那轮 panic 时 memo 会给空组（joiner 拿到 nil items）。清单是按返回顺序
	// 画的，缺一组就会让 envResp.checks 少行、后面的项整体前移；也给 take 里的
	// out[0] 留个不越界的底。占位行给可见告警，等下一轮 TTL 到期自己重跑。
	placeholder := func(id, label string, required bool) Item {
		return item(id, label, "warning", "这项检查未完成，稍后自动重试", "", required, "")
	}
	appendGroup := func(group, fallback []Item) {
		if len(group) == 0 {
			group = fallback
		}
		items = append(items, group...)
	}
	cookieFallback := func() []Item {
		out := make([]Item, 0, len(cookies.Sites))
		for _, site := range cookies.Sites {
			out = append(out, placeholder("cookie_"+site.Key, site.Label+" 登录态", false))
		}
		return out
	}

	// take 取一项：缓存里有就直接用，没有才真起子进程。slowOut 攒下完整的三项，
	// 这样"只有 pot 是现查的"时也能整组落盘，不会把另外两项从文件里抹掉。
	slowOut := make([]Item, 0, 3)
	fresh := 0
	take := func(id, label string, fn func() Item) Item {
		if it, ok := byID[id]; ok {
			slowOut = append(slowOut, it)
			return it
		}
		out := memo(id, false, func() []Item { return []Item{fn()} })
		if len(out) == 0 {
			return placeholder(id, label, true)
		}
		slowOut = append(slowOut, out...)
		fresh++
		return out[0]
	}

	items = append(items, take("ytdlp", "yt-dlp", func() Item { return checkYtdlp(s) }))
	items = append(items, take("ffmpeg", "ffmpeg", func() Item { return checkFfmpeg(s) }))
	appendGroup(memo("proxy", force, func() []Item { return []Item{checkProxy(s, force)} }),
		[]Item{placeholder("proxy", "代理出口", false)})
	items = append(items, take("pot", "PO token 组件", func() Item { return checkPot(s) }))
	appendGroup(memo("cookies", true, checkCookies), cookieFallback())
	appendGroup(memo("disk", true, func() []Item { return []Item{checkDisk(s)} }),
		[]Item{placeholder("disk", "磁盘余量", true)})
	// 「空间余量」紧跟磁盘余量（同一份 SpaceSnapshot，不等网也不等大盘扫描）。
	if it, ok := budgetItem(s); ok {
		items = append(items, it)
	}

	// 空组那一项没进 slowOut 时别落盘半套：文件少一项比没缓存更难排查。
	if fresh > 0 && len(slowOut) == 3 {
		saveCache(s, slowOut)
	}

	mu.Lock()
	agg, aggTS = items, time.Now()
	mu.Unlock()
	return items
}

// slowItems 是每次都要起一个子进程的那些检查：yt-dlp / ffmpeg / PO token 边车。
// 它们的答案只在二进制或插件布局被换掉时才会变，所以整组一起落盘。
func slowItems(s config.Settings) []Item {
	out := make([]Item, 0, 3)
	// 这里一律 force=false：?force=1 时 server 已经 ResetCache() 过，
	// 进程内缓存是空的，memo 自然会真跑一遍。
	out = append(out, memo("ytdlp", false, func() []Item { return []Item{checkYtdlp(s)} })...)
	out = append(out, memo("ffmpeg", false, func() []Item { return []Item{checkFfmpeg(s)} })...)
	out = append(out, memo("pot", false, func() []Item { return []Item{checkPot(s)} })...)
	return out
}

// 出口 / cookie / 磁盘这三组在 All 里直接排进清单，不走落盘缓存：出口会变、
// cookie 会过期、磁盘余量本来便宜（一次系统调用 / 一份已有空间快照），缓存
// 其中任何一项都会喂给用户一个 "看着正常但其实已经过期" 的结论。cookie 与
// 磁盘每次现查（force=true）；出口走 memo("proxy", force, ...) 保留 10 秒
// 进程内 TTL，force=true 时才跳过。总缓存命中时也按 ID 原位刷新这三组。

// ResetCache drops every cache (settings changed / recheck).
func ResetCache() {
	mu.Lock()
	agg, aggTS = nil, time.Time{}
	results = map[string][]Item{}
	expiry = map[string]time.Time{}
	mu.Unlock()

	rvMu.Lock()
	rvRunning = false
	rvMu.Unlock()
}
