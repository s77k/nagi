// Package tiktok 取 TikTok 直播间的可用流地址表 —— 不经过任何签名算法。
//
// 为什么要有这个包：nagi 过去取 TikTok 全靠 yt-dlp 的抽取器，而那条路实测一直
// 录不了（internal/cookies 里 TikTok 那条标注就是这么写的）。参考项目
// DouyinLiveRecorder 的做法简单得多：GET 一次直播间页面，用正则从 HTML 里抠出
// 内嵌的 SIGI_STATE JSON，流地址就躺在里面 —— 不需要签名，也不需要专门的破解。
// 本包照着这条路移植。
//
// 三条容易丢、丢了就拿不到数据的细节：
//  1. 对 TikTok 必须走 HTTP/1.1（参考项目里显式 http2=False）。部分代理节点在
//     HTTP/2 下会被掐连接，表现为页面整体取不回来；
//  2. 请求要带 ttwid / msToken 这两个风控 cookie，否则取回来的是验证页而不是
//     直播页。登录态倒不是必需的；
//  3. LiveRoom…pull_data.stream_data 的值是**被 JSON 编码过一次的字符串**，要
//     二次解码；里面的 sdk_params 同理，还要第三次。
//
// 这个包刻意不依赖项目里的其他包（连 proxy / errorsx 都不 import）：它只认一个
// 代理地址字符串，自己建 transport，方便单独测，也避免把地铁线路图铺满整个项目。
// 唯一的例外是 internal/uamap —— 对外自报的身份要全站一处统一，而 uamap 是一张
// 零依赖的纯常量表，import 它不产生环，也不影响上面那两条。
package tiktok

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"nagi/internal/uamap"
)

const (
	liveRoomHost = "https://www.tiktok.com"

	maxAttempts = 3
	retryDelay  = time.Second
	// 总预算 15 秒（11-02 他拍板压下来的，原来是 45）：取流是"问一句就走"的操作，
	// 拿不到就该快点报错让人换节点，而不是让界面干等半分钟以为程序死了。
	// 单次超时 12 秒 < 总预算，所以一次慢请求还能跑完，第二次基本是给"快速失败"用的。
	requestBudget  = 15 * time.Second
	requestTimeout = 12 * time.Second
	maxPageBytes   = 8 << 20 // 直播页面实测 1 MB 上下，8 MB 足够且能挡住异常响应
	dialTimeout    = 10 * time.Second
)

// Stream 是一档画质对应的那条可直喂 ffmpeg 的流地址。
type Stream struct {
	Quality    string // 档位名：origin / uhd / hd / sd / ld，用页面给的 key
	URL        string // 已拼好 codec 参数
	Codec      string // h264 / h265
	Protocol   string // "hls" 或 "flv"
	Bitrate    int    // kbps，页面 sdk_params.vbitrate
	Resolution string // 形如 "1920x1080"
}

// LiveInfo 是一个直播间此刻的状态。
type LiveInfo struct {
	Anchor  string   // 主播名，形如 "昵称-uniqueId"
	IsLive  bool     // false = 房间存在、但没有在播
	Title   string   // 直播间标题
	Streams []Stream // 按画质从高到低；未开播时为空
}

var (
	// ErrGeoBlock：这个出口 IP 所在的地区被 TikTok 拒绝服务（换节点才能解决）。
	ErrGeoBlock = errors.New("地区被封锁")
	// ErrUnreachable：拿到的是个页面，但不是能解出直播数据的那一版
	// （代理不通、风控页、或页面结构变了）。
	ErrUnreachable = errors.New("取不到直播间数据")
	// ErrNotLive：房间存在，只是现在没在播。这不是故障，调用方按"空房间"处理即可。
	ErrNotLive = errors.New("未开播")
)

// Fetch 抓一次直播间页面并解出画质表。
//
// roomURL 接受形如 https://www.tiktok.com/@xxx/live 的链接（带不带 /live、
// 带不带尾巴参数都行）；短链会跟着重定向走。proxy 形如 socks5://127.0.0.1:1080
// 或 http://127.0.0.1:1080，空串表示本机直连 —— 中国大陆出口必须给代理，否则必然
// 失败。cookies 是完整的 Cookie 请求头串；留空则用包内自带的风控 cookie（够拿页面，
// 不保证能过所有风控）。
//
// 返回值约定：出错时 info 也可能非 nil（未开播时主播名已经拿到了），调用方可以只看
// info.IsLive，也可以只看 error —— 两者说的是同一件事。
func Fetch(roomURL, proxy, cookies string) (*LiveInfo, error) {
	target, err := roomURLOf(roomURL)
	if err != nil {
		return nil, err
	}
	client, err := newClient(proxy)
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()

	cookie := strings.TrimSpace(cookies)
	if cookie == "" {
		cookie = defaultCookie
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestBudget)
	defer cancel()

	var last error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			time.Sleep(retryDelay)
		}
		body, status, err := get(ctx, client, target, cookie)
		if err != nil {
			last = err
			continue
		}
		// 地区封锁必须**第一眼就认出来**：这种页再重试也是同一张，多等两秒只是
		// 让人以为还在连。参考项目也是把它放在重试逻辑之前。
		if sentence, blocked := geoNotice(body); blocked {
			return nil, geoBlockErr(sentence)
		}
		state, ok := extractState(body)
		if !ok {
			last = unreachableErr(status, body)
			continue
		}
		info, err := parseRoom(state)
		if err != nil {
			return nil, err
		}
		if !info.IsLive {
			return info, fmt.Errorf("%w：%s 的直播间现在没在播 —— 直播只在开播期间能录，等开播后再贴一次链接",
				ErrNotLive, info.Anchor)
		}
		return info, nil
	}
	if last == nil {
		last = ErrUnreachable
	}
	return nil, last
}

// newClient 建一个只走 HTTP/1.1 的客户端。
//
// 禁用 HTTP/2 用的是 net/http 文档写明的方式：给 TLSNextProto 一个**非 nil 的空
// map**。只在 tls.Config 里删掉 h2 是不够的 —— 那样 nextProto 那套默认逻辑仍会
// 在 ALPN 里补上 h2。ForceAttemptHTTP2 也一并置 false，双保险，将来有人改这一行的
// 时候至少要同时动两个地方。
//
// socks5 不需要自己实现握手：net/http 的 transport 原生认 socks5 / socks5h 的代理
// URL（client_transport 里按 scheme 分派），所以这里三种协议都只是一个 Proxy 函数。
func newClient(proxy string) (*http.Client, error) {
	tr := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: dialTimeout}).DialContext,
		TLSHandshakeTimeout: dialTimeout,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:   false,
		TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	raw := strings.TrimSpace(proxy)
	if raw != "" {
		if !strings.Contains(raw, "://") {
			// 代理输入框里最常见的是 "127.0.0.1:7890" 这种裸地址（项目的
			// config.NormalizeProxy 会补 scheme，但这个包不依赖它），当成 http 处理。
			raw = "http://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return nil, fmt.Errorf("代理地址看不懂：%s —— 期望形如 socks5://127.0.0.1:1080 或 http://127.0.0.1:1080", proxy)
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "socks5", "socks5h":
			tr.Proxy = http.ProxyURL(u)
		case "socks4", "socks4a", "socks":
			return nil, fmt.Errorf("暂不支持 %s 代理 —— 请改用 socks5 或 http 代理", u.Scheme)
		default:
			return nil, fmt.Errorf("不认识的代理协议：%s —— 只支持 http、https、socks5", u.Scheme)
		}
	}
	return &http.Client{Transport: tr, Timeout: requestTimeout}, nil
}

// get 发一次 GET，返回整页正文与状态码。状态码不在这里判错：401/403 的响应体里
// 也可能写着地区封锁，要让上层先看一眼内容。
func get(ctx context.Context, client *http.Client, rawURL, cookie string) (string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, err
	}
	// 身份串收在 internal/uamap 一处：Desktop("tiktok") 就是本包原先自己硬编码的
	// 那串 Firefox/124（逐字节相同 —— 参考项目用的就是它）。换 UA 会让 TikTok 返回
	// 另一种版面，尤其移动端 UA 会把人打到 App 引导页，所以**值**不能动，只是搬了个家。
	req.Header.Set("User-Agent", uamap.Desktop("tiktok"))
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	// 同样是 uamap 那张表：AcceptLanguage("tiktok") == 原先写在这行的字面量。
	req.Header.Set("Accept-Language", uamap.AcceptLanguage("tiktok"))
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("抖音/TikTok 请求没发成（%w）—— 检查代理软件在不在跑、节点能不能连", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	return string(raw), resp.StatusCode, nil
}

// geoMarker 是 TikTok 对被封锁地区的说明页里那句固定文案。参考项目就是拿它当判据的。
const geoMarker = "We regret to inform you that we have discontinued operating TikTok"

// geoNoticeRE 把页面上那句话本身抠出来给人看 —— 用户看到的是 TikTok 的原话，
// 比我们替他总结一句"地区不支持"更容易判断该换哪个节点。
var geoNoticeRE = regexp.MustCompile(`<p>\n\s+(We regret to inform you that we have discontinu.*?)\.\n\s+</p>`)

// geoNotice 判定是不是地区封锁页，并回给用户看的那句话。
func geoNotice(page string) (string, bool) {
	if !strings.Contains(page, geoMarker) {
		return "", false
	}
	if m := geoNoticeRE.FindStringSubmatch(page); len(m) > 1 {
		return collapseSpaces(m[1]) + ".", true
	}
	// 抠不出整句也照样算封锁：marker 本身已经证明命中了那张说明页。
	return geoMarker + ".", true
}

func geoBlockErr(sentence string) error {
	msg := "这个出口 IP 所在的地区访问不了 TikTok"
	if sentence != "" {
		msg += "（页面原话：" + sentence + "）"
	}
	return fmt.Errorf("%w：%s —— 换一个地区的节点再试；登录态解决不了这个问题，地区是出口 IP 决定的",
		ErrGeoBlock, msg)
}

// unreachableErr 解释"拿到了页面但没有直播数据"。分三种情况给三种建议，别一律推给
// 网友说"检查网络"：HTTP 状态码摆在那儿的时候，多半不是网络的问题。
func unreachableErr(status int, page string) error {
	switch {
	case strings.Contains(page, "UNEXPECTED_EOF_WHILE_READING"):
		// 参考项目对这一句是重试的（我们再退一步：重试也失败后，给出这条）。
		return fmt.Errorf("%w：代理在 TLS 握手中途把连接掐断了 —— 换一条节点；或在代理客户端里把 %s 改为直连（不是代理端口写错）",
			ErrUnreachable, liveRoomHost)
	case status == http.StatusForbidden, status == http.StatusTooManyRequests, status == http.StatusUnauthorized:
		return fmt.Errorf("%w：TikTok 返回 HTTP Error %d —— 多半是风控：到设置页导入 TikTok 的 cookies.txt 再试，或换个出口 IP",
			ErrUnreachable, status)
	case status < 200 || status >= 400:
		return fmt.Errorf("%w：TikTok 返回 HTTP Error %d —— 检查代理节点能否打开 %s",
			ErrUnreachable, status, liveRoomHost)
	default:
		return fmt.Errorf("%w：页面里没有找到直播间数据（HTTP %d） —— 检查网络能否正常访问 TikTok；若页面要求验证/登录，先导入 %s 的 cookies.txt",
			ErrUnreachable, status, liveRoomHost)
	}
}

// collapseSpaces 把换行与连续空白并成一个空格，页面抠出来的句子才不会带一坨缩进。
func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// roomURLOf 把各种粘贴形式统一成规范的直播间地址。
//
// 认得出 @用户名 就重拼成规范的 https://www.tiktok.com/@用户名/live；认不出来
// （比如 vm.tiktok.com 短链）原样发出去 —— Go 的 client 自己会跟重定向，落到哪一页
// 就解析哪一页。
//
// ⚠ 形状收缩（11-09）：自研通路现在只认 /live 形状（nativelive.go 的
// tiktokLive 用 errorsx.IsLiveURL 设了闸），/video/、/photo/ 等点播形状从这条
// 路改写后交回 yt-dlp；vm.tiktok.com 短链也因此不再进自研路（先解析重定向再
// 分发的机械有意不做）。本函数的改写行为不变，只为这个入口的调用方服务。
func roomURLOf(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("链接是空的 —— 贴一个形如 %s/@用户名/live 的直播间地址", liveRoomHost)
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("链接看不懂：%s —— 贴一个形如 %s/@用户名/live 的直播间地址", raw, liveRoomHost)
	}
	host := strings.ToLower(u.Hostname())
	if host != "tiktok.com" && !strings.HasSuffix(host, ".tiktok.com") {
		return "", fmt.Errorf("这不是一个 TikTok 链接：%s —— 期望形如 %s/@用户名/live", raw, liveRoomHost)
	}
	handle := tiktokHandle(u.Path)
	if handle == "" {
		return raw, nil
	}
	return liveRoomHost + "/@" + handle + "/live", nil
}

// tiktokHandle 取路径里 "@用户名" 这一段（/@xxx/live、/@xxx 都算）。
func tiktokHandle(path string) string {
	for _, seg := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if !strings.HasPrefix(seg, "@") {
			continue
		}
		handle := strings.TrimSpace(seg[1:])
		if handle == "" {
			return ""
		}
		if i := strings.IndexAny(handle, "?#"); i >= 0 {
			handle = handle[:i]
		}
		return handle
	}
	return ""
}
