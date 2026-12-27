package ytdlp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/douyin"
	"nagi/internal/errorsx"
	"nagi/internal/model"
	"nagi/internal/tiktok"
)

// 自研直播取流接线的判据（§21.12）。这一族测试钉的是三件事：什么链接该被自研
// 通路接走、清单挑错档位时会不会走偏、以及"回落只走一次"这条口头承诺。

func stubDouyin(t *testing.T, fn func(url string) (*douyin.LiveInfo, error)) *int {
	t.Helper()
	old := fetchDouyin
	var calls int
	fetchDouyin = func(url, _, _ string) (*douyin.LiveInfo, error) {
		calls++
		return fn(url)
	}
	t.Cleanup(func() { fetchDouyin = old })
	return &calls
}

func stubTiktok(t *testing.T, fn func(url string) (*tiktok.LiveInfo, error)) *int {
	t.Helper()
	old := fetchTiktok
	var calls int
	fetchTiktok = func(url, _, _ string) (*tiktok.LiveInfo, error) {
		calls++
		return fn(url)
	}
	t.Cleanup(func() { fetchTiktok = old })
	return &calls
}

func liveRoomStreams() []douyin.Stream {
	return []douyin.Stream{
		{Quality: "FULL_HD1", URL: "https://p.douyincdn.com/a.m3u8?expire=1", Codec: "h264", Protocol: "hls"},
		{Quality: "HD1", URL: "https://p.douyincdn.com/b.m3u8", Codec: "h264", Protocol: "hls"},
	}
}

func TestNativeLiveLeavesOtherSitesToYtdlp(t *testing.T) {
	for _, u := range []string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://www.bilibili.com/video/BV1xx411c7mD",
		"https://live.bilibili.com/12345",
		"https://www.nicovideo.jp/watch/lv351698550",
		"https://x.com/foo/status/1",
		"https://www.twitch.tv/someone",
	} {
		p, fail := nativeLive(u, config.Settings{})
		if p != nil || fail != nil {
			t.Errorf("%s 不该被自研通路接走：%v / %v", u, p, fail)
		}
	}
}

func TestNativeLiveIgnoresDouyinVOD(t *testing.T) {
	// 自研那两条路挖的都是直播间的表。拿它冒充点播能力，等于让 /video/ 链接
	// 白等一次注定失败的取流，还挡住 yt-dlp 本来可能成功的那一轮。
	calls := stubDouyin(t, func(string) (*douyin.LiveInfo, error) {
		t.Error("点播链接不该触发抖音取流")
		return nil, nil
	})
	for _, u := range []string{
		"https://www.douyin.com/video/7423456789012345678",
		"https://v.douyin.com/abc123/",
	} {
		if p, fail := nativeLive(u, config.Settings{}); p != nil || fail != nil {
			t.Errorf("%s 该交回 yt-dlp：%v / %v", u, p, fail)
		}
	}
	if *calls != 0 {
		t.Errorf("取流被调了 %d 次，应为 0", *calls)
	}
}

// 用户 11-02 拍板的"限定次数"：一条直播链接自研通路只许问一次，不许自己循环。
func TestNativeLiveAsksEachSiteExactlyOnce(t *testing.T) {
	calls := stubDouyin(t, func(string) (*douyin.LiveInfo, error) {
		return nil, errors.New("页面里没找到房间数据")
	})
	if _, fail := nativeLive("https://live.douyin.com/209090914428", config.Settings{}); fail == nil {
		t.Fatal("取流失败时该给出结论，不能回 nil,nil 假装没来过")
	}
	if *calls != 1 {
		t.Errorf("抖音取流问了 %d 次，只许 1 次", *calls)
	}

	tcalls := stubTiktok(t, func(string) (*tiktok.LiveInfo, error) {
		return nil, tiktok.ErrUnreachable
	})
	if _, fail := nativeLive("https://www.tiktok.com/@someone/live", config.Settings{}); fail == nil {
		t.Fatal("TikTok 取流失败时同样要给结论")
	}
	if *tcalls != 1 {
		t.Errorf("TikTok 取流问了 %d 次，只许 1 次", *tcalls)
	}
}

func TestDouyinLiveBuildsRunnablePreview(t *testing.T) {
	stubDouyin(t, func(string) (*douyin.LiveInfo, error) {
		return &douyin.LiveInfo{
			RoomID: "209090914428", Anchor: "由纪kanaiyuu", Title: "大好回",
			IsLive: true, Streams: liveRoomStreams(),
		}, nil
	})
	p, fail := nativeLive("https://live.douyin.com/209090914428", config.Settings{})
	if fail != nil {
		t.Fatalf("取到了流还报错：%v", fail)
	}
	if p == nil {
		t.Fatal("预览是 nil")
	}
	// 这两个字段是把任务判给「ffmpeg 直吃清单」那条通路的唯一凭据；缺一个
	// 就会退回 yt-dlp 老路，而老路在抖音上是死的。
	if !p.SplitTracks || p.Manifest != "https://p.douyincdn.com/a.m3u8?expire=1" {
		t.Errorf("清单没挑对：split=%v manifest=%q", p.SplitTracks, p.Manifest)
	}
	if !p.IsLive || p.LiveStatus != "is_live" {
		t.Errorf("直播状态没落到预览上：%v %q", p.IsLive, p.LiveStatus)
	}
	// 这两站拿不到"从开播那一刻"的证据，所以不许给出可回溯的口子。
	if p.LiveCap != "" {
		t.Errorf("LiveCap 该留空，实得 %q", p.LiveCap)
	}
	if p.ID != "209090914428" || p.Creator != "由纪kanaiyuu" || p.Title != "大好回" {
		t.Errorf("台账要的字段没填对：%q %q %q", p.ID, p.Creator, p.Title)
	}
	// TikTok 那条路页面里没有房间号可用，所以预览的 id 会留空，由 engine.Add
	// 按链接推一个 —— 自研通路不该凭空造一个假 id 进台账。
	if p.WebpageURL != "https://live.douyin.com/209090914428" {
		t.Errorf("出处链接该原样留着，实得 %q", p.WebpageURL)
	}
}

func TestNativePreviewPicksHLSNotFlv(t *testing.T) {
	// 表里最高档是 flv 时不能把它当清单：liveTracksArgs 的适用判据要求地址里有
	// .m3u8，喂 flv 进去等于承诺了一条永远不会生效的通路。
	p := nativePreview("douyin", "https://live.douyin.com/1", "1", "主播", "标题", []nativeStream{
		{Quality: "ORIGIN", Label: "原画", URL: "https://p.douyincdn.com/a.flv", Protocol: "flv"},
		{Quality: "BD", Label: "超清", URL: "https://p.douyincdn.com/b.m3u8", Protocol: "hls", Codec: "h264"},
	})
	if p.Manifest != "https://p.douyincdn.com/b.m3u8" || !p.SplitTracks {
		t.Errorf("该挑第一条 HLS：%q %v", p.Manifest, p.SplitTracks)
	}
	// 档位表顺序要跟着站点的画质表，不能被"挑清单"这件事打乱。
	if len(p.Formats) != 2 || p.Formats[0].FormatID != "ORIGIN" {
		t.Errorf("档位表排错了：%+v", p.Formats)
	}
	if got := p.Formats[1].Detail; !strings.Contains(got, "HLS") || !strings.Contains(got, "H264") {
		t.Errorf("那行小字该说清容器与编码，实得 %q", got)
	}
}

func TestNativePreviewWithoutHLSStaysOnYtdlpRoute(t *testing.T) {
	p := nativePreview("douyin", "https://live.douyin.com/1", "1", "主播", "标题", []nativeStream{
		{Quality: "ORIGIN", Label: "原画", URL: "https://p.douyincdn.com/a.flv", Protocol: "flv"},
	})
	if p.SplitTracks || p.Manifest != "" {
		t.Errorf("全是 flv 时不该冒充分轨直播：split=%v manifest=%q", p.SplitTracks, p.Manifest)
	}
}

func TestNativePreviewPresetsAndCookie(t *testing.T) {
	p := nativePreview("tiktok", "https://www.tiktok.com/@a/live", "", "昵称-uid", "标题", []nativeStream{
		{Quality: "origin", Label: "原画", URL: "https://x/index.m3u8", Protocol: "hls", Height: 1080},
		{Quality: "sd", Label: "标清", URL: "https://x/sd.m3u8", Protocol: "hls", Height: 540},
	})
	keys := []string{}
	for _, pr := range p.Presets {
		keys = append(keys, pr.Key)
	}
	if len(keys) == 0 || keys[0] != "best" {
		t.Errorf("档位选择器该以 best 开头：%v", keys)
	}
	if keys[len(keys)-1] != "audio" {
		t.Errorf("「仅音频」该在尾巴上：%v", keys)
	}
	if !strings.Contains(p.Presets[0].Label, "1080") {
		t.Errorf("最佳那颗该带上高度，实得 %q", p.Presets[0].Label)
	}
	if p.Cookie.Site != "tiktok" {
		t.Errorf("cookies 统计没带上站点：%+v", p.Cookie)
	}
}

func TestNoYtdlpFallbackOnlyForTerminalVerdicts(t *testing.T) {
	// 未开播与地区被封是"这条链接的终局"：再敲一次 yt-dlp 只会多等十几秒并给出
	// 同一句错。其余失败仍要回落。
	for _, code := range []string{"live_idle", "geo_block"} {
		if !noYtdlpFallback(&model.ProbeError{Code: code}) {
			t.Errorf("%s 该判成不必回落", code)
		}
	}
	for _, code := range []string{"extract_fail", "network", "timeout", "need_verify"} {
		if noYtdlpFallback(&model.ProbeError{Code: code}) {
			t.Errorf("%s 不该拦住回落", code)
		}
	}
}

func TestTiktokFailSplitsThreeVerdicts(t *testing.T) {
	// 三类失败的处置完全不同，混成一句"网络失败"会把人指去查代理端口（§21.7）。
	// 话术必须来自 errorsx 那张表 —— 这里只验分流，不重抄一遍句子。
	cases := []struct {
		err  error
		code string
	}{
		{tiktok.ErrNotLive, "live_idle"},
		{fmt.Errorf("读页面：%w", tiktok.ErrGeoBlock), "geo_block"},
		{tiktok.ErrUnreachable, "extract_fail"},
		{errors.New("connection reset by peer"), "extract_fail"},
	}
	for _, c := range cases {
		fail := tiktokFail(c.err)
		if fail.Code != c.code {
			t.Errorf("%v 判成 %s，应为 %s", c.err, fail.Code, c.code)
		}
		if fail.Error == "" {
			t.Errorf("%s 那句结论是空的（errorsx 表里没有这个码？）", c.code)
		}
	}
	// 未开播与地区封锁的处置文字要与其他调用方**同一份**：errorsx.Verdict 是唯一来源。
	if got, _ := errorsx.Verdict("live_idle"); got == "" {
		t.Error("errorsx 里没有 live_idle 的话术，verdict 只会给出空句子")
	}
	// 终局判据要能和上面的分类对上：未开播与地区封锁都不该再回落。
	if !noYtdlpFallback(tiktokFail(tiktok.ErrNotLive)) {
		t.Error("未开播被判成需要回落，等于让同一条链接白跑两次")
	}
	if !noYtdlpFallback(tiktokFail(tiktok.ErrGeoBlock)) {
		t.Error("地区封锁被判成需要回落，换 yt-dlp 走的还是同一个出口")
	}
}

// 站点原话是中文、英文还是日文都无所谓 —— 判据走的是与 yt-dlp 同一张表，
// 表里没有时保留原话而不是编一句中文猜测。
func TestNativeFailReusesTheSamePatternTable(t *testing.T) {
	douyinVerify := nativeFail(errors.New("抖音返回：请完成安全验证后继续"), "")
	if douyinVerify.Code != "need_verify" {
		t.Errorf("中文验证页没走同一张表：%+v", douyinVerify)
	}
	unknown := nativeFail(errors.New("some brand new refusal 0xdead"), "")
	if unknown.Code != "extract_fail" || !strings.Contains(unknown.Error, "brand new refusal") {
		t.Errorf("认不出来时该保留站点原话并给一句处置，实得 %+v", unknown)
	}
	if unknown.Advice != adviceFallback {
		t.Errorf("处置该是这一路特有的那句，实得 %q", unknown.Advice)
	}
}

func TestQualityLabelCoversBothNamingSchemes(t *testing.T) {
	// 抖音页面版叫 FULL_HD1、接口版叫 ORIGIN，TikTok 用小写 origin —— 三处都得
	// 认成"原画"，只认一套会让最高的那档在界面上显示成原始档位名（§21.10 踩过）。
	for q, want := range map[string]string{
		"ORIGIN": "原画", "FULL_HD1": "原画", "origin": "原画",
		"HD1": "高清", "hd": "高清", "SD2": "标清", "LD": "流畅",
		"": "默认", "UNKNOWN_X": "UNKNOWN_X",
	} {
		if got := qualityLabel(q); got != want {
			t.Errorf("qualityLabel(%q)=%q，应为 %q", q, got, want)
		}
	}
	for q, want := range map[string]int{"ORIGIN": 1080, "FULL_HD1": 1080, "BD": 1080, "HD": 720, "SD1": 540, "LD": 360, "别的": 0} {
		if got := qualityHeight(q); got != want {
			t.Errorf("qualityHeight(%q)=%d，应为 %d", q, got, want)
		}
	}
}

func TestHeightOfResolutionRejectsGarbage(t *testing.T) {
	for in, want := range map[string]int{
		// "720×1280" 那个乘号是两个字节：按字节下标切会把它拦腰切断，
		// 所以只认 ASCII 的 x（两个站点给的也都是这一种）。
		"1920x1080": 1080, "640X480": 480, "720×1280": 0, "": 0, "1080": 0,
		"x1080": 0, "1920x": 0, "1920xabc": 0, "1920x99999": 0,
	} {
		if got := heightOfResolution(in); got != want {
			t.Errorf("heightOfResolution(%q)=%d，应为 %d", in, got, want)
		}
	}
}

// TikTok 自研通路只认直播间页：/video/、/photo/ 这类点播形状会被 roomURLOf
// 改写成 /live，把点播劫持成「等开播」甚至录下整个直播间。闸在 fetch 之前 ——
// 形状不对直接交回 yt-dlp，不许浪费一次注定失败的取流。
func TestNativeLiveIgnoresTikTokVOD(t *testing.T) {
	calls := stubTiktok(t, func(string) (*tiktok.LiveInfo, error) {
		t.Error("点播链接不该触发 TikTok 取流")
		return nil, nil
	})
	for _, u := range []string{
		"https://www.tiktok.com/@someone/video/7423456789012345678",
		"https://www.tiktok.com/@someone/photo/7423456789012345678",
		"https://www.tiktok.com/@someone", // 主页不是直播间
	} {
		if p, fail := nativeLive(u, config.Settings{}); p != nil || fail != nil {
			t.Errorf("%s 该交回 yt-dlp：%v / %v", u, p, fail)
		}
	}
	if *calls != 0 {
		t.Errorf("取流被调了 %d 次，应为 0", *calls)
	}
}

// 正控：直播间形状（含尾部斜杠 —— IsLiveURL 认 /live 结尾，闸不许抹掉这条活路）
// 照常进自研路，取流被调恰好一次。
func TestNativeLiveStillTakesTikTokLive(t *testing.T) {
	calls := stubTiktok(t, func(string) (*tiktok.LiveInfo, error) {
		return &tiktok.LiveInfo{IsLive: true, Anchor: "主播-uid", Title: "标题"}, nil
	})
	for _, u := range []string{
		"https://www.tiktok.com/@someone/live",
		"https://www.tiktok.com/@someone/live/",
	} {
		p, fail := nativeLive(u, config.Settings{})
		if fail != nil || p == nil {
			t.Fatalf("%s 直播间形状该进自研通路：%v / %v", u, p, fail)
		}
	}
	if *calls != 2 {
		t.Errorf("取流该被调 2 次（两个形状各一次），实际 %d", *calls)
	}
}

// ---------------------------------------------------------------------------
// X Spaces（11-13）：把 KeyError('metadata') 那条死路换成自研取流之后的回归测试
// ---------------------------------------------------------------------------

const (
	xSpaceTestURL  = "https://x.com/i/spaces/1mdrEyrzjRKokb?s=20"
	xSpaceTestM3U8 = "https://prod-fastly-p.video.pscp.tv/Transcoding/v1/hls/audio-space/playlist.m3u8?type=replay"
)

func stubXSpace(t *testing.T, fn func(id string) (*xSpaceInfo, error)) *int {
	t.Helper()
	old := fetchXSpace
	var calls int
	fetchXSpace = func(id, _, _ string) (*xSpaceInfo, error) {
		calls++
		return fn(id)
	}
	t.Cleanup(func() { fetchXSpace = old })
	return &calls
}

func TestXSpaceIDOnlyMatchesSpacePages(t *testing.T) {
	// 这条 14 位 id 就是 11-13 那个 KeyError('metadata') 的原链接。yt-dlp 的
	// {13} 定长正则会把它截成 1mdrEyrzjRKok，查到不存在的 Space；实测 13 位 id
	// 回的 audioSpace 只剩 is_subscribed。绝不能退回 13 位定长。
	if got := xSpaceID(xSpaceTestURL); got != "1mdrEyrzjRKokb" {
		t.Fatalf("14 位 Space id 被截断了：%q", got)
	}
	for u, want := range map[string]string{
		xSpaceTestURL:                                "1mdrEyrzjRKokb",
		"https://x.com/i/spaces/1mdrEyrzjRKokb":      "1mdrEyrzjRKokb",
		"https://twitter.com/i/spaces/1OwxWwQOPlNxQ": "1OwxWwQOPlNxQ",
		"https://x.com/240y_k/status/1234567890":     "",
		"https://x.com/i/spaces/":                    "",
		"https://x.com/i/spaces/abc":                 "",
	} {
		if got := xSpaceID(u); got != want {
			t.Errorf("%s 的 Space id 应为 %q，实际 %q", u, want, got)
		}
	}
}

// X 的普通推文不能被自研通路截走，否则连 yt-dlp 都不敲了。
func TestXSpaceLeavesNonSpaceLinksToYtdlp(t *testing.T) {
	calls := stubXSpace(t, func(string) (*xSpaceInfo, error) {
		return nil, fmt.Errorf("不该被调用")
	})
	if p, fail := nativeLive("https://x.com/240y_k/status/1234567890", config.Settings{}); p != nil || fail != nil {
		t.Errorf("普通推文该交回 yt-dlp：%v / %v", p, fail)
	}
	if *calls != 0 {
		t.Errorf("取流被调了 %d 次，应为 0", *calls)
	}
}

// 正在播的 Space：预览必须带上 Manifest + SplitTracks，engine.liveTracksArgs 才会
// 把它判给 ffmpeg 直吃清单那条通路；格式行得是音频，不能标成视频。
func TestXSpaceLiveBuildsRecordablePreview(t *testing.T) {
	calls := stubXSpace(t, func(id string) (*xSpaceInfo, error) {
		if id != "1mdrEyrzjRKokb" {
			t.Errorf("id 解析错了：%q", id)
		}
		return &xSpaceInfo{
			ID: id, Title: "おゆスペ", Creator: "西尾夕香",
			Running: true, Manifest: xSpaceTestM3U8,
			Thumbnail: "https://pbs.twimg.com/profile_images/x_400x400.jpg",
		}, nil
	})
	p, fail := nativeLive(xSpaceTestURL, config.Settings{})
	if fail != nil || p == nil {
		t.Fatalf("Space 直播该出预览：%v / %+v", p, fail)
	}
	if *calls != 1 {
		t.Errorf("取流该被调 1 次，实际 %d", *calls)
	}
	if p.Manifest != xSpaceTestM3U8 || !p.SplitTracks || !p.IsLive {
		t.Errorf("这三个字段决定能否交给 ffmpeg 录制：manifest=%q split=%v live=%v",
			p.Manifest, p.SplitTracks, p.IsLive)
	}
	if len(p.Formats) != 1 || p.Formats[0].Kind != "audio" || p.Formats[0].VCodec != "" {
		t.Errorf("Space 只有音频，格式行不该标成视频：%+v", p.Formats)
	}
	for _, pr := range p.Presets {
		if strings.Contains(pr.Label, "0p") {
			t.Errorf("纯音频不该冒出 0p 档位：%q", pr.Label)
		}
	}
	if p.Thumbnail == "" || p.Title != "おゆスペ" || p.Creator != "西尾夕香" {
		t.Errorf("标题/主播/封面没带出来：%+v", p)
	}
	for _, h := range p.Gating {
		if h.Code == "space_replay" {
			t.Error("正在播的 Space 不该标成回放")
		}
	}
}

// 已结束但有回放：仍然得走同一条录制通路（yt-dlp 老路打不通 api.x.com），
// 同时界面上说清楚录的是回放不是实时直播。回放清单带 ENDLIST，总时长要从
// 清单算出来 —— 预览才有片长、录制进度才有分母（12-27 用户报）。
func TestXSpaceEndedReplayStaysRecordable(t *testing.T) {
	stubXSpace(t, func(id string) (*xSpaceInfo, error) {
		return &xSpaceInfo{ID: id, Title: "回放", Creator: "主播", Running: false, Manifest: xSpaceTestM3U8}, nil
	})
	oldFetch := fetchPlaylistBody
	fetchPlaylistBody = func(_ config.Settings, _, manifest string) (string, error) {
		if manifest != xSpaceTestM3U8 {
			t.Errorf("该按取到的清单地址读时长：%q", manifest)
		}
		return "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:3.5,\na.aac\n#EXTINF:3.5,\nb.aac\n#EXT-X-ENDLIST\n", nil
	}
	t.Cleanup(func() { fetchPlaylistBody = oldFetch })
	p, fail := nativeLive(xSpaceTestURL, config.Settings{})
	if fail != nil || p == nil {
		t.Fatalf("有回放的 Space 该出预览：%v / %+v", p, fail)
	}
	if p.Manifest != xSpaceTestM3U8 || !p.SplitTracks {
		t.Fatal("回放也必须能交给 ffmpeg 通路，否则又回到打不通的 yt-dlp 老路")
	}
	if p.DurationSec != 7 || p.Duration == "" {
		t.Errorf("回放总时长该从清单算出来：%v %q", p.DurationSec, p.Duration)
	}
	if !p.Window.Checked || p.Window.Complete == nil || !*p.Window.Complete {
		t.Errorf("回放清单已 ENDLIST，窗口该标成完整：%+v", p.Window)
	}
	found := false
	for _, h := range p.Gating {
		if h.Code == "space_replay" {
			found = true
		}
		if h.Code == "live_now" {
			t.Error("回放不该同时提示「正在直播 / 没有整期成品」")
		}
	}
	if !found {
		t.Error("已结束的 Space 要写明「录的是完整回放」")
	}
}

// 正在播的 Space 没有分母：不许去读清单算一个假时长，进度保持「已录多久」。
func TestXSpaceRunningHasNoDuration(t *testing.T) {
	stubXSpace(t, func(id string) (*xSpaceInfo, error) {
		return &xSpaceInfo{ID: id, Title: "正在播", Creator: "主播", Running: true, Manifest: xSpaceTestM3U8}, nil
	})
	oldFetch := fetchPlaylistBody
	fetchPlaylistBody = func(_ config.Settings, _, _ string) (string, error) {
		t.Error("正在播的 Space 不该去算回放时长")
		return "#EXTM3U\n#EXTINF:3.0,\na.aac\n", nil
	}
	t.Cleanup(func() { fetchPlaylistBody = oldFetch })
	p, fail := nativeLive(xSpaceTestURL, config.Settings{})
	if fail != nil || p == nil {
		t.Fatalf("正在播的 Space 该出预览：%v / %+v", p, fail)
	}
	if p.DurationSec != 0 || p.Duration != "" {
		t.Errorf("正在播的 Space 不该有片长：%v %q", p.DurationSec, p.Duration)
	}
}

// 自研腿查不到 Space（audioSpace 空壳 / metadata 为空）要说人话：成因是已删/
// 私密/要登录，不是 yt-dlp 的 id 截断 —— 自研把完整 id 原样发出去，截断归因
// 在这条腿上不成立（16 轮 W4 拆双码）。
func TestXSpaceMissingMetadataIsActionable(t *testing.T) {
	stubXSpace(t, func(string) (*xSpaceInfo, error) {
		return nil, errXSpaceUnavailable
	})
	_, fail := nativeLive(xSpaceTestURL, config.Settings{})
	if fail == nil {
		t.Fatal("该给出失败结论")
	}
	if fail.Code != "space_unavailable" {
		t.Errorf("应归 space_unavailable，实际 %s", fail.Code)
	}
	said := fail.Error + fail.Advice
	if !strings.Contains(said, "已删除") && !strings.Contains(said, "登录") {
		t.Errorf("结论要说出真实成因（已删除/要登录）：%q / %q", fail.Error, fail.Advice)
	}
	if strings.Contains(said, "截断") {
		t.Errorf("自研腿不截 id，不该拿截断说事：%q / %q", fail.Error, fail.Advice)
	}
	if strings.Contains(said, "回落到 yt-dlp") {
		t.Errorf("X 这条路的处置不能叫人回落到必失败的老路：%q / %q", fail.Error, fail.Advice)
	}
}

func TestXSpaceNotStartedIsLiveIdle(t *testing.T) {
	stubXSpace(t, func(string) (*xSpaceInfo, error) { return nil, errXSpaceNotStarted })
	_, fail := nativeLive(xSpaceTestURL, config.Settings{})
	if fail == nil || fail.Code != "live_idle" {
		t.Fatalf("未开播是状态不是故障，实际 %+v", fail)
	}
}

// X 亲口给的两句内容判词（查不到 / 已结束无回放）是终局：yt-dlp 读的是同一份
// metadata，回落再敲一次门只会白烧一轮（16 轮 W4）。
func TestXSpaceContentVerdictsAreTerminal(t *testing.T) {
	if !noYtdlpFallback(xSpaceFail(errXSpaceUnavailable)) {
		t.Error("查不到（已删/私密/要登录）被判成需要回落，等于白烧一轮")
	}
	if !noYtdlpFallback(xSpaceFail(errXSpaceEnded)) {
		t.Error("已结束且无回放被判成需要回落，等是等不回来的")
	}
}

// Space 失败不许改道扫图：Space 页在 ImageCapable 名单里（x.com 为图文帖而进），
// 但它是录音室不是图页，任何失败都要原样说，改道只会扫出一堆头像图（16 轮 W4）。
func TestSpaceFailuresNeverRerouteToPictures(t *testing.T) {
	space := "https://x.com/i/spaces/1mdrEyrzjRKokb"
	for _, code := range []string{"extract_fail", "unsupported", "not_found"} {
		if got := errorsx.AsNoVideo(code, space); got != code {
			t.Errorf("Space 页的 %s 失败被折成了 %s，改道扫图只会扫出头像图", code, got)
		}
	}
	// 正控：普通推文（图帖）的 extract_fail 仍折 no_video —— 护栏不许牵连既有活路。
	tweet := "https://x.com/240y_k/status/123"
	if got := errorsx.AsNoVideo("extract_fail", tweet); got != "no_video" {
		t.Errorf("普通推文的 extract_fail 该折 no_video（护栏牵连了既有行为），实际 %s", got)
	}
}

// 手工验证用：NAGI_X_SPACE_REAL=1 才打真实 X 接口（默认跳过，不进日常测试）。
// 需要本机代理 socks5://127.0.0.1:7897 与 data/cookies/twitter.txt。
func TestXSpaceLiveRealNetwork(t *testing.T) {
	if os.Getenv("NAGI_X_SPACE_REAL") == "" {
		t.Skip("手工验证用：设 NAGI_X_SPACE_REAL=1 才打真实 X 接口")
	}
	// go test 的 cwd 是 internal/ytdlp，config.Root 会落到包目录底下，
	// data/cookies/twitter.txt 就找不到了（表现是空体 403）。手工验证要指回项目根。
	root := os.Getenv("NAGI_ROOT")
	if root == "" {
		var err error
		if root, err = filepath.Abs(filepath.Join("..", "..")); err != nil {
			t.Fatal(err)
		}
	}
	config.SetRoot(root)
	egress := os.Getenv("NAGI_X_SPACE_PROXY")
	if egress == "" {
		egress = "socks5://127.0.0.1:7897"
	}
	p, fail := nativeLive(xSpaceTestURL, config.Settings{Proxy: egress})
	if fail != nil {
		t.Fatalf("真实解析失败：%+v", fail)
	}
	if p == nil || !strings.Contains(p.Manifest, ".m3u8") {
		t.Fatalf("没拿到 HLS 清单：%+v", p)
	}
	t.Logf("title=%q creator=%q live=%v manifest=%s", p.Title, p.Creator, p.IsLive, p.Manifest)
}

// parseXSpaceHTTP 只认输出里**最后一条** __NAGI_HTTP__ 标记：-w 的状态码写在
// 尾巴上，body 原样里就算混进同样的标记串也不能把它当尾巴（16 轮 W5 抽取钉）。
func TestParseXSpaceHTTP(t *testing.T) {
	if b, err := parseXSpaceHTTP("HELLO\n__NAGI_HTTP__200"); err != nil || string(b) != "HELLO" {
		t.Fatalf("正常回包应原样出 body：%v", err)
	}
	if b, _ := parseXSpaceHTTP("A\n__NAGI_HTTP__200\nB\n__NAGI_HTTP__200"); string(b) != "A\n__NAGI_HTTP__200\nB" {
		t.Fatalf("body 里混入标记串也应只认最后一条")
	}
	for _, code := range []string{"401", "403"} {
		_, err := parseXSpaceHTTP("denied\n__NAGI_HTTP__" + code)
		if err == nil || !strings.Contains(err.Error(), "Sign in to confirm") || !strings.Contains(err.Error(), code) {
			t.Fatalf("401/403 该借 need_login 话术并带状态码：%v", err)
		}
		if c, _, _ := errorsx.Classify(err.Error()); c != "need_login" {
			t.Fatalf("401/403 应归 need_login，实际 %s", c)
		}
	}
	if _, err := parseXSpaceHTTP("boom\n__NAGI_HTTP__500"); err == nil || !strings.Contains(err.Error(), "HTTP Error 500") {
		t.Fatalf("非 2xx 该报 HTTP Error：%v", err)
	}
	if _, err := parseXSpaceHTTP("no marker at all"); err == nil || !strings.Contains(err.Error(), "读不出状态") {
		t.Fatalf("无标记该报错：%v", err)
	}
}

// buildXSpaceCurlArgs 的 argv 契约：直连必须真的直连（--noproxy *，别被宿主
// 环境变量接管）；带出口才给 --proxy；六条身份头 + 可选 csrf；cookie 文件只给
// 路径不给内容本体；target 永远是最后一个位置参数（16 轮 W5 抽取钉）。
func TestBuildXSpaceCurlArgs(t *testing.T) {
	target := "https://x.com/i/api/graphql/HPEisOmj1epUNLCWTYhUWw/AudioSpaceById?variables=x"

	direct := buildXSpaceCurlArgs("", target, "", false)
	j := strings.Join(direct, "\x00")
	if !strings.Contains(j, "--noproxy\x00*") || strings.Contains(j, "--proxy") {
		t.Errorf("直连该用 --noproxy * 且不许有 --proxy：%v", direct)
	}
	if last := direct[len(direct)-1]; last != target {
		t.Errorf("target 该是最后一个位置参数，实际末位 %q", last)
	}

	proxied := buildXSpaceCurlArgs("socks5://127.0.0.1:7897", target, "", false)
	j = strings.Join(proxied, "\x00")
	if !strings.Contains(j, "--proxy\x00socks5://127.0.0.1:7897") || strings.Contains(j, "--noproxy") {
		t.Errorf("带出口该用 --proxy 且保形（NormalizeProxy），不许有 --noproxy：%v", proxied)
	}

	withCSRF := buildXSpaceCurlArgs("", target, "abc123", true)
	j = strings.Join(withCSRF, "\x00")
	for _, frag := range []string{
		"--max-time\x0025",
		"Authorization: Bearer " + xSpaceBearer,
		"x-twitter-auth-type: OAuth2Session",
		"x-twitter-active-user: yes",
		"x-twitter-client-language: en",
		"Referer: https://x.com/",
		"User-Agent: " + xUserAgent,
		"x-csrf-token: abc123",
		"-b\x00" + cookies.Path("twitter"),
	} {
		if !strings.Contains(j, frag) {
			t.Errorf("argv 里缺 %q：%v", frag, withCSRF)
		}
	}

	noCSRF := buildXSpaceCurlArgs("", target, "", false)
	if strings.Contains(strings.Join(noCSRF, "\x00"), "x-csrf-token") {
		t.Errorf("csrf 为空就不该有 x-csrf-token 头：%v", noCSRF)
	}
}

// xSpaceGraphQLURL 的构参钉子：isMetatagsQuery 与 withReplays=true 必须在 ——
// 前者是元数据入口，后者决定已结束的 Space 还能拿到回放流（16 轮 W5 抽取钉）。
func TestXSpaceGraphQLURL(t *testing.T) {
	got := xSpaceGraphQLURL("1mdrEyrzjRKokb")
	if !strings.HasPrefix(got, xSpaceGraphQL+"?") {
		t.Fatalf("该挂在 %s 上：%s", xSpaceGraphQL, got)
	}
	if !strings.Contains(got, "%22isMetatagsQuery%22%3Atrue") {
		t.Errorf("构参里没有 isMetatagsQuery=true：%s", got)
	}
	if !strings.Contains(got, "%22withReplays%22%3Atrue") {
		t.Errorf("构参里没有 withReplays=true（回放会拿不到）：%s", got)
	}
	if !strings.Contains(got, "%22id%22%3A%221mdrEyrzjRKokb%22") {
		t.Errorf("构参里没有完整的 Space id（截断会查到空房间）：%s", got)
	}
}
