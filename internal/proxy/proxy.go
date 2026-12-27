// Package proxy finds a working egress and dials through it. SOCKS5 is
// implemented locally so the tool no longer depends on curl.
//
// An "egress" here is anything that can carry an HTTPS request out: a
// hand-typed proxy, the Windows system proxy, a proxy exported into the
// environment, a local proxy client listening on one of the usual ports, or a
// plain direct connection — which is what a TUN-mode VPN or a transparent
// gateway looks like from the inside. Treating "direct" as just another
// candidate is the point: a VPN is a route change, not a proxy URL, and the
// old code could only see URLs.
package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/guard"
	"nagi/internal/model"
	"nagi/internal/proc"
	"nagi/internal/uamap"
)

// probeUA 是代理探测/出口查询的自报 UA。两处手写同款字面量迟早漂移（11-29 审查 D7）。
const probeUA = "Mozilla/5.0 (nagi probe)"

// probeTargets are all overseas endpoints: passing any one of them means this
// egress can carry foreign traffic. A single target used to decide the whole
// app's egress — one blocked domain in a rule-based proxy's list was enough to
// make everything fall back to direct and lose every overseas site.
var probeTargets = []struct{ url, label string }{
	{"https://www.google.com/generate_204", "Google"},
	{"https://www.cloudflare.com/cdn-cgi/trace", "Cloudflare"},
	{"https://www.nicovideo.jp/", "niconico"},
}

// Ports that local proxy clients commonly listen on. Clash uses 7890/7897,
// v2rayN 10808/10809, whistle 8899, Squid 3128, mitm proxies 8080.
var commonPorts = []int{7897, 7890, 10809, 10808, 8888, 8118, 33210, 7893, 1080, 8899, 3128, 7892}

const (
	cacheTTL          = 90 * time.Second
	perRequestTimeout = 5 * time.Second
	roundBudget       = 20 * time.Second
	maxParallel       = 8
	// 境内站直连的延迟上限。实测国内直连 B站 ~150 ms、抖音 ~315 ms，800 ms 留了
	// 2.5~5 倍余量。**这个阈值不是用来抓"直连比代理慢一点"的**：用户的代理按域名
	// 分流，境内域名本来就直连（实测直连/socks5/http 三条路 B站 看到的都是同一个
	// 安徽移动家宽 IP），代理只是多了本地一跳、反而快约 50 ms。所以阈值只抓"直连
	// 明显不行"——人在国外、或网络异常——那种情况才回落到代理候选。
	domesticDirectMaxMS = 800
	domesticProbeBudget = 3 * time.Second
)

// domesticSites 是"目标在境内、直连通常就够"的站点。判据只用于**选路**，不改
// 任何站点能力。探测地址挑轻量的：B站 那个 zone 接口回 214 字节，还顺便告诉我们
// 它看到的客户端 IP（就是靠它验出"开代理也走国内直连"的）。
//
// ⚠ 故意不收 byteimg.com：那是字节系共用图床，TikTok（境外）也在用，收进来会把
// TikTok 的图误判成境内。域名表宁可少一块，也不能把境外站拽去直连。
var domesticSites = []struct {
	suffixes []string
	probe    string
}{
	{[]string{"bilibili.com", "b23.tv", "hdslb.com", "biliimg.com", "bilivideo.com"},
		"https://api.bilibili.com/x/web-interface/zone"},
	{[]string{"douyin.com", "iesdouyin.com", "douyinvod.com", "douyinpic.com"},
		"https://www.douyin.com/"},
}

// domesticProbeFor 返回该目标对应的境内探测地址，空串表示这不是境内站。
func domesticProbeFor(host string) string {
	host = strings.Trim(strings.ToLower(host), ".")
	if host == "" {
		return ""
	}
	for _, site := range domesticSites {
		for _, suffix := range site.suffixes {
			// 后缀必须落在点分隔的一级上：notbilibili.com 不许命中 bilibili.com
			// （与 /api/thumb 那道 SSRF 闸门同一条铁律）。
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
				return site.probe
			}
		}
	}
	return ""
}

var domesticDirectTransport = &http.Transport{
	Proxy:               nil,
	TLSHandshakeTimeout: 2 * time.Second,
	MaxIdleConnsPerHost: 4,
	IdleConnTimeout:     60 * time.Second,
}

// probeDomesticDirect 直连探一次境内站，返回实测毫秒与是否够快。**不走任何代理**
// —— 要量的就是"绕开本地代理进程能不能到"，那正是代理进程挂掉时的症状
// （10-31 00:09 的 WinError 10061：B站 本身可达，只是 7897 没在听）。
func probeDomesticDirect(probeURL string) (int64, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), domesticProbeBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return 0, false
	}
	// 探针要一个"像样的浏览器"，不是爬虫 UA：有的入口按 UA 放行。取 uamap 的默认
	// 身份（与取流端同源），免得这条字符串在三个文件里各抄一遍、改一个漏两个。
	req.Header.Set("User-Agent", uamap.Desktop(""))
	started := time.Now()
	// Transport 显式 Proxy:nil —— http.DefaultTransport 会读 HTTP_PROXY 环境变量，
	// 那样量到的就不是直连了。
	client := &http.Client{
		Timeout:   domesticProbeBudget,
		Transport: domesticDirectTransport,
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	ms := time.Since(started).Milliseconds()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return ms, false
	}
	return ms, ms <= domesticDirectMaxMS
}

// domesticProbeFn 是测试缝，与 probeFn 同一套路。
var domesticProbeFn = probeDomesticDirect

var (
	mu        sync.Mutex
	cached    model.ProxyInfo
	cachedTS  time.Time
	cachedKey string
	flight    *round
)

// round lets concurrent callers share one probe pass. Without it, a cache miss
// triggered by five parallel /api/env + parse requests used to serialize every
// one of them behind a single mutex while that mutex was held for the whole
// (network-bound) detection.
//
// key 记这一轮探的是哪份设置（detectionKey）：只有同键的后来者才准 join —— 他在
// 设置页把代理地址一改（或 AutoProxy 一切），等来的却是旧键的结论，这种错比多探
// 一轮贵得多。
type round struct {
	done chan struct{}
	key  string
	info model.ProxyInfo
}

// clientTransports caches one Transport per normalized proxy string. Images and
// thumbnails used to build a fresh Transport per request, so every picture paid
// its own TCP+TLS handshake; sharing the Transport lets the idle pool reuse
// connections to the same CDN. Keying by the normalized proxy string keeps a
// settings change from reusing connections opened through another egress.
var clientTransports sync.Map // string -> *http.Transport

func transportFor(raw string) (*http.Transport, error) {
	norm := config.NormalizeProxy(raw)
	if tr, ok := clientTransports.Load(norm); ok {
		return tr.(*http.Transport), nil
	}
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	if norm != "" {
		u, err := url.Parse(norm)
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(u.Scheme) {
		case "socks5", "socks5h":
			transport.DialContext = socks5DialContext(u)
		case "socks4", "socks4a", "socks":
			// Handing these to the SOCKS5 client used to produce a handshake
			// failure blamed on the proxy software. They are a different
			// protocol (version byte 0x04), so say so instead.
			return nil, fmt.Errorf("暂不支持 %s 代理，请改用 socks5 或 http 代理", u.Scheme)
		case "http", "https":
			transport.Proxy = http.ProxyURL(u)
		default:
			return nil, fmt.Errorf("不认识的代理协议：%s", u.Scheme)
		}
	}
	actual, _ := clientTransports.LoadOrStore(norm, transport)
	return actual.(*http.Transport), nil
}

// ClientFor returns an HTTP client routed through raw (empty means direct).
// The client carries its own timeout/redirect policy but shares the cached
// Transport, so connection reuse works across callers.
func ClientFor(raw string, timeout time.Duration) (*http.Client, error) {
	transport, err := transportFor(raw)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: transport, Timeout: timeout}, nil
}

// probeOnce tries a single target through one candidate form.
func probeOnce(ctx context.Context, candidate, target string) bool {
	client, err := ClientFor(candidate, perRequestTimeout)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", probeUA)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, 4096)
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

// probe walks the targets and returns the first candidate form that got
// through, plus the label of the target that let it. A SOCKS URL is retried as
// its HTTP twin because most local clients speak both, and a SOCKS-only
// listener then fails fast enough that the extra attempt costs nothing.
func probe(ctx context.Context, value string) (string, string) {
	forms := []string{value}
	if httpForm := HTTPForm(value); httpForm != value {
		forms = append(forms, httpForm)
	}
	for _, form := range forms {
		for _, t := range probeTargets {
			if probeOnce(ctx, form, t.url) {
				return form, t.label
			}
		}
	}
	return "", ""
}

type candidate struct {
	source string
	value  string
	// bypassable marks egresses that came from the browser/system config, where
	// a bypass list is part of the same settings blob. A proxy typed into our own
	// settings page has no such list, and silently honouring a stale environment
	// NO_PROXY there would be surprising.
	bypassable bool
}

// candidates builds the priority list: hand-typed > system proxy > environment
// > a VPN's direct route > the local port sweep > plain direct. The system proxy
// ranks above environment variables because that is what the user's browser is
// actually using, while a leftover HTTP_PROXY in a shell profile is far more
// often stale.
func candidates(s config.Settings, vpn string, sys systemProxy) []candidate {
	seen := map[string]bool{}
	var out []candidate
	add := func(source, value string, bypassable bool) {
		value = config.NormalizeProxy(value)
		if value == "" || seen[value] {
			return
		}
		seen[value] = true
		out = append(out, candidate{source: source, value: value, bypassable: bypassable})
	}

	explicit := config.NormalizeProxy(s.Proxy)
	add("设置", explicit, false)
	if !s.AutoProxy {
		// "只用下面手填的地址" has to mean exactly that: no system proxy, no
		// environment leftovers, no port sweep.
		return out
	}

	if sys.Proxy != "" {
		add("系统代理", sys.Proxy, true)
	}
	if env := firstEnv("HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy",
		"HTTP_PROXY", "http_proxy"); env != "" {
		add("环境变量", env, true)
	}
	// A direct connection is a candidate like any other, and it is the honest
	// shape of a TUN-mode VPN: no proxy URL, just a different route.
	//
	// When such an adapter is present it outranks the port sweep. A TUN client
	// normally still exposes a mixed HTTP/SOCKS port, and dialing that from
	// inside the tunnel hands the traffic back to the same program — at best it
	// is proxied twice, at worst it loops. Plain direct has no such signal, so it
	// stays the last resort.
	if vpn != "" {
		out = append(out, candidate{source: "VPN/TUN 直连", value: ""})
	}
	for _, port := range commonPorts {
		add("端口扫描", fmt.Sprintf("socks5://127.0.0.1:%d", port), false)
	}
	if vpn == "" {
		// A transparent gateway or a machine outside the firewall looks the same
		// at this layer and gets the plainer label; that is a naming limitation,
		// not a wrong egress.
		out = append(out, candidate{source: "本机直连", value: ""})
	}
	return out
}

// Detect walks the candidate list and verifies each with real requests.
// Probing happens outside the lock and concurrently, so the whole pass is
// bounded by roundBudget instead of the sum of every candidate's timeout.
func Detect(s config.Settings, force bool) model.ProxyInfo {
	key := detectionKey(s)
	mu.Lock()
	if !force && cachedKey == key && !cachedTS.IsZero() && time.Since(cachedTS) < cacheTTL {
		info := cached
		mu.Unlock()
		return info
	}
	// 只 join 同键的轮次：不同键的结论不能互借（换设置后等来的还是旧设置的结果）。
	if flight != nil && flight.key == key {
		pending := flight
		mu.Unlock()
		<-pending.done
		return pending.info
	}
	pending := &round{done: make(chan struct{}), key: key}
	flight = pending
	mu.Unlock()

	// 收尾必须在 defer 里：detect(s) 在锁外裸跑，panic 被上层 recover 后若 done
	// 不关，同键 joiner 就永久挂在 <-pending.done，/api/env 的「出口探测」协程
	// 也回不来（挂死比 500 糟）。卫护照旧：只有自己还占着指针才准写缓存、清指针。
	var info model.ProxyInfo
	completed := false
	defer func() {
		mu.Lock()
		if flight == pending {
			// panic 时 info 是零值，不能把"没探过"当结论缓存下来；但指针照清，
			// 否则后来者连新一轮都起不了。键被抢走时这里整段不动（既有设计）。
			if completed {
				cached, cachedTS, cachedKey = info, time.Now(), key
			}
			flight = nil
		}
		mu.Unlock()

		// 留在 mu 外且**无条件**：joiner 只等 done，这条不跑他们就永久挂死。
		// 键被抢走只意味着"结论进不了缓存"，join 自己这轮的人照样拿得到。
		pending.info = info
		close(pending.done)
	}()

	info = detect(s)
	completed = true
	return info
}

func detectionKey(s config.Settings) string {
	return s.Proxy + "\x00" + fmt.Sprint(s.AutoProxy)
}

func detect(s config.Settings) model.ProxyInfo {
	started := time.Now()
	vpn := vpnInterface()
	sys := fromRegistry()
	cands := candidates(s, vpn, sys)

	ctx, cancel := context.WithTimeout(context.Background(), roundBudget)
	defer cancel()

	win, results, probed := sweep(ctx, cancel, cands)
	var info model.ProxyInfo
	if win >= 0 {
		info = verifiedInfo(cands[win], results[win], egressBypass(cands[win], bypassList), vpn,
			probed, time.Since(started))
	} else {
		info = failureInfo(s, explicit(s), vpn, sys.PAC, probed, started,
			ctx.Err() == context.DeadlineExceeded)
	}
	// 境内直连判定**独立于境外探测**，两条路都要走：代理全灭时境内站照样该能下
	// （00:09 那次就是 7897 没在听，而 B站 本身完全可达）。用独立的短预算，不吃
	// 上面那 20 秒的剩余 —— 境外探测把预算耗光时，境内这一探仍要有机会跑。
	// ⚠ 只探 B站 这一条作代表，判定沿用到所有境内站；抖音未单独实测（没有真链接）。
	info.DomesticMS, info.DomesticDirect = domesticProbeFn(domesticSites[0].probe)
	return info
}

// probeFn 是测试缝：默认就是真的 probe，测试里换成可控的桩。
var probeFn = probe

// sweep 并发探测整张候选表，返回胜者的下标（-1 表示全军覆没）、每个候选放行的
// 目标名、以及真正发起过探测的次数。
//
// 早退（§7.8）：候选是有优先级的，第 0 项（手填代理）一旦通过，后面十几个候选
// 的结论无论成败都改变不了结果 —— 但原先要等它们全部跑完，整轮耗时于是被最慢的
// 那个候选（最坏吃满 20 秒预算）拖住。实测 15 个候选 5.8 秒里绝大部分是在等注定
// 用不上的结果。
//
// 判据：只要"某个候选成功"且"所有比它更优先的候选都已出结果"，胜负就定了，此时
// 取消 ctx 让还在飞的探测立刻收手。结论与逐项全跑完全一致（胜者永远是优先级最高
// 的那个成功者），只是不再为无关候选付时间。
func sweep(ctx context.Context, cancel context.CancelFunc, cands []candidate) (int, []string, int) {
	results := make([]string, len(cands)) // per candidate: target label, "" = failed
	done := make([]bool, len(cands))

	var (
		pmu     sync.Mutex
		winner  = -1
		probedN int
	)

	settle := func() {
		if winner >= 0 {
			return
		}
		for i := range cands {
			if !done[i] {
				// 还有更优先的候选没出结果，它可能成功，不能定。
				return
			}
			if results[i] != "" {
				winner = i
				cancel()
				return
			}
		}
	}

	sem := make(chan struct{}, maxParallel)
	var wg sync.WaitGroup
	for i, c := range cands {
		wg.Add(1)
		guard.Go("代理候选探测", func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if ctx.Err() == nil {
				if _, label := probeFn(ctx, c.value); label != "" {
					results[i] = label
				}
				pmu.Lock()
				probedN++
				pmu.Unlock()
			}
			pmu.Lock()
			done[i] = true
			settle()
			pmu.Unlock()
		})
	}
	wg.Wait()

	pmu.Lock()
	defer pmu.Unlock()
	return winner, results, probedN
}

// verifiedInfo describes the first candidate that got through.
func verifiedInfo(c candidate, label, bypass, vpn string, probed int, elapsed time.Duration) model.ProxyInfo {
	note := fmt.Sprintf("来源：%s；经 %s 实测可达", c.source, label)
	if c.value == "" {
		note = "未走代理，直连可达（来源：" + c.source
		if vpn != "" {
			note = "未走代理，经虚拟网卡 " + vpn + " 直连可达（来源：" + c.source
		}
		note += "）"
	}
	return model.ProxyInfo{
		Source: c.source, Proxy: c.value, Checked: true, Note: note,
		Egress: egressName(c.value, vpn), VPN: vpn, Bypass: bypass,
		Probed: probed, ElapsedMS: elapsed.Milliseconds(),
	}
}

// egressBypass carries the no-proxy table only for the exits that arrived with
// one of their own: a bypass list is part of the browser/environment settings
// blob, while a hand-typed address and a swept port have no such list, so a
// stale NO_PROXY must not silently route them away (#2). Read lazily, because
// fetching it means a registry query.
func egressBypass(c candidate, list func() string) string {
	if !c.bypassable {
		return ""
	}
	return list()
}

func explicit(s config.Settings) string { return config.NormalizeProxy(s.Proxy) }

func egressName(value, vpn string) string {
	if value == "" {
		if vpn != "" {
			return "direct:" + vpn
		}
		return "direct"
	}
	return value
}

func failureInfo(s config.Settings, explicitProxy, vpn, pac string, probed int, started time.Time, warned bool) model.ProxyInfo {
	res := model.ProxyInfo{
		Egress: "unknown", VPN: vpn, Probed: probed,
		ElapsedMS: time.Since(started).Milliseconds(),
	}
	switch {
	case explicitProxy != "" && !s.AutoProxy:
		res.Source = "设置"
		res.Proxy = explicitProxy
		res.Note = "手填的代理连不上任何境外站点；自动跟随已关闭，所以不会改用别的出口"
	case explicitProxy != "":
		res.Source = "设置"
		res.Proxy = explicitProxy
		res.Note = "设置与环境里的出口全部连不上" + probeDeadlineNote(warned) +
			" —— 检查代理软件是否在运行、节点是否可用"
	default:
		res.Source = "无"
		res.Note = "这台机器上没有找到可用的境外出口：境内站点可以直接下，境外内容需要代理"
	}
	if vpn != "" {
		res.Note += "；检测到虚拟网卡 " + vpn + "，若那是 TUN/VPN 出口，说明它当前也没通"
	}
	if pac != "" {
		// A PAC file is JavaScript, and resolving it would mean shipping a JS
		// engine, so the honest answer is "we saw it and cannot read it".
		res.Note += "；系统代理走的是 PAC 自动配置脚本，本程序不解析脚本内容，" +
			"请把实际代理地址填进上面的输入框"
	}
	return res
}

func probeDeadlineNote(warned bool) string {
	if warned {
		return fmt.Sprintf("（%d 秒内没有可用的出口，可能还有慢节点没测完）", int(roundBudget/time.Second))
	}
	return ""
}

func hostOf(target string) string {
	u, err := url.Parse(config.NormalizeProxy(target))
	if err != nil || u.Hostname() == "" {
		return strings.ToLower(target)
	}
	return strings.ToLower(u.Hostname())
}

// numericPat 认「纯数字加 dots」的 IP 段前缀（192.168 / 10 / 172.16）。
// 域名里不可能每一段都是纯数字，所以这个判据不会误伤域名后缀pattern。
func numericPat(pat string) bool {
	for _, lab := range strings.Split(pat, ".") {
		if lab == "" {
			return false
		}
		for _, r := range lab {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// matchBypass understands the two dialects it actually meets: the browser
// style from the registry ("*.example.com;192.168.*;<local>") and the
// comma-separated style from NO_PROXY (".example.com", "example.com", "*").
func matchBypass(list, host string) bool {
	host = strings.Trim(strings.ToLower(host), ".")
	if host == "" || list == "" {
		return false
	}
	for _, raw := range strings.FieldsFunc(list, func(r rune) bool { return r == ';' || r == ',' }) {
		pat := strings.TrimSpace(strings.ToLower(raw))
		switch {
		case pat == "":
		case pat == "*" || pat == "<all_urls>":
			return true
		case pat == "<local>":
			if !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") ||
				strings.HasSuffix(host, ".localhost") {
				return true
			}
		default:
			pat = strings.TrimPrefix(strings.TrimPrefix(pat, "*"), ".")
			pat = strings.TrimSuffix(pat, "*")
			// 尾点也要剥：192.168.* 剥星后剩 "192.168."，带着它两种比法都永不命中。
			pat = strings.TrimSuffix(pat, ".")
			if pat != "" && (host == pat || strings.HasSuffix(host, "."+pat)) {
				return true
			}
			// IP 段通配（192.168.*）是**前缀**语义，不是域名后缀语义：
			// 后缀比法对 IP 段整段失灵，该直连的目标会被推去代理。
			if pat != "" && numericPat(pat) && strings.HasPrefix(host, pat+".") {
				return true
			}
		}
	}
	return false
}

func bypassList() string {
	parts := make([]string, 0, 2)
	if v := firstEnv("NO_PROXY", "no_proxy"); v != "" {
		parts = append(parts, v)
	}
	if v := registryValue("ProxyOverride"); v != "" {
		parts = append(parts, v)
	}
	return strings.Join(parts, ";")
}

// firstEnv returns the first non-empty value among the given variable names.
// Both spellings are listed because Windows exports upper-case while most
// POSIX tools read lower-case, and a helper may read either.
func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

type systemProxy struct {
	Proxy string
	PAC   string
}

// registry caches the Internet Settings blob. It is read once per probe pass
// and again for every bypassed request, so it is memoized with a short TTL
// rather than spawning "reg query" each time.
var registry struct {
	mu     sync.Mutex
	values map[string]string
	ts     time.Time
	ttl    time.Duration
}

const (
	registryTTL     = 60 * time.Second
	registryFailTTL = 5 * time.Second
)

func registrySettings() map[string]string {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.values != nil && time.Since(registry.ts) < registry.ttl {
		return registry.values
	}
	values := map[string]string{}
	rc, text := proc.RunQuiet("reg", []string{
		"query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
	}, 5*time.Second, nil)
	if rc == 0 {
		for _, ln := range strings.Split(text, "\n") {
			f := strings.Fields(strings.TrimSpace(ln))
			if len(f) >= 3 {
				values[f[0]] = strings.Join(f[2:], " ")
			}
		}
	}
	ttl := registryTTL
	if rc != 0 {
		// 探测失败（reg.exe 被安全策略拦、注册表读不了）与「系统确实没配代理」
		// 是两回事：不能把空表缓存 60 秒冒充确认，留一行日志便于排障。
		ttl = registryFailTTL
		log.Printf("读系统代理设置失败（rc=%d），%v 后重试", rc, ttl)
	}
	registry.values, registry.ts, registry.ttl = values, time.Now(), ttl
	return values
}

// fromRegistry reads the same Internet Settings keys the browser uses.
// ProxyServer arrives in two shapes: a bare "host:port", or a per-protocol
// blob "http=h:p;https=h:p;socks=h:p". Only the https (then http, then socks)
// entry is a usable general egress.
func fromRegistry() systemProxy {
	out := systemProxy{}
	values := registrySettings()
	out.PAC = strings.TrimSpace(values["AutoConfigURL"])
	if !strings.Contains(strings.ToLower(values["ProxyEnable"]), "0x1") {
		return out
	}
	raw := strings.TrimSpace(values["ProxyServer"])
	if raw == "" {
		return out
	}
	if strings.Contains(raw, "=") {
		for _, key := range []string{"https", "http", "socks5", "socks", "all"} {
			if v := registryProtocol(raw, key); v != "" {
				out.Proxy = config.NormalizeProxy(v)
				return out
			}
		}
		return out
	}
	out.Proxy = config.NormalizeProxy(raw)
	return out
}

func registryProtocol(blob, key string) string {
	for _, part := range strings.Split(blob, ";") {
		k, v, ok := strings.Cut(part, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), key) && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func registryValue(name string) string {
	return strings.TrimSpace(registrySettings()[name])
}

// vpnInterface names a virtual network adapter that is up and holds an address.
// TUN-style proxies (Clash TUN, sing-box, Tailscale) and VPN clients show up
// here; without this the app would call their egress "本机直连" and, worse,
// would keep insisting the proxy is broken when the VPN is what carries traffic.
func vpnInterface() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	// The address lookup is injected so #41's fix stays checkable: the OS owns
	// net.Interfaces and ifc.Addrs, neither of which a test can fake.
	return chooseVPNInterface(ifs, func(ifc net.Interface) []net.Addr {
		addrs, err := ifc.Addrs()
		if err != nil {
			return nil
		}
		return addrs
	})
}

// chooseVPNInterface wants an address belonging to the adapter itself. An
// unrelated interface must not certify it (#41).
func chooseVPNInterface(ifs []net.Interface, addrsOf func(net.Interface) []net.Addr) string {
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(ifc.Name)
		if excluded(name) || !keywordHit(name) || !hasRoutableAddress(addrsOf(ifc)) {
			continue
		}
		return ifc.Name
	}
	return ""
}

var (
	vpnKeywords = []string{"tun", "tap-", "wireguard", "wintun", "tailscale", "zerotier",
		"nordlynx", "openvpn", "anyconnect", "warp", "safespan", "ppp"}
	notVPN = []string{"vethernet", "hyperv", "wsl", "isatap", "teredo", "loopback", "virtual adapter"}
)

func keywordHit(name string) bool {
	for _, k := range vpnKeywords {
		if strings.Contains(name, k) {
			return true
		}
	}
	return false
}

func excluded(name string) bool {
	for _, k := range notVPN {
		if strings.Contains(name, k) {
			return true
		}
	}
	return false
}

// hasRoutableAddress judges one interface's own addresses. It used to take an
// index and ignore it, scanning net.InterfaceAddrs() instead, so the presence
// of any global address on the machine declared every keyword-matching adapter
// routable (#41).
func hasRoutableAddress(addrs []net.Addr) bool {
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLoopback() || ipnet.IP.IsLinkLocalUnicast() {
			continue
		}
		if ipnet.IP.To4() != nil || ipnet.IP.IsGlobalUnicast() {
			return true
		}
	}
	return false
}

// ForSettings merges a verified egress into settings without persisting it.
// Only a round that actually got something through may change the egress: with
// auto-follow on, a hand-typed proxy still stands when every probe target timed
// out, because the probe was reaching abroad and not judging the address.
func ForSettings(s config.Settings) config.Settings {
	return apply(s, Detect(s, false))
}

// ForTarget is ForSettings with the bypass list applied, for callers that know
// what they are about to fetch.
func ForTarget(s config.Settings, target string) config.Settings {
	return scoped(s, Detect(s, false), target)
}

// scoped drops the chosen egress for targets it was configured to bypass. The
// table consulted is the one riding on that egress, never the machine's global
// one: otherwise a hand-typed proxy gets bypassed by a NO_PROXY the user never
// meant for it (#2).
func scoped(s config.Settings, info model.ProxyInfo, target string) config.Settings {
	out := apply(s, info)
	if out.Proxy != "" && matchBypass(info.Bypass, hostOf(target)) {
		out.Proxy = ""
	}
	// 境内站直连（用户 10-31 定的口径：「按直连的做，只不过如果延迟过高就走代理
	// 端口，所有代理都要考虑到」）。与上面那张绕过表**不是一回事**：绕过表说的是
	// "某个出口自己配置了绕过谁"，所以只跟随它来源的那个出口；这一条说的是**目标
	// 本身不需要出境**，因此对手填代理同样生效 —— 用户的 7897 正是手填的，只作用
	// 于系统探测到的出口等于这条规则对他毫无作用。
	// 回落时用的就是 Detect 选出的那个出口，而它的候选表本来就含手填/系统/环境
	// 变量/VPN/12 个本地端口，所以"所有代理都考虑到"是现成的，不用另造一套。
	// ⚠ 只在 auto_proxy=true 时走到这里（见 ytdlp.Resolved）；false 是"就照我填的
	// 来"，不覆盖他的明确选择。
	if out.Proxy != "" && info.DomesticDirect && domesticProbeFor(hostOf(target)) != "" {
		out.Proxy = ""
	}
	return out
}

func apply(s config.Settings, info model.ProxyInfo) config.Settings {
	// #34: an unverified round is silence, not a verdict. Wiping the hand-typed
	// address because three overseas targets did not answer turned a settings
	// value the user chose into a silent direct connection; the probe is only
	// auto-follow's opinion, and auto_proxy=false never asks for one.
	if info.Checked {
		s.Proxy = info.Proxy
	}
	return s
}

// ResetCache invalidates the detection cache (settings changed / recheck).
func ResetCache() {
	registry.mu.Lock()
	registry.values, registry.ts = nil, time.Time{}
	registry.mu.Unlock()
	mu.Lock()
	cachedTS = time.Time{}
	cachedKey = ""
	mu.Unlock()
	// 换代理/重检时把旧 Transport 连同空闲连接一起放掉，缓存表不再只增不减；
	// CloseIdleConnections 不打断活跃请求，已在途的连接各自完成后自行关闭。
	clientTransports.Range(func(k, v any) bool {
		clientTransports.Delete(k)
		if tr, ok := v.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
		return true
	})
}
