package douyin

// 抖音直播取流。逐句对照参考实现 DouyinLiveRecorder/src/spider.py 的
// get_douyin_web_stream_data（163 行起）与 src/stream.py 的画质组织。
//
// 为什么要有这一条路：我们以前对抖音直播**全押 yt-dlp 的抽取器**，那个抽取器
// 被抖音的挑战页一挡就全线挂掉（10-31 实测），等于抖音直播完全不可用。这条路
// 直接问抖音自己的 web 接口，绕开 yt-dlp。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"nagi/internal/proxy"
	"nagi/internal/uamap"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// enterUA 必须与签名用的 UA **完全一致** —— a_bogus 是把 UA 混进摘要里的，
// 这里换一个字符串，签出来的值就跟不上请求，抖音直接不认（参考实现也是签名与
// 请求共用同一个常量）。它同时是三个出口发出去的那一个头：接口路 get、页面路
// getPage（page.go）、短链跳转 resolveRedirect。改这一个就是改那三处的请求 +
// 那一份签名。
//
// ⚠ 这一条**刻意不搬进 internal/uamap**：uamap.Desktop("douyin") 给的是
// Firefox/115（参考实现的网页风控那一套，yt-dlp 侧取抖音播放列表时发的就是它，
// 见 internal/ytdlp/ytdlp.go 的 fetchPlaylist），而这里是 QQBrowser/116，而且
// 这一个被 abogus.go 的 uaSum（SM3(RC4(UA))）绑死。同一个站点于是有两个身份，
// 谁都不是"更新的那个"：把它们合并 —— 无论往哪个方向 —— 都会立刻改掉真正发出去
// 的字节（签名路是直接把 a_bogus 作废）。逐处用真链接复验之前，两个都留在这儿，
// 各自写清自己是谁。
const enterUA = "Mozilla/5.0 (Windows NT 10.0; WOW64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/116.0.5845.97 Safari/537.36 Core/1.116.567.400 QQBrowser/19.7.6764.400"

// defaultCookie 是参考实现内置的兜底 cookie。抖音 web 接口需要一个 ttwid 才能
// 拿到正常的房间数据；调用方可以传自己的 cookie 覆盖它（登录态更好）。
const defaultCookie = "ttwid=1%7C2iDIYVmjzMcpZ20fcaFde0VghXAA3NaNXE_SLR68IyE%7C1761045455%7Cab35197d5cfb21df6cbb2fa7ef1c9262206b062c315b9d04da746d0b37dfbc7d"

// 接口地址与固定参数，照抄参考实现 —— 这些是抖音端认的字面量，不是我们选的。
// reqTimeout 单次请求的耐心。直播取流是"问一句就走"的操作，卡住十几秒人就会
// 以为程序死了 —— 宁可早早报错让人重试。
const reqTimeout = 15 * time.Second

const enterAPI = "https://live.douyin.com/webcast/room/web/enter/"

type Stream struct {
	Quality  string // 档位名：ORIGIN / OD / BD / UHD / HD / SD / LD
	URL      string // 可直接喂 ffmpeg 的流地址（ORIGIN 档已带 &codec=）
	Codec    string // h264 / h265，来自 sdk_params 的 VCodec
	Protocol string // "hls" 或 "flv"
}

type LiveInfo struct {
	RoomID  string
	Anchor  string
	Title   string
	IsLive  bool
	Streams []Stream // 按画质从高到低
}

// Fetch 取一个抖音直播间的流地址。
//
// ⚠ 走哪条路是有实测依据的（2026-11-01）：
//  1. HTML 路（page.go）—— 抓直播间页面抠内嵌数据，**不需要签名**，
//     实测拿到 4 档真实 HLS 地址。当前默认走这条。
//  2. 接口路（FetchViaAPI）—— webcast/room/web/enter/ 要 a_bogus 签名，
//     我们移植的签名过不了验证（回 200 但 Content-Length: 0，是拒签名的
//     典型表现），所以只在 HTML 路拿不到结果时兜底试一次。
//
// proxy 形如 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080，空串表示直连
// （抖音在国内可直连）。cookies 为空时用内置兜底的那串。
func Fetch(roomURL, proxyAddr, cookies string) (*LiveInfo, error) {
	info, err := FetchViaPage(roomURL, proxyAddr, cookies)
	if err == nil && (len(info.Streams) > 0 || !info.IsLive) {
		return info, nil // 拿到了流，或已明确判为未开播
	}
	pageErr := err
	if api, apiErr := FetchViaAPI(roomURL, proxyAddr, cookies); apiErr == nil {
		return api, nil
	}
	// 页面路判「在播但没流地址」时不能把 info 原样交回：nil err + 零档位会让
	// 上层拼出假预览入队录制。错误必须透传，让人看到真原因。
	if pageErr != nil {
		return nil, pageErr
	}
	return nil, errors.New("判为在播但页面没给流地址")
}

// FetchViaAPI 接口路（要 a_bogus 签名）。签名目前过不了验证，所以只在 HTML 路
// 失败时兜底。签名修好后可以把它换成主路。
func FetchViaAPI(roomURL, proxyAddr, cookies string) (*LiveInfo, error) {
	rid, err := webRIDOf(roomURL, proxyAddr)
	if err != nil {
		return nil, err
	}
	raw, err := get(enterURL(rid), proxyAddr, cookieOf(cookies))
	if err != nil {
		return nil, err
	}
	return parseRoom(raw, rid)
}

// webRIDOf 从各种形态的链接里取出 web_rid。
//
// 直播间页 live.douyin.com/<rid> 直接取路径末段；分享短链 v.douyin.com/<code>
// 要跟着跳转走到最终地址 —— 短链本身不含 rid，只有跳过去才拿得到。
func webRIDOf(pageURL, proxyAddr string) (string, error) {
	u := strings.TrimSpace(pageURL)
	if u == "" {
		return "", errors.New("链接是空的")
	}
	if i := strings.Index(u, "live.douyin.com/"); i >= 0 {
		tail := strings.TrimSuffix(strings.SplitN(u[i+len("live.douyin.com/"):], "?", 2)[0], "/")
		if tail == "" {
			return "", errors.New("链接里没有直播间号：请在抖音里打开直播间，复制地址栏那个以 live.douyin.com/ 开头的链接")
		}
		return tail, nil
	}
	// 短链 / 主页：跳一次拿最终地址。主页（/user/...）拿到的是 sec_user_id 而非
	// web_rid，那条路要 app 端接口，这里先给明确的人话提示，别让人干等。
	final, err := resolveRedirect(u, proxyAddr)
	if err != nil {
		return "", err
	}
	if i := strings.Index(final, "live.douyin.com/"); i >= 0 {
		tail := strings.TrimSuffix(strings.SplitN(final[i+len("live.douyin.com/"):], "?", 2)[0], "/")
		if tail != "" {
			return tail, nil
		}
	}
	if strings.Contains(final, "/user/") || strings.Contains(u, "/user/") {
		return "", errors.New("这是主播主页，不是直播间链接：主播开播后再从直播间里复制链接（主页只能拿到用户 id，取不到直播流）")
	}
	return "", fmt.Errorf("认不出这是抖音直播间链接（最终跳到了 %s）：请复制直播间地址栏的链接", final)
}

func resolveRedirect(u, proxyAddr string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", enterUA)
	c, err := proxy.ClientFor(proxyAddr, reqTimeout)
	if err != nil {
		return "", err
	}
	// 自己看 Location，不让它一路跟到底 —— 我们要的是"最终落在哪个地址"，
	// 而不是把内容抓回来。
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("打不开这个链接（%v）：检查网络能否访问抖音", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if loc := resp.Header.Get("Location"); loc != "" {
		if abs, err := resp.Request.URL.Parse(loc); err == nil {
			return abs.String(), nil
		}
		return loc, nil
	}
	return u, nil
}

// enterURL 拼出带 a_bogus 的接口地址。
//
// ⚠ 顺序不能变：先按参考实现的字典序拼好参数、urlencode 成 query，再拿**这串
// query** 去签名，最后把签名追加到末尾。抖音端是按收到的 query 重算一遍来验的，
// 参数顺序或编码差一点就对不上。
func enterURL(rid string) string {
	q := url.Values{
		"aid":              {"6383"},
		"app_name":         {"douyin_web"},
		"live_id":          {"1"},
		"device_platform":  {"web"},
		"language":         {"zh-CN"},
		"browser_language": {"zh-CN"},
		"browser_platform": {"Win32"},
		"browser_name":     {"Chrome"},
		"browser_version":  {"116.0.0.0"},
		"web_rid":          {rid},
		"msToken":          {""},
	}.Encode()
	return enterAPI + "?" + q + "&a_bogus=" + ABogus(q, enterUA)
}

func cookieOf(cookies string) string {
	if strings.TrimSpace(cookies) != "" {
		return strings.TrimSpace(cookies)
	}
	return defaultCookie
}

func get(api, proxyAddr, cookies string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, api, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", enterUA)
	req.Header.Set("Referer", "https://live.douyin.com/")
	req.Header.Set("Accept-Language", uamap.AcceptLanguage("douyin"))
	req.Header.Set("Cookie", cookies)
	c, err := proxy.ClientFor(proxyAddr, reqTimeout)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("取不到直播间信息（%v）：检查网络能否访问抖音", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("读直播间信息失败：%v", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("抖音返回 HTTP Error %d：可能被风控拦了，换一个网络或稍后再试", resp.StatusCode)
	}
	return body, nil
}

// streamURL 是房间里的流地址结构，接口路与 HTML 路共用。
//
// ⚠ 实测（2026-11-01）：直播间页面里 room.stream_url **在开播时是个对象**，
// 未开播时是 null。也就是说 HTML 那条路同样能拿到完整的画质表（不止一条地址），
// 所以两条路共用这一个结构。
type streamURL struct {
	HLSMap   map[string]string `json:"hls_pull_url_map"`
	FLVMap   map[string]string `json:"flv_pull_url"`
	LiveCore struct {
		PullData struct {
			StreamData string `json:"stream_data"`
		} `json:"pull_data"`
	} `json:"live_core_sdk_data"`
	PullDatas map[string]struct {
		StreamData string `json:"stream_data"`
	} `json:"pull_datas"`
}

// parseRoom 解析接口响应。结构对照参考实现：外层 data.data[0] 是房间，
// data.user.nickname 是主播名。
func parseRoom(body []byte, rid string) (*LiveInfo, error) {
	var env struct {
		Data struct {
			Data []json.RawMessage `json:"data"`
			User struct {
				Nickname string `json:"nickname"`
			} `json:"user"`
		} `json:"data"`
		StatusCode int    `json:"status_code"`
		Message    string `json:"message"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		// 拿到的多半是挑战页 HTML 而不是 JSON —— 这时候说"被风控了"比说
		// "JSON 解析失败"有用得多。
		if strings.HasPrefix(strings.TrimSpace(string(body)), "<") {
			return nil, errors.New("抖音没有返回可用的直播数据（拿到的是网页）：多半被风控拦了，请在浏览器里打开一次直播间、或在设置里导入抖音的 cookies")
		}
		return nil, fmt.Errorf("抖音返回的数据看不懂：%v", err)
	}
	if len(env.Data.Data) == 0 {
		if env.Message != "" {
			return nil, fmt.Errorf("抖音说：%s", env.Message)
		}
		return nil, errors.New("抖音没返回房间信息：直播间号可能不对，或这场直播已结束")
	}

	var room struct {
		Status    int       `json:"status"`
		Title     string    `json:"title"`
		StreamURL streamURL `json:"stream_url"`
	}
	if err := json.Unmarshal(env.Data.Data[0], &room); err != nil {
		return nil, fmt.Errorf("房间信息看不懂：%v", err)
	}

	info := &LiveInfo{RoomID: rid, Anchor: env.Data.User.Nickname, Title: room.Title}
	// status 2 = 正在播。参考实现用 4 判未开播；这里只认 2 为在播，其余一律
	// 按"没在播"处理 —— 宁可让人手动重试，也别拿一个空流地址去录。
	info.IsLive = room.Status == 2
	if !info.IsLive {
		return info, nil
	}
	if env.Data.User.Nickname == "" && room.StreamURL.HLSMap == nil && room.StreamURL.FLVMap == nil {
		return info, errors.New("这场直播的类型电脑端不支持：请用抖音 App 打开直播间，点分享复制链接再试")
	}

	// ORIGIN（原画）**不在** hls_pull_url_map / flv_pull_url 这两个表里，只能从
	// live_core_sdk_data 里单独挖 —— 这是参考实现特意处理的一步，漏了就永远
	// 拿不到最高画质。
	originHLS, originFLV, codec := digOrigin(&room.StreamURL)
	info.Streams = mergeStreams(originHLS, originFLV, codec,
		room.StreamURL.HLSMap, room.StreamURL.FLVMap)
	if len(info.Streams) == 0 {
		return info, errors.New("拿到了直播信息但里面没有流地址：可能触发了风控，换网络或稍后再试")
	}
	return info, nil
}

// digOrigin 从 live_core_sdk_data 里挖原画。返回 hls / flv / codec。
//
// 参考实现有个细节：如果响应里带了 pull_datas，要用它第一个元素的 stream_data，
// 而不是 live_core_sdk_data.pull_data.stream_data —— 两者结构相同但前者更新。
// 挖出来还要从 main.sdk_params 里取 VCodec 拼到 URL 上，否则拉下来解不出画面。
func digOrigin(su *streamURL) (string, string, string) {
	raw := ""
	if len(su.PullDatas) > 0 {
		for _, v := range su.PullDatas { // map 无序，但结构相同，取任意一个即可
			raw = v.StreamData
			break
		}
	}
	if raw == "" {
		raw = su.LiveCore.PullData.StreamData
	}
	if raw == "" {
		return "", "", ""
	}
	var wrap struct {
		Data map[string]struct {
			Main struct {
				HLS       string `json:"hls"`
				FLV       string `json:"flv"`
				SDKParams string `json:"sdk_params"`
			} `json:"main"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &wrap); err != nil {
		return "", "", ""
	}
	og, ok := wrap.Data["origin"]
	if !ok {
		return "", "", ""
	}
	codec := ""
	if og.Main.SDKParams != "" {
		var p struct {
			VCodec string `json:"VCodec"`
		}
		if err := json.Unmarshal([]byte(og.Main.SDKParams), &p); err == nil {
			codec = p.VCodec
		}
	}
	return withCodec(og.Main.HLS, codec), withCodec(og.Main.FLV, codec), codec
}

// withCodec 给原画地址补 codec。参考实现是直接拼 "&codec=" —— 实测抖音的原画
// 地址都带 query，所以用 &；万一不带就退化成 ?，两种都对。
func withCodec(u, codec string) string {
	if u == "" || codec == "" {
		return u
	}
	if strings.Contains(u, "?") {
		return u + "&codec=" + codec
	}
	return u + "?codec=" + codec
}

// qualityRank 决定档位顺序，列在前面的优先；表里没有的档位排最后。
//
// ⚠ 两套命名要都覆盖：接口版用 ORIGIN/OD/BD/UHD/HD/SD/LD，而**直播间页面里
// 用的是另一套**（2026-11-01 实测拿到 FULL_HD1 / HD1 / SD2 / SD1，其中
// FULL_HD1 的地址里是 _or4，即原画）。只写接口版那套的话，最高的 FULL_HD1
// 会因为"表里没有"被排到最后 —— 默认选档反而选成最低画质。
var qualityRank = []string{
	"ORIGIN", "FULL_HD1", "OD", "BD", "UHD", "HD1", "HD", "SD2", "SD", "SD1", "LD",
}

func rankOf(q string) int {
	for i, k := range qualityRank {
		if k == q {
			return i
		}
	}
	return len(qualityRank)
}

// mergeStreams 把原画与各档合成一张表，按画质从高到低。
//
// HLS 优先（TS 分片在断连时比 FLV 好接）；同档位 HLS 缺席才用 FLV。
func mergeStreams(originHLS, originFLV, codec string, hls, flv map[string]string) []Stream {
	keys := map[string]bool{}
	for k := range hls {
		keys[k] = true
	}
	for k := range flv {
		keys[k] = true
	}
	var list []Stream
	for k := range keys {
		u, proto := hls[k], "hls"
		if u == "" {
			u, proto = flv[k], "flv"
		}
		if u == "" {
			continue
		}
		list = append(list, Stream{Quality: k, URL: u, Protocol: proto})
	}
	// 原画也进同一张表一起排（它的 rank 是 0，自然落在最前）——
	// ⚠ 别把它单独钉在 index 0：HTML 那条路挖不到 ORIGIN（页面数据里没有
	// live_core_sdk_data），钉住的话 index 0 就被一个任意档位占着不动了，
	// 实测出现过"SD2 排在第一档"这种结果。
	if originHLS != "" {
		list = append(list, Stream{Quality: "ORIGIN", URL: originHLS, Codec: codec, Protocol: "hls"})
	} else if originFLV != "" {
		list = append(list, Stream{Quality: "ORIGIN", URL: originFLV, Codec: codec, Protocol: "flv"})
	}
	// 统一按 rank 插入排序（j > 0：整个表都参与，包括第 0 位）
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && rankOf(list[j].Quality) < rankOf(list[j-1].Quality); j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
	return list
}
