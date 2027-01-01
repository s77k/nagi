package errorsx

import (
	"strings"
	"testing"
	"unicode/utf8"

	"nagi/internal/textutil"
)

// TikTok 的部分接口直接回中文"地区不支持"，不能让它落进 raw。
func TestClassifyChineseRegionBlock(t *testing.T) {
	code, _, advice := Classify("ERROR: [tiktok] 该视频在您所在地区不支持")
	if code != "geo_block" {
		t.Fatalf("中文地区限制应归 geo_block，实际 %s", code)
	}
	if !strings.Contains(advice, "内容所在") {
		t.Fatalf("建议里要说清换内容地区节点，实际 %q", advice)
	}
}

func TestClassifyEmpty(t *testing.T) {
	code, text, _ := Classify("   ")
	if code != "unknown" || text != "未知错误" {
		t.Fatalf("空输入应归为 unknown，实际 %s / %s", code, text)
	}
}

func TestClassifyBotCheck(t *testing.T) {
	code, _, advice := Classify("ERROR: Sign in to confirm you're not a bot.")
	if code != "need_login" {
		t.Fatalf("bot 校验应归为 need_login，实际 %s", code)
	}
	if advice == "" {
		t.Fatal("处置建议不能为空")
	}
}

func TestClassifyFallbackKeepsRawButSafe(t *testing.T) {
	// 认不出来时用户要的是 yt-dlp 原文（中文猜测更误事），但截断必须按字头算：
	// 旧实现 first[:160] 按字节切，长日文标题会在中间断成非法 UTF-8。
	long := "ERROR: 西尾夕香・倉知玲鳳のおゆれおTTK 2026-10-26 15_47 " +
		"西尾夕香・倉知玲鳳のおゆれおTTK 2026-10-26 15_47 尾部"
	code, text, _ := Classify(long)
	if code != "raw" {
		t.Fatalf("认不出的报错应归为 raw，实际 %s", code)
	}
	if !strings.HasPrefix(text, "ERROR:") {
		t.Fatalf("原文应当顶上去，实际只剩 %q", text)
	}
	if !utf8.ValidString(text) {
		t.Fatalf("截断后出现非法 UTF-8：%q", text)
	}
	if n := len([]rune(text)); n > 161 { // 160 字 + 省略号
		t.Fatalf("截断没生效，%d 个字头", n)
	}
}

// 缺陷#10 的 errorsx 半边：这里以前是 message[:160]（按字节切），日文/中文
// 正好断在多字节序列中间就是一串替换符。截断必须按字头，且幂等。
func TestCutNeverSplitsARune(t *testing.T) {
	in := strings.Repeat("西尾夕香・倉知玲鳳のおゆれお", 30) // 每字 3 字节
	for _, n := range []int{0, 1, 2, 39, 40, 41, 159, 160, 161} {
		got := textutil.Clip(in, n, "…")
		if !utf8.ValidString(got) {
			t.Fatalf("截到 %d 个字头后不是合法 UTF-8：%q", n, got)
		}
		if strings.ContainsRune(got, '\ufffd') {
			t.Fatalf("截出替换符了：%d → %q", n, got)
		}
		r := []rune(got)
		if len([]rune(in)) > n && len(r) != n+1 { // n 个字 + 省略号
			t.Fatalf("截 %d 个字应得 %d 个字头，实际 %d：%q", n, n+1, len(r), got)
		}
		if len([]rune(in)) <= n && got != in {
			t.Fatalf("没超长时该原样返回：%d → %q", n, got)
		}
	}
	if textutil.Clip("短一句", 160, "…") != "短一句" {
		t.Errorf("没超长的原文不该被改动")
	}
}

func TestClassifyRateLimit(t *testing.T) {
	code, _, _ := Classify("HTTP Error 429: Too Many Requests")
	if code != "rate_limited" {
		t.Fatalf("429 应归为 rate_limited，实际 %s", code)
	}
}

func TestClassifyForbidden(t *testing.T) {
	code, _, _ := Classify("HTTP Error 403: Forbidden")
	if code != "forbidden" {
		t.Fatalf("403 应归为 forbidden，实际 %s", code)
	}
}

func TestClassifyIsCaseInsensitive(t *testing.T) {
	code, _, _ := Classify("error: sign in to CONFIRM you're not a bot")
	if code != "need_login" {
		t.Fatalf("分类应忽略大小写，实际 %s", code)
	}
}

func TestClassifyFallsBackToRaw(t *testing.T) {
	code, _, _ := Classify("something nobody anticipated happened here")
	if code != "raw" {
		t.Fatalf("没匹配上应归为 raw，实际 %s", code)
	}
}

// 优先级：靠前的模式先命中。429 与 403 常同时出现在一段日志里，
// 限流必须先判，否则会被误报成权限问题。
func TestClassifyRateLimitWinsOverForbidden(t *testing.T) {
	code, _, _ := Classify("HTTP Error 403\nHTTP Error 429: Too Many Requests")
	if code != "rate_limited" {
		t.Fatalf("限流应优先于 403，实际 %s", code)
	}
}

// 纯图片推文 / cookies 失效都会抛出这句，必须归为 no_video 而非 raw，
// 否则界面会显示一串看不懂的英文原始报错。
func TestClassifyNoVideoTweet(t *testing.T) {
	code, text, advice := Classify("ERROR: [twitter] 2114414103712477495: No video could be found in this tweet")
	if code != "no_video" {
		t.Fatalf("推文无视频应归为 no_video，实际 %s", code)
	}
	if text == "" || advice == "" {
		t.Fatal("无视频的文案与处置建议都不能为空")
	}
}

// Instagram 的图文帖有两种说法，漏掉任何一种都会把人挡在图片之外。
func TestClassifyNoVideoInstagram(t *testing.T) {
	cases := []struct{ name, msg string }{
		{"图帖原话", "ERROR: [Instagram] DemYYUDpLOR: There is no video in this post"},
		{"没有视频流", "ERROR: [Instagram] DemYYUDpLOR: No video formats found!; please report this issue"},
	}
	for _, c := range cases {
		if code, _, _ := Classify(c.msg); code != "no_video" {
			t.Fatalf("%s 应归为 no_video，实际 %s", c.name, code)
		}
	}
}

// B站图文动态这类链接 yt-dlp 无适配器可言，probe 一次只换来几十秒等待。
func TestKnownImageOnly(t *testing.T) {
	yes := []string{
		"https://www.bilibili.com/opus/1263730685932208135?spm_id_from=333.1387.0.0",
		"https://t.bilibili.com/98765432109876543",
		"https://www.bilibili.com/read/cv12345",
		"https://www.douyin.com/note/7721336434518725499?previous_page=web_code_link",
		"https://www.tiktok.com/@someone/photo/7423456789012345678",
	}
	for _, u := range yes {
		if !KnownImageOnly(u) {
			t.Fatalf("图文链接应跳过 probe：%s", u)
		}
	}
	no := []string{
		"https://www.bilibili.com/video/BV1GJ411x7h7",
		"https://www.youtube.com/watch?v=NW_Lhr1E05M",
		"https://x.com/chiharu_okr/status/2114692026306646175",
		"https://www.douyin.com/video/7696107398611717403",
		"https://www.tiktok.com/@someone/video/7423456789012345678",
		"https://www.tiktok.com/@someone/video/7423456789012345678/photo/1",
		"https://www.tiktok.com/@someone/photo/abc",
	}
	for _, u := range no {
		if KnownImageOnly(u) {
			t.Fatalf("这条链接 yt-dlp 能处理，不该被跳过：%s", u)
		}
	}
}

// 「不支持」在被 suppress 之前要能被翻译成「也许还有图」，
// 但限流、DRM 这类不能乱翻，否则会把人引向不存在的图片。
func TestAsNoVideo(t *testing.T) {
	cases := []struct {
		code, url string
		want      string
	}{
		{"unsupported", "https://www.instagram.com/p/DemYYUDpLOR/", "no_video"},
		{"not_found", "https://x.com/chiharu_okr/status/2114692026306646175", "no_video"},
		{"unsupported", "https://example.com/clip/123", "unsupported"},
		{"rate_limited", "https://www.instagram.com/p/DemYYUDpLOR/", "rate_limited"},
		{"drm", "https://x.com/a/status/1", "drm"},
		// 直播广播 / Space 是直播流，不是图页：失败不许改道扫图。
		{"extract_fail", "https://x.com/i/broadcasts/1vOxwABCDEFGH", "extract_fail"},
		{"extract_fail", "https://x.com/i/spaces/1mdrEyrzjRKokb", "extract_fail"},
	}
	for _, c := range cases {
		if got := AsNoVideo(c.code, c.url); got != c.want {
			t.Fatalf("AsNoVideo(%s, %s) = %s，期望 %s", c.code, c.url, got, c.want)
		}
	}
}

// 小红书与微博已整体移除：站点表、图片通道都不能再认它们，否则界面上
// 还会冒出「已改为识别图片」，等于没删干净。
func TestRemovedSitesAreNotImageRouted(t *testing.T) {
	for _, u := range []string{
		"https://www.xiaohongshu.com/explore/65f0a1b2000000001203abcd",
		"https://xhslink.com/a/abcd",
		"https://weibo.com/1234567890/A1b2C3d4E",
		"https://m.weibo.cn/detail/123",
	} {
		if KnownImageOnly(u) || ImageCapable(u) {
			t.Fatalf("%s 已不支持，不该再进图片通道", u)
		}
	}
}

// 直播间取不到流是「没在播」，不是「这里也许有图」。认错了就会把人领去
// 一间没有图片的直播页。
func TestIsLiveURL(t *testing.T) {
	live := []string{
		"https://live.bilibili.com/21452505",
		"https://live.nicovideo.jp/watch/lv351628819",
		"https://www.youtube.com/live/jNQXAC9IVRw",
		"https://www.twitch.tv/shroud",
		"https://live.douyin.com/123456789",
	}
	notLive := []string{
		"https://www.bilibili.com/video/BV1xx411c7mD",
		"https://www.nicovideo.jp/watch/sm9",
		"https://www.youtube.com/watch?v=jNQXAC9IVRw",
		"https://www.twitch.tv/videos/1234567890",
		"https://www.twitch.tv/shroud/clip/Abcdef",
		"https://www.twitch.tv/",
		"https://www.instagram.com/p/DemYYUDpLOR/",
	}
	live = append(live,
		"https://www.youtube.com/@NASA/live",
		"https://www.youtube.com/@NASA/live/",
		"https://m.youtube.com/live/jNQXAC9IVRw",
		"https://x.com/i/broadcasts/1vOxwABCDEFGH",
		"https://twitter.com/i/broadcasts/1vOxwABCDEFGH",
		"https://x.com/someone/live",
		"https://x.com/someone/live/",
		"https://www.tiktok.com/@someone/live",
		"https://www.tiktok.com/@someone/live/",
		"https://live2.nicovideo.jp/watch/lv351628819",
		"https://nico.ms/lv351628819",
		"https://radiko.jp/#!/live/QRR",
		"https://www.twitch.tv/shroud/",
	)
	notLive = append(notLive,
		"https://x.com/someone/status/2114692026306646175",
		"https://x.com/someone",
		"https://clips.twitch.tv/Abcdef",
		"https://www.twitch.tv/shroud/about",
		"https://www.twitch.tv/shroud/schedule",
		"https://www.twitch.tv/directory/game/x",
		"https://nico.ms/sm9",
		"https://radiko.jp/#!/ts/LFR/20261102203000",
		"https://www.tiktok.com/@someone/video/123",
		"https://www.youtube.com/watch?v=jNQXAC9IVRw",
	)
	for _, u := range live {
		if !IsLiveURL(u) {
			t.Fatalf("%s 应判为直播链接", u)
		}
	}
	for _, u := range notLive {
		if IsLiveURL(u) {
			t.Fatalf("%s 不应判为直播链接", u)
		}
	}
}

// 直播间：没流 → live_idle，且不能被翻译成图片。
// 图文链接：仍然走图片通道。
func TestReclassify(t *testing.T) {
	cases := []struct {
		name, code, url string
		want            string
	}{
		{"B站直播未开播", "no_video", "https://live.bilibili.com/21452505", "live_idle"},
		{"niconico直播", "no_video", "https://live.nicovideo.jp/watch/lv1", "live_idle"},
		{"YouTube直播间", "unsupported", "https://www.youtube.com/live/abc", "live_idle"},
		{"X 直播广播", "no_video", "https://x.com/i/broadcasts/1vOxwABCDEFGH", "live_idle"},
		{"X 普通推文仍走图片", "unsupported", "https://x.com/someone/status/2114692026306646175", "no_video"},
		{"直播限流不误判", "rate_limited", "https://live.bilibili.com/21452505", "rate_limited"},
		{"直播 DRM 不误判", "drm", "https://live.bilibili.com/21452505", "drm"},
		{"图文动态仍走图片", "unsupported", "https://www.bilibili.com/opus/123", "no_video"},
		{"IG 图帖仍走图片", "unsupported", "https://www.instagram.com/p/DemYYUDpLOR/", "no_video"},
		{"普通视频不改写", "unsupported", "https://example.com/clip/123", "unsupported"},
	}
	for _, c := range cases {
		if got := Reclassify(c.code, c.url); got != c.want {
			t.Fatalf("%s：Reclassify(%s, %s) = %s，期望 %s", c.name, c.code, c.url, got, c.want)
		}
	}
}

// 状态码能回来就说明链路是通的。旧表里 "429" 是裸子串（时间戳 time=00:04:29、
// 视频 id 里都可能有），而且 "HTTP Error 400" 没有对应条目，于是
// "Unable to download webpage: HTTP Error 400" 命中了下面那条 network ——
// 一个服务端拒绝被写成"网络不通"，还因 network 在 fallbackCodes 里白起一次 Chrome。
func TestClassifyStatusCodesAreNotNetwork(t *testing.T) {
	cases := []struct{ msg, want string }{
		{"ERROR: Unable to download webpage: HTTP Error 400: Bad Request", "bad_request"},
		{"ERROR: Unable to download webpage: HTTP Error 417: Expectation Failed", "client_error"},
		{"ERROR: Unable to download JSON metadata: HTTP Error 503: Service Unavailable", "server_error"},
		{"ERROR: Unable to download webpage: HTTP Error 429: Too Many Requests", "rate_limited"},
		{"ERROR: Unable to download webpage: HTTP Error 403: Forbidden", "forbidden"},
		{"ERROR: Unable to download webpage: HTTP Error 404: Not Found", "not_found"},
		// 真的连不上时才该是 network：没有任何状态码回来。
		{"ERROR: Unable to download webpage: <urlopen error timed out>", "timeout"},
	}
	for _, c := range cases {
		got, text, _ := Classify(c.msg)
		if got != c.want {
			t.Errorf("%q\n  应归为 %s，实际 %s（文案：%s）", c.msg, c.want, got, text)
		}
		if got != "network" && strings.Contains(text, "网络不通") {
			t.Errorf("%q 被判成网络问题：%s", c.msg, text)
		}
	}
}

// 裸 "429" 会把 ffmpeg 的时间戳读成"被限流"。
func TestClassifyDoesNotMatchBareDigits(t *testing.T) {
	code, text, _ := Classify("frame= 1234 fps=98 time=00:04:29.13 bitrate=N/A speed=1.2x")
	if code == "rate_limited" {
		t.Fatalf("时间戳里的 429 被当成限流：%s", text)
	}
	if code != "raw" {
		t.Fatalf("认不出的原文应走 raw，实际 %s", code)
	}
}

// 裸 "DRM" 会被视频 ID 撞上：Instagram 那条纯图文帖里有个子帖叫 DfPQpdrMw6t，
// 小写后含 "drm"，整条于是被判成 DRM 加密 —— 界面弹出"不处理加密内容"，
// 图片通道根本没轮上。原文照抄自 11-02 23:19 的真实 stderr（截了头尾）。
func TestClassifyDoesNotMistakeVideoIDForDRM(t *testing.T) {
	blob := "ERROR: [Instagram] DfPQpdrMw6t: No video formats found!; please report this issue on  " +
		"https://github.com/yt-dlp/yt-dlp/issues?q= , filling out the appropriate issue template. " +
		"Confirm you are on the latest version using  yt-dlp -U\n" +
		"ERROR: [Instagram] DfPQpxMPXuf: No video formats found!; please report this issue on  " +
		"https://github.com/yt-dlp/yt-dlp/issues?q= , filling out the appropriate issue template."
	code, text, _ := Classify(blob)
	if code == "drm" {
		t.Fatalf("视频 ID 里的 drm 被当成版权保护：%s", text)
	}
	if code != "no_video" {
		t.Fatalf("应归为 no_video（前端据此转去扫图片），实际 %s", code)
	}
	// 还要能真的走到图片通道那一步：handleParse 用的就是 Reclassify。
	if got := Reclassify(code, "https://www.instagram.com/p/DfPQ7cLmgsU/"); got != "no_video" {
		t.Fatalf("Reclassify 没把这条图帖留在 no_video，实际 %s", got)
	}
}

// 但真的 DRM 还得认出来 —— 两种常见原话都要命中。
func TestClassifyStillCatchesDRMWording(t *testing.T) {
	for _, msg := range []string{
		"This video is DRM protected",
		"ERROR: [someext] abc: This video is protected by DRM",
	} {
		if code, _, advice := Classify(msg); code != "drm" {
			t.Errorf("%q 应归为 drm，实际 %s（建议：%s）", msg, code, advice)
		}
	}
}

// 8 位房间码要卡**数字边界**：裸子串会把"ID 里恰好含这 8 位"也判成房间码。
// 和当初裸 "429" 把时间戳说成限流是同一类错误。
func TestRoomCodeNeedsDigitBoundaries(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Unable to download JSON metadata: code 19002005 room encrypted", "room_encrypted"},
		{"code 19002000", "room_missing"},
		{"video id 12319002005 is not a room code", "raw"},
		{"190020051", "raw"},
		{"x19002000", "raw"},
	}
	for _, c := range cases {
		if got, _, _ := Classify(c.in); got != c.want {
			t.Errorf("%q 应归 %s，实际 %s", c.in, c.want, got)
		}
	}
}

// X Spaces 的 KeyError('metadata')：11-13 实测不是 yt-dlp 版本旧（本机打包版与
// 上游 master 逐字相同），别被报错末尾那句通用模板带去升级。
func TestClassifyXSpaceMissingMetadata(t *testing.T) {
	raw := "ERROR: 1mdrEyrzjRKok: An extractor error has occurred. (caused by KeyError('metadata')); " +
		"please report this issue ... Confirm you are on the latest version using yt-dlp -U"
	code, text, advice := Classify(raw)
	if code != "space_no_metadata" {
		t.Fatalf("应归 space_no_metadata，实际 %s", code)
	}
	if !strings.Contains(text, "X Space") || !strings.Contains(advice, "cookies.txt") {
		t.Errorf("结论与处置要指向 Space 与登录态：%q / %q", text, advice)
	}
	if strings.Contains(advice, "升级") {
		t.Errorf("不该叫人去升级 yt-dlp：%q", advice)
	}
	if strings.Contains(advice, "重开程序") {
		t.Errorf("不该叫人重开程序 —— 升级修不了，重开也修不了：%q", advice)
	}
}

// ffmpeg 直下流地址时 CDN 回的 403 措辞是 "Server returned 403 Forbidden"，
// 不是 yt-dlp 的 "HTTP Error 403"。11-17 实测这个措辞落到 raw 只剩一句
// 「原始报错已保留在任务日志」，人要的处置一句没有。必须认成能动手的码。
func TestClassifyStream403(t *testing.T) {
	for _, blob := range []string{
		"[in#0 @ 000001c8e0e20540] Error opening input: Server returned 403 Forbidden (access denied)",
		"ERROR: Server returned 403 Forbidden",
	} {
		code, text, advice := Classify(blob)
		if code != "stream_403" {
			t.Fatalf("ffmpeg 的 403 应判成 stream_403，实际 %q（原文 %q）", code, blob)
		}
		if text == "" || advice == "" {
			t.Errorf("stream_403 必须有说明与处置，得到 %q / %q", text, advice)
		}
	}
}

// YouTube 私密/已删视频 11-19 实报："ERROR: Video unavailable. This video is
// private"。此前落 raw，界面只甩英文原文。必须给中文结论，且别叫人折腾登录态
// —— 这是站点侧事实，cookie / 出口 / 升级都救不回来。
func TestClassifyVideoPrivate(t *testing.T) {
	for _, blob := range []string{
		"ERROR: [youtube] _6APItv0T-g: Video unavailable. This video is private",
		"[raw] ERROR: Video unavailable. This video is private",
	} {
		code, text, advice := Classify(blob)
		if code != "video_private" {
			t.Fatalf("私密视频应判成 video_private，实际 %q（原文 %q）", code, blob)
		}
		if !strings.Contains(text, "私密") && !strings.Contains(text, "删除") {
			t.Errorf("结论要说明私密/已删除：%q", text)
		}
		if strings.Contains(advice, "cookies") || strings.Contains(advice, "出口") || strings.Contains(advice, "升级") {
			t.Errorf("私密视频救不回来，别叫人折腾登录态/出口/升级：%q", advice)
		}
	}
}

// 宽泛的 "Video unavailable" 可能还有别的成因，没带 "this video is private"
// 时不应被上面那条误伤成 video_private —— 落 raw 保留原文比错判更安全。
func TestClassifyVideoUnavailableAloneStaysRaw(t *testing.T) {
	code, _, _ := Classify("ERROR: [youtube] xyz: Video unavailable")
	if code == "video_private" {
		t.Fatalf("只有 'Video unavailable' 不该判成 video_private")
	}
}

// 换脸补录（11-29 审查 P2/P3）：同一类病各站各有一套话术，漏一条就漏一次救援。
// 话术按「一个码一句话」纪律复用现役原句；这里钉的是 fragment → code 的路由。
func TestClassifyChangedFaces(t *testing.T) {
	cases := []struct{ name, msg, want string }{
		{"YouTube限流脸", "ERROR: [youtube] dQw4w9WgXcQ: This content isn't available. Try again later", "rate_limited"},
		{"X GraphQL限流", "ERROR: [twitter] GraphQL: Rate limit exceeded", "rate_limited"},
		{"B站凭证限流", "You have exceeded the rate limit. Try again later", "rate_limited"},
		{"B站412脸", "Request is blocked by server (412), please wait and try later", "ip_blocked"},
		{"B站死链脸", "This video may be deleted or geo-restricted. Visit the original site", "not_found"},
		{"B站会员脸无连字符", "This video is for premium members only. Subscribe to gain access", "members_only"},
		{"geo换脸上传者", "The uploader has not made this video available in your country", "geo_block"},
		{"geo换脸位置", "This video is not available from your location due to geo restriction", "geo_block"},
		{"IG登录墙限流", "ERROR: [Instagram] abc: Requested content is not available, rate-limit reached or login required", "no_video"},
		{"IG受限视频", "ERROR: [Instagram] abc: Restricted Video: This video is private", "no_video"},
		{"YouTube验证码脸", "ERROR: [youtube] abc: YouTube is requiring a captcha challenge before playback. Signing in may help", "need_login"},
	}
	for _, c := range cases {
		if code, _, _ := Classify(c.msg); code != c.want {
			t.Fatalf("%s 应归为 %s，实际 %s", c.name, c.want, code)
		}
	}
}

// 现役码里没有 verdict 钉子的六个（11-29 审查 P4-8）：防表行被误删后静默漏接。
func TestClassifyPinnedVerdicts(t *testing.T) {
	cases := []struct{ name, msg, want string }{
		{"Space已结束", "该 Space 已结束且没有开放回放", "space_ended"},
		{"cookies过期", "Fresh cookies (from the browser extension) are required", "cookies_stale"},
		{"fmp4拒载", "The download is unusual and will be skipped for safety", "fmp4_refused"},
		{"会员脸连字符", "This video is members-only", "members_only"},
		{"JS运行时缺失", "solver: n challenge solving failed", "need_js_runtime"},
		{"cookie无效", "Invalid Cookie header detected", "cookie_invalid"},
	}
	for _, c := range cases {
		if code, _, _ := Classify(c.msg); code != c.want {
			t.Fatalf("%s 应归为 %s，实际 %s", c.name, c.want, code)
		}
	}
}

// 抖音只有帖子级地址才该按「可能是图文」改道：主页、直播间失败时不能误报
// 「已改为识别图片」，也不能被压到 60 秒探测预算。
func TestDouyinImageCapableOnlyForPosts(t *testing.T) {
	for _, u := range []string{
		"https://www.douyin.com/video/7721336434518725499",
		"https://www.douyin.com/video/7721336434518725499/",
		"https://www.douyin.com/note/7721336434518725499",
	} {
		if !ImageCapable(u) {
			t.Errorf("%s 应视为可能含图的抖音帖子", u)
		}
	}
	for _, u := range []string{
		"https://www.douyin.com/user/MS4wLjABAAAA",
		"https://live.douyin.com/123456789",
		"https://www.douyin.com/",
		"https://www.douyin.com/video/abc",
	} {
		if ImageCapable(u) {
			t.Errorf("%s 不是帖子级地址，不该改道图片通道", u)
		}
	}
	if got := AsNoVideo("unsupported", "https://www.douyin.com/user/MS4wLjABAAAA"); got != "unsupported" {
		t.Errorf("抖音主页失败不应改成 no_video，实际 %s", got)
	}
}
