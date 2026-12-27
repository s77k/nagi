package douyin

// 抖音直播的**第二条路**：直接抓直播间 HTML，抠出页面内嵌的房间数据。
//
// 为什么要有这条路：第一条路（fetch.go 的 webcast/room/web/enter/ 接口）要
// a_bogus 签名，而那个签名移植后过不了抖音的验证 —— 接口回 200 但 body 是空的
// （Content-Length: 0），这是抖音拒签名的典型表现，不报错、直接给你空响应。
//
// 这条路**不需要任何签名**，一次 GET 就能拿到房间数据。代价是画质档位不如接口
// 路丰富（页面里只嵌了一个 web_stream_url，没有 hls_pull_url_map 那张表），
// 但能拿到一条能直接喂 ffmpeg 的流地址，比"完全录不了"强得多。
//
// 数据结构（2026-11-01 实测）：房间数据藏在 React Flight 的流式载荷里 ——
//   <script nonce="...">self.__pace_f.push([1,"2:[\"$\",\"$L3\",null,{ ... }]")</script>
// 里面是一整段**转义过的** JSON（引号写成 \"），房间在 roomStore.roomInfo.room。
// ⚠ 页面里 roomStore 会出现**两次**：第一次是空壳（roomInfo:{}），第二次才是
// 真数据。所以必须取最后一处，取第一处会得到空房间。

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"nagi/internal/proxy"
	"nagi/internal/uamap"
)

// FetchViaPage 走 HTML 路取一个抖音直播间的流。签名失败时的兜底，也是当前
// 更可靠的一条（不需要 a_bogus）。
func FetchViaPage(roomURL, proxyAddr, cookies string) (*LiveInfo, error) {
	rid, err := webRIDOf(roomURL, proxyAddr)
	if err != nil {
		return nil, err
	}
	body, err := getPage("https://live.douyin.com/"+rid, proxyAddr, cookieOf(cookies))
	if err != nil {
		return nil, err
	}
	return parseRoomPage(body, rid)
}

func getPage(u, proxyAddr, cookies string) ([]byte, error) {
	c, err := proxy.ClientFor(proxyAddr, reqTimeout)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	// UA 用本包那个签名绑定的 enterUA，**不是** uamap.Desktop("douyin")（那是
	// Firefox/115，yt-dlp 侧取抖音播放列表时发的）—— 同一站点两个身份，理由见
	// fetch.go 里 enterUA 的注释。语言头则统一收在 uamap 那张表里。
	req.Header.Set("User-Agent", enterUA)
	req.Header.Set("Accept-Language", uamap.AcceptLanguage("douyin"))
	if cookies != "" {
		req.Header.Set("Cookie", cookies)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("打不开直播间页面（%v）：检查网络能否访问抖音", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("读直播间页面失败：%v", err)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("抖音返回 HTTP Error %d", resp.StatusCode)
	}
	if len(body) < 4096 {
		// 正常的直播间页面在 900KB 上下；小到几 KB 说明拿到的不是页面
		// （多半是被风控挡到了验证页）。
		return nil, errors.New("抖音返回的不是一个直播间页面（只有几 KB）：可能被风控拦了，请在浏览器里打开一次直播间再试")
	}
	return body, nil
}

// parseRoomPage 从页面里抠出房间数据。
func parseRoomPage(body []byte, rid string) (*LiveInfo, error) {
	raw := extractEscapedObject(string(body), "roomStore")
	if raw == "" {
		// 页面结构变了，或者拿到的根本不是直播间页。
		return nil, errors.New("页面里没找到房间数据：抖音可能改了页面结构，或者这场直播的链接不对")
	}
	var store struct {
		RoomInfo struct {
			Room struct {
				Status int    `json:"status"`
				Title  string `json:"title"`
				// ⚠ 实测：开播时 stream_url 是**对象**（含完整画质表），
				// 未开播时是 null。所以它不是 string —— 拿它当字符串解析会在
				// 开播的直播间上直接报错。
				StreamURL streamURL `json:"stream_url"`
				// 兜底：只有一条地址的情况（web_stream_url 是单个 URL 字符串）。
				WebStreamURL string `json:"web_stream_url"`
			} `json:"room"`
			Anchor struct {
				Nickname string `json:"nickname"`
			} `json:"anchor"`
		} `json:"roomInfo"`
	}
	// raw 已是反转义后的标准 JSON（extractEscapedObject 的契约），这里直接解；
	// 再 unescape 一次会把串内合法的 \" 又吃掉一层。
	if err := json.Unmarshal([]byte(raw), &store); err != nil {
		return nil, fmt.Errorf("房间数据看不懂：%v", err)
	}
	room := store.RoomInfo.Room
	info := &LiveInfo{
		RoomID: rid,
		Anchor: store.RoomInfo.Anchor.Nickname,
		Title:  room.Title,
		IsLive: room.Status == 2, // 2 = 正在播；4 = 未开播
	}
	if !info.IsLive {
		return info, nil
	}
	// 优先用完整的画质表（跟接口路同一套解析，ORIGIN 原画也在里面）；
	// 拿不到整张表时退而求其次，用单个地址。
	originHLS, originFLV, codec := digOrigin(&room.StreamURL)
	info.Streams = mergeStreams(originHLS, originFLV, codec,
		room.StreamURL.HLSMap, room.StreamURL.FLVMap)
	if len(info.Streams) == 0 {
		if u := strings.TrimSpace(room.WebStreamURL); u != "" {
			info.Streams = []Stream{{Quality: "默认", URL: u, Protocol: protocolOf(u)}}
		}
	}
	if len(info.Streams) == 0 {
		// 在播却拿不到地址：多半是这种直播类型电脑端不给地址。
		return info, errors.New("主播在播，但页面里没有给流地址：这种直播类型可能不支持电脑端录制，用 App 分享链接再试")
	}
	return info, nil
}

// extractEscapedObject 从一段**转义过的** JSON 文本里，按键名抠出它对应的对象。
// 返回值是**反转义后的标准 JSON**（可直接喂 encoding/json），转义全程恰好发生
// 在这里这一次。
//
// 为什么不能直接用 encoding/json 全量解析：那段文本外层是 RSC 的流式格式
// （self.__pace_f.push([1,"2:[...]"])），不是合法 JSON，只能先抠出对象再做。
// 定位（键名匹配、首个 {）保持在转义域做 —— 那里的引号都写作 \"，键名才认得准。
// 括号配对则在反转义后的标准形态上做字符串感知扫描：串内的 { } 不算结构边界
// （哪怕不成对，比如标题里的 "x{yz"），串内的 \" 只是一个普通字符而不是界引号。
func extractEscapedObject(text, key string) string {
	pat := `\"` + key + `\":`
	i := strings.LastIndex(text, pat) // ⚠ 用最后一处：第一处是空壳
	if i < 0 {
		return ""
	}
	start := strings.Index(text[i:], "{")
	if start < 0 {
		return ""
	}
	start += i
	// 反转义一次到位：从 { 起到文本末尾这段就是真正的 JSON（尾部挂着 RSC 的
	// 收尾杂讯没关系，配平到深度归 0 为止，多余的部分不会被带出去）。
	u := unescapeJSON(text[start:])
	depth := 0
	inStr := false
	for j := 0; j < len(u); j++ {
		switch c := u[j]; {
		case inStr:
			if c == '\\' {
				j++ // 串内转义序列（\"、\\）整体跳过，别把界引号认错
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return u[:j+1]
			}
		}
	}
	return ""
}

// unescapeJSON 把页面里 \" 形式的转义还原成正常的 JSON。
// 只处理 \" 与 \\ 两种：RSC 载荷里主要就是这两类转义。
func unescapeJSON(s string) string {
	s = strings.ReplaceAll(s, `\\`, `\`)
	s = strings.ReplaceAll(s, `\"`, `"`)
	return s
}

func protocolOf(u string) string {
	if strings.Contains(u, ".m3u8") {
		return "hls"
	}
	return "flv"
}
