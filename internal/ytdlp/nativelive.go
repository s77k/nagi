package ytdlp

// 自研直播取流的接线点（§21.12 ①）。
//
// 为什么排在 yt-dlp 前面：抖音的抽取器被挑战页挡死（§11 判死），TikTok 那条也没
// 跑通；而这两个站点自己直播间页面上就写着流地址，抠出来直接喂 ffmpeg 是目前唯一
// 走得通的路。internal/douyin 与 internal/tiktok 两个包在 11-02 之前一直是零引用
// 的孤岛 —— 接在这里，它们才真的参与录制。
//
// ⚠ 回落的次数是钉死的，不会循环（用户 11-02 拍的：要回落，但要限定次数）：
// 自研问 **一次** → 拿不到才把同一条链接交给 yt-dlp 老路 **一次** → 两条都失败就
// 报错返回，本轮不回头。一场直播反复重试的次数仍然只由设置里的 retries 那一个数
// 管（配合 21.7 的连败退避 3s→60s 封顶），这里不新增任何循环、也不新增任何计时器。
//
// 「未开播」和「地区被封」不回落到 yt-dlp：前者是站点亲口告诉我们的状态，后者是
// 出口环境问题，再敲一次 yt-dlp 的门只会多等十几秒并给出同一句错。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/douyin"
	"nagi/internal/errorsx"
	"nagi/internal/gating"
	"nagi/internal/model"
	"nagi/internal/proc"
	"nagi/internal/textutil"
	"nagi/internal/tiktok"
)

// nativeStream 是两个取流包共同的最小形态，用来把 douyin/tiktok 各自的 Stream
// 折成一份，省得下面建预览卡片的代码写两遍。
type nativeStream struct {
	Quality    string // 站点自己的档位名
	Label      string // 给人看的档位名
	URL        string
	Codec      string
	Protocol   string // hls / flv
	Height     int    // 猜不出来时 0
	Resolution string // 站点原样给的分辨率，优先用它
}

// 两个取流入口做成包内变量，只为能被测试钉住"自研通路一条链接问几次"——
// 用户 11-02 要的是"回落要有，但限定次数、不许无限循环"，这句话光靠读代码不算
// 验过。生产路径不会被替换。
var (
	fetchDouyin = douyin.Fetch
	fetchTiktok = tiktok.Fetch
)

// nativeLive 试着用自研通路解析一条直播链接。
// 返回 (preview, nil) = 取到了；(nil, nil) = 这条链接轮不到自研通路，直接走 yt-dlp；
// (nil, fail) = 自研问过了且有结论（失败、或未开播）。
func nativeLive(target string, s config.Settings) (*model.Preview, *model.ProbeError) {
	switch cookies.SiteOf(target) {
	case "douyin":
		return douyinLive(target, s)
	case "tiktok":
		return tiktokLive(target, s)
	case "twitter":
		return xSpaceLive(target, s)
	}
	return nil, nil
}

func douyinLive(target string, s config.Settings) (*model.Preview, *model.ProbeError) {
	const site = "douyin"
	// 只有直播间页有自研通路；抖音的点播（/video/<id>）仍然只认 yt-dlp —— 自研
	// 那两条路挖的都是直播间的表，拿它冒充点播能力等于撒谎。
	if !strings.Contains(strings.ToLower(target), "live.douyin.com/") {
		return nil, nil
	}
	info, err := fetchDouyin(target, Resolved(s, target).Proxy, cookies.Header(site, target))
	if err != nil {
		return nil, nativeFail(err, "")
	}
	if info == nil || !info.IsLive {
		return nil, verdict("live_idle", "")
	}
	streams := make([]nativeStream, 0, len(info.Streams))
	for _, st := range info.Streams {
		streams = append(streams, nativeStream{
			Quality: st.Quality, Label: qualityLabel(st.Quality),
			URL: st.URL, Codec: st.Codec, Protocol: st.Protocol,
			Height: qualityHeight(st.Quality),
		})
	}
	return nativePreview(site, target, info.RoomID, info.Anchor, info.Title, streams), nil
}

func tiktokLive(target string, s config.Settings) (*model.Preview, *model.ProbeError) {
	const site = "tiktok"
	// 只有直播间页有自研通路；/video/、/photo/ 会被 roomURLOf 改写成 /live，
	// 把点播劫持成"等开播"甚至录下整个直播间。判据与 errorsx.IsLiveURL 同源。
	// ⚠ 必须先抹掉尾部斜杠：IsLiveURL 按 HasSuffix("/live") 认房间，
	// @user/live/ 今天能进这条路，闸不抹斜杠就把这条活路砍了。
	if !errorsx.IsLiveURL(strings.TrimRight(strings.TrimSpace(target), "/")) {
		return nil, nil
	}
	info, err := fetchTiktok(target, Resolved(s, target).Proxy, cookies.Header(site, target))
	if err != nil {
		return nil, tiktokFail(err)
	}
	if info == nil || !info.IsLive {
		return nil, verdict("live_idle", "")
	}
	streams := make([]nativeStream, 0, len(info.Streams))
	for _, st := range info.Streams {
		// 高度以页面给的分辨率为准，它没给才退回按档位名猜的那个数。
		h := heightOfResolution(st.Resolution)
		if h == 0 {
			h = qualityHeight(st.Quality)
		}
		streams = append(streams, nativeStream{
			Quality: st.Quality, Label: qualityLabel(st.Quality),
			URL: st.URL, Codec: st.Codec, Protocol: st.Protocol,
			Height: h, Resolution: st.Resolution,
		})
	}
	// TikTok 的 LiveInfo 没给房间号，ExternalID 留空让 engine.Add 按链接自己推
	// （engine.go 里那条兜底就是为这种调用准备的）。
	return nativePreview(site, target, "", info.Anchor, info.Title, streams), nil
}

// ---------------------------------------------------------------------------
// X (Twitter) Spaces：音频直播 / 回放的自研取流
//
// 为什么不能交给 yt-dlp（11-13 实测，链接 1mdrEyrzjRKokb）：
//   ① **真因**：yt-dlp 2026.10.26 的 TwitterSpacesIE._VALID_URL 写的是
//      `i/spaces/(?P<id>[0-9a-zA-Z]{13})`，长度写死 13 位且末尾没有锚点。这条
//      Space 的 id 是 **14 位**，于是被截成 `1mdrEyrzjRKok`（报错里那串就是它），
//      查了个不存在的 Space。实测两个 id 打同一个 GraphQL：14 位回完整 metadata，
//      13 位回的 audioSpace 只剩 `is_subscribed` —— yt-dlp 取 `space['metadata']`
//      就抛 KeyError('metadata')。和网络、cookie、yt-dlp 版本都无关（打包版与
//      上游 master 这段逐字相同，升级也修不了）。
//   ② 就算 id 对了也还有一关：yt-dlp 的 TwitterBaseIE._API_BASE 写死
//      https://api.x.com/1.1/，取流那一步打的是
//      api.x.com/1.1/live_video_stream/status/<media_key> —— 这个域在当前出口
//      实测 HTTP 000（连不上），而同一接口的 x.com/i/api/1.1/... 是通的且能返回
//      m3u8。这一条改不了 yt-dlp 的常量，只能自己取。
//
// 所以这里把两步都放在 x.com 域上做完：AudioSpaceById → media_key →
// live_video_stream/status → HLS 清单，然后把清单交给现成的 ffmpeg 直吃通路
// （nativePreview 已经会填好 Manifest + SplitTracks，见下面的注释）。
// 正在播的 Space 会持续录到「结束并保存」，已结束但有回放的会把回放完整录完。
// ---------------------------------------------------------------------------

const (
	xSpaceGraphQL = "https://x.com/i/api/graphql/HPEisOmj1epUNLCWTYhUWw/AudioSpaceById"
	xSpaceStatus  = "https://x.com/i/api/1.1/live_video_stream/status/"
	// X 网页端公开的 bearer token，与 yt-dlp TwitterBaseIE._AUTH 同一串。
	xSpaceBearer = "AAAAAAAAAAAAAAAAAAAAANRILgAAAAAAnNwIzUejRCOuH5E6I8xnZz4puTs%3D1Zv7ttfk8LF81IUq16cHjhLTvJu4FA33AGWWjCpTnA"
	// 逐项抄自 yt-dlp 2026.10.26 TwitterSpacesIE._build_graphql_query。
	xSpaceFeatures = `{"dont_mention_me_view_api_enabled":true,"interactive_text_enabled":true,"responsive_web_edit_tweet_api_enabled":true,"responsive_web_enhance_cards_enabled":true,"responsive_web_uc_gql_enabled":true,"spaces_2022_h2_clipping":true,"spaces_2022_h2_spaces_communities":false,"standardized_nudges_misinfo":true,"tweet_with_visibility_results_prefer_gql_limited_actions_policy_enabled":false,"vibe_api_enabled":true}`
	xSpaceAdvice   = "核对 Space 链接是否完整（id 不能缺位）；在浏览器里确认能播放，重新导出 X 的 cookies.txt（要带 auth_token 与 ct0）并导入；仍不行就换出口节点"
)

var (
	// 与 fetchDouyin / fetchTiktok 同款，只为让测试能替换掉真实网络。
	fetchXSpace = fetchXSpaceViaCurl
	// ⚠ 不能照抄 yt-dlp 的 {13}：X 新一点的 Space id 有 14 位，写死 13 会把末位
	// 吞掉（见上面 ①）。上限留到 20 是为了不把 /i/spaces/ 后面任意路径都当房间。
	reXSpacePath        = regexp.MustCompile(`^/i/spaces/([0-9A-Za-z]{13,20})(?:/|$)`)
	errXSpaceNotStarted = errors.New("Twitter Space not started yet")
	// X 亲口给的两句内容判词（16 轮 W4）：查不到（已删/私密/要登录）与已结束且
	// 无回放。都是终局 —— yt-dlp 读的是同一份 metadata，回落再敲一次门不会变。
	errXSpaceUnavailable = errors.New("X 说查不到这个 Space（可能已删除，或需要登录才能看）")
	errXSpaceEnded       = errors.New("这个 Space 已结束，且没有开放回放")
)

type xSpaceInfo struct {
	ID        string
	Title     string
	Creator   string
	Thumbnail string
	Running   bool
	Manifest  string
}

// xSpaceID 只认直播间页；X 的普通推文 / 视频仍然全部留给 yt-dlp。
func xSpaceID(target string) string {
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil {
		return ""
	}
	m := reXSpacePath.FindStringSubmatch(u.Path)
	if m == nil {
		return ""
	}
	return m[1]
}

func xSpaceLive(target string, s config.Settings) (*model.Preview, *model.ProbeError) {
	const site = "twitter"
	id := xSpaceID(target)
	if id == "" {
		return nil, nil
	}
	info, err := fetchXSpace(id, Resolved(s, target).Proxy, cookies.Header(site, target))
	if err != nil {
		return nil, xSpaceFail(err)
	}
	streams := []nativeStream{{
		Quality: "audio-space", Label: "音频（AAC）",
		URL: info.Manifest, Codec: "aac", Protocol: "hls",
	}}
	p := nativePreview(site, target, id, info.Creator, info.Title, streams)
	// Space 只有声音，格式行不该标成「视频」。改完再重算档位，免得 PresetsFor
	// 拿着一条带 Kind=video 的格式去猜高度。
	for i := range p.Formats {
		p.Formats[i].Kind = "audio"
		p.Formats[i].VCodec = ""
	}
	p.Presets = PresetsFor(p.Formats, site, true)
	p.Thumbnail = info.Thumbnail
	// nativePreview 按 IsLive=true 会带出一条通用提示 live_now「正在直播…此时没有
	// 可整期下载的成品」。Space 无论直播还是回放都是「录下来」这一件事，这条与
	// 下面的回放说明直接打架（11-13 实调 /api/parse 时同屏出现过），去掉。
	hints := make([]model.Hint, 0, len(p.Gating)+1)
	for _, h := range p.Gating {
		if h.Code != "live_now" {
			hints = append(hints, h)
		}
	}
	p.Gating = hints
	if !info.Running {
		// 回放有终点：清单带 ENDLIST，把总时长读出来 —— 预览才有片长，ffmpeg 录制
		// 进度（time= / 总时长）也才有分母，不再只剩「已录多久」（12-27 用户报）。
		if dur := xSpaceReplayDuration(Resolved(s, target), target, info.Manifest); dur > 0 {
			p.DurationSec = dur
			p.Duration = Clock(dur)
			yes := true
			p.Window = model.Window{Checked: true, Complete: &yes, DurationSec: dur,
				Note: fmt.Sprintf("回放完整：约 %.1f 分钟，可整期录完", dur/60)}
		}
		p.Gating = append(p.Gating, model.Hint{
			Code:   "space_replay",
			Text:   "这个 Space 已经结束，现在录的是完整回放",
			Advice: "回放有终点，录完会自动收尾；开播到结束的内容都在里面，不是只录当下这一段",
		})
	}
	return p, nil
}

// xSpaceReplayDuration 从回放清单的 #EXTINF 总和算总时长；不是完整回放（没有
// ENDLIST）或取不到清单就回 0 —— 正在播的 Space 没有分母，不许从滑动窗口造一个。
func xSpaceReplayDuration(s config.Settings, target, manifest string) float64 {
	if !strings.Contains(manifest, ".m3u8") {
		return 0
	}
	body, err := fetchPlaylistBody(s, target, manifest)
	if err != nil || !strings.Contains(body, "#EXT-X-ENDLIST") {
		return 0
	}
	total := 0.0
	for _, m := range extinfRE.FindAllStringSubmatch(body, -1) {
		v, _ := strconv.ParseFloat(m[1], 64)
		total += v
	}
	return math.Round(total)
}

// xSpaceFail 把自研这条路的错误说成人话。回落语义（16 轮拍板）：
//   - X 亲口给的内容判词不回落 —— 查不到（已删/私密/要登录）、已结束无回放、
//     未开播都是终局：yt-dlp 读的是同一份 metadata，再敲一次门只会白烧一轮；
//   - 运输层失败（网络/HTTP 4xx5xx/curl 缺失）保留全局的回落一次：13 位 id 的
//     Space 在 api.x.com 可达的出口上老路真成过（两卷成品为证），域名可达性
//     随出口浮动。14 位 id 不加终局短路 —— 用户 11-02 拍板"要回落，但限定
//     次数"，合并话术会把两次尝试都讲清楚。
//
// 回落建议不能沿用 adviceFallback —— 对 X 而言叫人"回落到老路再试"是把
// 必然失败包装成建议。
func xSpaceFail(err error) *model.ProbeError {
	if errors.Is(err, errXSpaceNotStarted) {
		return verdict("live_idle", err.Error())
	}
	if errors.Is(err, errXSpaceUnavailable) {
		return verdict("space_unavailable", err.Error())
	}
	if errors.Is(err, errXSpaceEnded) {
		return verdict("space_ended", err.Error())
	}
	raw := err.Error()
	code, text, _ := errorsx.Classify(raw)
	if code == "raw" || code == "unknown" {
		code, text = "extract_fail", raw
	}
	return &model.ProbeError{Code: code, Error: text, Advice: xSpaceAdvice, Raw: raw}
}

func xSpaceCSRF(cookieHeader string) string {
	for _, part := range strings.Split(cookieHeader, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "ct0=") {
			return strings.TrimPrefix(part, "ct0=")
		}
	}
	return ""
}

// xSpaceCurlGET 用系统 curl 发一次 GET。
//
// ⚠ 别换回 net/http：11-13 实测同一份 cookie、同一串头，curl 回 200，Go 的
// crypto/tls（socks5 / http / 直连、禁不禁 HTTP/2 全试过）一律被 X 的 edge 回
// 空体 403 —— 是 TLS 指纹，不是请求头也不是代理形态。Windows 10+ 自带 curl.exe，
// 用 proc.Hide 起它不会弹黑框。
// buildXSpaceCurlArgs 拼出 curl 的完整 argv。argv 里没有 cookie 内容本体 ——
// cookie 文件只给路径（-b），由 curl 自己按 domain/secure 筛；ct0 进
// x-csrf-token 头：同机同用户本就能读这份 cookie 文件，暴露面没有扩大。
func buildXSpaceCurlArgs(egress, target, csrf string, withCookieFile bool) []string {
	args := []string{"-s", "-S", "--max-time", "25"}
	if egress != "" {
		args = append(args, "--proxy", config.NormalizeProxy(egress))
	} else {
		// 设置页写了直连就真的直连，别被宿主环境变量里的代理悄悄接管。
		args = append(args, "--noproxy", "*")
	}
	args = append(args,
		"-H", "Authorization: Bearer "+xSpaceBearer,
		"-H", "x-twitter-auth-type: OAuth2Session",
		"-H", "x-twitter-active-user: yes",
		"-H", "x-twitter-client-language: en",
		"-H", "Referer: https://x.com/",
		"-H", "User-Agent: "+xUserAgent,
	)
	if csrf != "" {
		args = append(args, "-H", "x-csrf-token: "+csrf)
	}
	if withCookieFile {
		// 让 curl 自己按 domain/secure 筛 cookie，比手工拼 Cookie 头可靠：
		// 导出文件里 .twitter.com 与 .x.com 常有同名条目。
		args = append(args, "-b", cookies.Path("twitter"))
	}
	args = append(args, "-w", "\n__NAGI_HTTP__%{http_code}", target)
	return args
}

// parseXSpaceHTTP 把 curl 的「body + 状态码尾巴」拆开。-w 的标记写在输出的
// 最后一条：body 原样里就算混进同样的标记串，也只认最后一条。
func parseXSpaceHTTP(raw string) ([]byte, error) {
	const marker = "\n__NAGI_HTTP__"
	at := strings.LastIndex(raw, marker)
	if at < 0 {
		return nil, fmt.Errorf("X 返回的内容读不出状态：%s", textutil.Clip(raw, 160, "…"))
	}
	body := []byte(raw[:at])
	code := strings.TrimSpace(raw[at+len(marker):])
	if strings.HasPrefix(code, "401") || strings.HasPrefix(code, "403") {
		// 借 errorsx 现成的 need_login，别在两处各写一份「去导出 cookie」。
		return nil, fmt.Errorf("Sign in to confirm：X 要求登录后查看（HTTP %s）：%s",
			code, textutil.Clip(strings.TrimSpace(string(body)), 200, "…"))
	}
	if !strings.HasPrefix(code, "2") {
		return nil, fmt.Errorf("HTTP Error %s：%s", code,
			textutil.Clip(strings.TrimSpace(string(body)), 160, "…"))
	}
	return body, nil
}

func xSpaceCurlGET(egress, target, cookieHeader string) ([]byte, error) {
	exe, err := exec.LookPath("curl.exe")
	if err != nil {
		return nil, fmt.Errorf("找不到系统 curl.exe，取不了 X Space 的流：%w", err)
	}
	args := buildXSpaceCurlArgs(egress, target, xSpaceCSRF(cookieHeader), cookies.Exists("twitter"))

	cmd := exec.Command(exe, args...)
	proc.Hide(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("连接 X 失败：%v %s", err,
			textutil.Clip(strings.TrimSpace(stderr.String()), 160, "…"))
	}
	return parseXSpaceHTTP(string(out))
}

// xSpaceGraphQLURL 把 Space 元数据查询的 URL 拼出来。isMetatagsQuery 与
// withReplays=true 是这套构参的钉子：前者是元数据入口本身，后者决定已结束的
// Space 也能拿到回放流。
func xSpaceGraphQLURL(id string) string {
	variables, _ := json.Marshal(map[string]any{
		"id": id, "isMetatagsQuery": true,
		"withDownvotePerspective": false, "withReactionsMetadata": false,
		"withReactionsPerspective": false, "withReplays": true,
		"withSuperFollowsUserFields": true, "withSuperFollowsTweetFields": true,
	})
	q := url.Values{}
	q.Set("variables", string(variables))
	q.Set("features", xSpaceFeatures)
	return xSpaceGraphQL + "?" + q.Encode()
}

func fetchXSpaceViaCurl(id, egress, cookieHeader string) (*xSpaceInfo, error) {
	body, err := xSpaceCurlGET(egress, xSpaceGraphQLURL(id), cookieHeader)
	if err != nil {
		return nil, err
	}

	var gql struct {
		Data struct {
			AudioSpace *struct {
				Metadata *struct {
					State    string `json:"state"`
					Title    string `json:"title"`
					MediaKey string `json:"media_key"`
					ReplayOK bool   `json:"is_space_available_for_replay"`
					Creator  struct {
						Result struct {
							Legacy struct {
								Name   string `json:"name"`
								Avatar string `json:"profile_image_url_https"`
							} `json:"legacy"`
						} `json:"result"`
					} `json:"creator_results"`
				} `json:"metadata"`
			} `json:"audioSpace"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &gql); err != nil {
		return nil, fmt.Errorf("X 返回的数据格式看不懂：%w", err)
	}
	if len(gql.Errors) > 0 {
		return nil, fmt.Errorf("X 返回了错误：%s", gql.Errors[0].Message)
	}
	if gql.Data.AudioSpace == nil {
		return nil, errXSpaceUnavailable
	}
	md := gql.Data.AudioSpace.Metadata
	if md == nil {
		// audioSpace 在而 metadata 为空，和整个空壳是同一句话：X 说查不到。
		// 别再伪装成 yt-dlp 的 KeyError('metadata') —— 自研腿不截 id，截断
		// 归因在这里不成立（16 轮 W4 拆双码）。
		return nil, errXSpaceUnavailable
	}
	state := strings.ToLower(md.State)
	if state == "notstarted" {
		return nil, errXSpaceNotStarted
	}
	running := state == "running"
	if !running && !md.ReplayOK {
		return nil, errXSpaceEnded
	}
	if md.MediaKey == "" {
		return nil, fmt.Errorf("X 没有给出可用的流地址")
	}

	body2, err := xSpaceCurlGET(egress, xSpaceStatus+url.PathEscape(md.MediaKey), cookieHeader)
	if err != nil {
		return nil, err
	}
	var st struct {
		Source struct {
			Location   string `json:"location"`
			NoRedirect string `json:"noRedirectPlaybackUrl"`
			Status     string `json:"status"`
		} `json:"source"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body2, &st); err != nil {
		return nil, fmt.Errorf("X 返回的流信息格式看不懂：%w", err)
	}
	if len(st.Errors) > 0 {
		return nil, fmt.Errorf("X 返回了错误：%s", st.Errors[0].Message)
	}
	manifest := st.Source.Location
	if manifest == "" {
		manifest = st.Source.NoRedirect
	}
	if !strings.Contains(manifest, ".m3u8") {
		return nil, fmt.Errorf("X 没有给出可播放的流地址（状态 %s），这个 Space 现在取不到流", st.Source.Status)
	}
	avatar := strings.Replace(md.Creator.Result.Legacy.Avatar, "_normal", "_400x400", 1)
	return &xSpaceInfo{
		ID: id, Title: md.Title, Creator: md.Creator.Result.Legacy.Name,
		Thumbnail: avatar, Running: running, Manifest: manifest,
	}, nil
}

// nativePreview 把自研取到的东西拼成一条普通预览。
//
// 关键在于 Manifest 与 SplitTracks 这两个字段：它们一旦落进任务的 Meta，
// engine 的 liveTracksArgs 就会把这条直播判给「ffmpeg 直吃清单」那条通路
// （§7.3 第三条），录制、结束并保存、断连自动保存、自动切片全部复用现成机械 ——
// 这也是为什么这里不需要为抖音另写一套收尾。
func nativePreview(site, target, id, anchor, title string, streams []nativeStream) *model.Preview {
	p := &model.Preview{
		ID: id, SourceURL: target, WebpageURL: target,
		Title:    textutil.FirstNonEmpty(title, "（页面没给标题）"),
		Creator:  textutil.FirstNonEmpty(anchor, "—"),
		Platform: siteLabel(site),
		IsLive:   true, LiveStatus: "is_live",
		// LiveCap 留空：这两站都拿不到"从开播那一刻"的证据，界面上就不该出
		// 「从头录制」那颗按钮（判据是逐流证据，不是站点能力表）。
	}
	for _, st := range streams {
		p.Formats = append(p.Formats, model.Format{
			FormatID: st.Quality,
			Label:    st.Label,
			Detail:   nativeDetail(st),
			Height:   st.Height,
			Kind:     "video",
			VCodec:   st.Codec,
		})
	}
	// 清单只认 HLS：liveTracksArgs 的适用判据里就有"清单里有 .m3u8"这一条，而
	// ffmpeg 吃 flv 直连时根本没有"清单"概念。两个包的 Protocol=="hls" 都是按
	// 地址里含 .m3u8 判出来的，所以挑第一档 HLS 就等于挑到最高档（表已按画质排好）。
	for _, st := range streams {
		if st.Protocol == "hls" && strings.Contains(st.URL, ".m3u8") {
			p.Manifest = st.URL
			p.SplitTracks = true
			break
		}
	}
	p.Presets = PresetsFor(p.Formats, site, true)
	p.Cookie = cookies.Stats(site)
	p.Gating = gating.Hints(p, p.Cookie)
	return p
}

// nativeDetail 是那行小字：说清楚容器与编码，让人看得出这一档和那一档差在哪。
func nativeDetail(st nativeStream) string {
	parts := make([]string, 0, 3)
	if st.Protocol != "" {
		parts = append(parts, strings.ToUpper(st.Protocol))
	}
	if st.Codec != "" {
		parts = append(parts, strings.ToUpper(st.Codec))
	}
	if st.Resolution != "" {
		parts = append(parts, st.Resolution)
	}
	return strings.Join(parts, " · ")
}

// noYtdlpFallback 说哪些结论不必再去敲 yt-dlp 的门。判据是"这句话已经是这条链接
// 的终局"，不是"这次没成功"。space 两码是 X 亲口给的内容判词，yt-dlp 读同一份
// metadata，回落白烧一轮。
func noYtdlpFallback(fail *model.ProbeError) bool {
	switch fail.Code {
	case "live_idle", "geo_block", "space_unavailable", "space_ended":
		return true
	}
	return false
}

// adviceFallback 只管"自研这条路没拿到地址，接下来怎么办"这一句 —— 它是这条通路
// 特有的，判据表里没有对应的码。站点/网络本身为什么说"不行"一律交给 errorsx，
// 别在这里再写一份中文猜测。
const adviceFallback = "回落到 yt-dlp 的老路再试一次；仍不行就换出口节点，或在设置页导入该站的 cookies.txt"

// verdict 给一个**自己判定出来的**码配上表里那句现成的话。未开播与地区封锁就是
// 这一类：没有 yt-dlp 的原文可匹配，但同一句话不该在两个包里各写一份（改了这边
// 忘了那边，界面上就出现两种说法）。
func verdict(code, raw string) *model.ProbeError {
	text, advice := errorsx.Verdict(code)
	return &model.ProbeError{Code: code, Error: text, Advice: advice, Raw: raw}
}

// tiktokFail 把取流包的哨兵错误分流。单独拆成纯函数是为了能被测试钉住 ——
// 这三类的处置完全不同（未开播是状态、地区被封要换节点、取不到数据可能是页面
// 改版），混成一句"网络失败"就会把人指去查代理端口（§21.7 踩过）。
func tiktokFail(err error) *model.ProbeError {
	// ErrNotLive 说的是"房间在、此刻没播"，那是状态不是故障（§21.12 ②）。
	if errors.Is(err, tiktok.ErrNotLive) {
		return verdict("live_idle", err.Error())
	}
	if errors.Is(err, tiktok.ErrGeoBlock) {
		// 地区封锁换 yt-dlp 也没用：两条路走的是同一个出口，所以它是不必回落的终局。
		return verdict("geo_block", err.Error())
	}
	if errors.Is(err, tiktok.ErrUnreachable) {
		return nativeFail(err, "页面拿到了，但里面没有直播间数据（多半是风控页或页面改版）")
	}
	return nativeFail(err, "")
}

// nativeFail 把取流包返回的错误交给**同一张判据表** —— 这就是"不同语言的兼容"落
// 在地方的那一环：抖音回中文「请完成安全验证」、TikTok 回英文 "discontinued
// operating TikTok"、海外版页面还可能给日文，这些说法 errorsx 的 patterns 里已经
// 有了，与 yt-dlp 的输出走的是同一张表。认不出来时保留站点原话（不猜中文），
// 只把处置换成这一路特有的那句。
func nativeFail(err error, ownNote string) *model.ProbeError {
	msg := strings.TrimSpace(err.Error())
	if ownNote != "" {
		return &model.ProbeError{Code: "extract_fail", Error: ownNote, Advice: adviceFallback, Raw: msg}
	}
	if msg == "" {
		return &model.ProbeError{Code: "extract_fail", Error: "自研取流没拿到地址", Advice: adviceFallback, Raw: msg}
	}
	code, text, advice := errorsx.Classify(msg)
	if code == "raw" || code == "unknown" {
		// 表里没有这句：text 就是站点原话，照它显示，只换处置。
		return &model.ProbeError{Code: "extract_fail", Error: text, Advice: adviceFallback, Raw: msg}
	}
	return &model.ProbeError{Code: code, Error: text, Advice: advice, Raw: msg}
}

func siteLabel(site string) string {
	if st := cookies.SiteByKey(site); st != nil && st.Label != "" {
		return st.Label
	}
	return site
}

// 档位名到中文与高度的对照。字节系有两套命名（接口版 ORIGIN/OD/BD/UHD/HD/SD/LD
// 与页面版 FULL_HD1/HD1/SD2/SD1，见 §21.10），TikTok 用小写的 origin/uhd/hd/sd/ld
// —— 大写归一之后两站的字面量落在同一张表里，语义也一致，所以只留一份。
// 这些缩写是站点自己的，不是我们起的。
func qualityLabel(q string) string {
	switch strings.ToUpper(strings.TrimSpace(q)) {
	case "ORIGIN", "FULL_HD1":
		return "原画"
	case "BD", "UHD", "OD":
		return "超清"
	case "HD", "HD1":
		return "高清"
	case "SD", "SD1", "SD2":
		return "标清"
	case "LD":
		return "流畅"
	case "":
		return "默认"
	}
	return q
}

// qualityHeight 是给档位表看的近似高度。直播录制固定取站点最高档（§9 的既定决策），
// 所以这个数只影响列表好不好读，不影响实际录到哪一档。
func qualityHeight(q string) int {
	switch strings.ToUpper(strings.TrimSpace(q)) {
	case "ORIGIN", "FULL_HD1", "BD":
		return 1080
	case "UHD", "OD", "HD", "HD1":
		return 720
	case "SD", "SD1", "SD2":
		return 540
	case "LD":
		return 360
	}
	return 0
}

// heightOfResolution 从 "1920x1080" 这样的 WxH 串里取**高**（第二段）。
// 竖屏源 "1080x1920" 的高就是长边——要的是高度不是短边（画质档按高度比）。
// 只认 ASCII 的 x：两个站点给的都是这一种，而 "×"（乘号）是两个字节，按字节
// 下标切会把它从中间切断，再 Atoi 就只剩 0 —— 11-02 写这条测试时才暴露出来。
func heightOfResolution(res string) int {
	i := strings.IndexByte(strings.ToLower(res), 'x')
	if i <= 0 {
		return 0
	}
	h, err := strconv.Atoi(strings.TrimSpace(res[i+1:]))
	if err != nil || h <= 0 || h > 4321 {
		return 0
	}
	return h
}
