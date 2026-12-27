package ytdlp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// live_cap 决定取材页要不要摆「从开头」这个按钮，所以它必须和站点能力表
// 一致：YouTube / Twitch 可回溯，ニコニコ生放送 / B站 / X 只能从当前时刻起。
// 判定不能依赖网络，否则代理一断这个契约就没人守了。
func TestBuildPreviewLiveCap(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"https://www.youtube.com/watch?v=abc", "dvr"},
		{"https://youtu.be/abc", "dvr"},
		{"https://www.twitch.tv/someone", "dvr"},
		{"https://live.nicovideo.jp/watch/lv351628819", "live"},
		{"https://live.bilibili.com/12345", "live"},
		{"https://x.com/i/broadcasts/1abc", "live"},
		{"https://www.nicovideo.jp/watch/sm9", "live"},
		{"https://example.com/whatever", ""},
	}
	for _, c := range cases {
		p := BuildPreview(map[string]any{}, c.url)
		if p.LiveCap != c.want {
			t.Fatalf("%s：live_cap 应为 %q，实际 %q", c.url, c.want, p.LiveCap)
		}
	}
}

// fakeSidecar lays out the tree the PO-token helper needs: bin\bgutil-pot.exe,
// bin\node.exe and plugins\<包名>\yt_dlp_plugins\extractor.
func fakeSidecar(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	old := config.Root
	config.SetRoot(root)
	t.Cleanup(func() { config.SetRoot(old) })
	for _, p := range []string{
		filepath.Join(root, "bin"),
		filepath.Join(root, "plugins", "bgutil-ytdlp-pot-provider", "yt_dlp_plugins", "extractor"),
	} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{
		filepath.Join(root, "bin", "bgutil-pot.exe"),
		filepath.Join(root, "bin", "node.exe"),
	} {
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// 救援回合的参数就是「token 到底有没有被生成」的分界线：--plugin-dirs 的层级、
// cli_path、fetch_pot=always 少任何一项，yt-dlp 都会安静地不带 token 跑完，
// 表现成「站点要登录」而不是报错。这里不联网，只把参数钉住。
func TestRescueArgsCarryTheSidecar(t *testing.T) {
	root := fakeSidecar(t)
	// auto_proxy 关掉，避免这个测试去联网探测出口。
	s := config.Settings{PoToken: true, Proxy: "socks5://127.0.0.1:7897"}
	url := "https://www.youtube.com/watch?v=jNQXAC9IVRw"

	plain := strings.Join(baseArgs(s, url, false), " ")
	if strings.Contains(plain, "--plugin-dirs") {
		t.Errorf("平时那一回合不该挂边车：%s", plain)
	}
	if !strings.Contains(plain, "--proxy socks5://127.0.0.1:7897") {
		t.Errorf("代理应原样带上：%s", plain)
	}

	rescue := strings.Join(BaseArgsWith(s, url, true), " ")
	for _, want := range []string{
		"--plugin-dirs " + filepath.Join(root, "plugins"),
		"youtube:player_client=web;fetch_pot=always",
		"youtubepot-bgutilcli:cli_path=" + filepath.ToSlash(filepath.Join(root, "bin", "bgutil-pot.exe")),
	} {
		if !strings.Contains(rescue, want) {
			t.Errorf("救援回合缺少 %q", want)
		}
	}
	// 11-29 全修 P1：跳过观看页会丢 Data Sync ID，GVS PO Token 铸不出。
	if strings.Contains(rescue, "player_skip") {
		t.Errorf("救援回合不能跳过观看页：%s", rescue)
	}

	// 少 scheme 的写法是最常见的手填形态，必须补全后再交给 yt-dlp。
	bare := strings.Join(baseArgs(config.Settings{
		PoToken: true, Proxy: "127.0.0.1:7897"}, url, false), " ")
	if !strings.Contains(bare, "--proxy http://127.0.0.1:7897") {
		t.Errorf("缺 scheme 的代理没补全：%s", bare)
	}
}

// 边车缺一半时宁可不挂：指向不存在的程序，每次解析都要白等一次 provider 超时。
func TestRescueArgsDropWhenSidecarIncomplete(t *testing.T) {
	root := fakeSidecar(t)
	if err := os.RemoveAll(filepath.Join(root, "plugins")); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(BaseArgsWith(config.Settings{PoToken: true},
		"https://www.youtube.com/watch?v=jNQXAC9IVRw", true), " ")
	if strings.Contains(args, "--plugin-dirs") {
		t.Errorf("插件目录没了就不该再挂参数：%s", args)
	}
}

// 「能不能回到开播」的逐流判据 —— 喂清单原文就能验，不用真去联网取。
//
// 三档结论里最重要的一档是**空串**：清单里没有 #EXT-X-MEDIA-SEQUENCE 这一行就是
// 没有证据，必须回"不知道"，由界面按站点能力兜底。把"不知道"当成"能"或"不能"都
// 是猜：猜"能"会重下一整场从没要的内容，猜"不能"会白白砍掉一个本来能用的按钮。
func TestJudgePlaylistRewindVerdict(t *testing.T) {
	dvr := "https://manifest.googlevideo.com/api/manifest/hls_variant/x/1/playlist_type/DVR/m3u8"
	live := "https://manifest.googlevideo.com/api/manifest/hls_variant/x/1/playlist_type/Live/m3u8"
	cases := []struct {
		name, body, url, want string
		seq                   int
		seen                  bool
	}{
		{"序号 0：窗口还没滚掉开头", "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:4.0,\na.ts\n", dvr, "yes", 0, true},
		{"序号 1：有的编码器从 1 起算，同样算够得到", "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:4.0,\na.ts\n", dvr, "yes", 1, true},
		{"序号很大：开头已经滚出窗口", "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:4211\n#EXTINF:4.0,\na.ts\n", dvr, "no", 4211, true},
		{"清单已 ENDLIST：整期都在清单里", "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:9\n#EXTINF:4.0,\na.ts\n#EXT-X-ENDLIST\n", dvr, "yes", 9, true},
		{"没有那一行 → 没证据，老实回空", "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\na.ts\n", dvr, "", 0, false},
		{"playlist_type/Live 也没那一行 → 同样回空", "#EXTM3U\n#EXTINF:4.0,\na.ts\n", live, "", 0, false},
	}
	for _, c := range cases {
		seq, seen, dvrFlag, complete, rewind := judgePlaylist(c.body, c.url)
		if rewind != c.want {
			t.Errorf("%s：结论该是 %q，实际 %q", c.name, c.want, rewind)
		}
		if seq != c.seq || seen != c.seen {
			t.Errorf("%s：序号读错 seq=%d seen=%v（要 %d/%v）", c.name, seq, seen, c.seq, c.seen)
		}
		if want := strings.Contains(strings.ToUpper(c.url), "PLAYLIST_TYPE/DVR"); dvrFlag != want {
			t.Errorf("%s：playlist_type 读错 dvr=%v", c.name, dvrFlag)
		}
		if c.want == "yes" && c.body != "" && !complete && seq > 1 && c.seen {
			t.Errorf("%s：不该既判 yes 又滚掉了开头", c.name)
		}
	}
}

// yt-dlp 失败退出的 stdout 里仍可能带着规范页面地址：Instagram /share/<码> 被
// 跟随跳转展开成 /p/<短码>/ 后因图片帖无视频格式而失败，webpage_url 就是
// gallery-dl 认得的帖子地址。非 http(s) 或没有该字段时一律回空。
func TestResolvedURLFromStdout(t *testing.T) {
	const realOut = `{"_type":"playlist","id":"C1v2Djfv4Ck","webpage_url":"https://www.instagram.com/p/C1v2Djfv4Ck/?fqnt=1&utm_source=ig_web_copy_link","entries":[null,null]}`
	if got := resolvedURLFromStdout(realOut); got != "https://www.instagram.com/p/C1v2Djfv4Ck/?fqnt=1&utm_source=ig_web_copy_link" {
		t.Errorf("应取到 webpage_url，实际 %q", got)
	}
	for _, bad := range []string{
		"",
		"not json",
		`{"webpage_url":"javascript:alert(1)"}`,
		`{"webpage_url":""}`,
		`{"id":"x"}`,
	} {
		if got := resolvedURLFromStdout(bad); got != "" {
			t.Errorf("%q 不该取到规范地址：%q", bad, got)
		}
	}
}

// X Space 回放（twitter:spaces）的清单带 ENDLIST，总时长必须读出来：预览才有
// 片长、录制进度才有分母；还在播的 Space 没有 ENDLIST，不许造片长。
func TestCheckWindowSpacesFillsDurationOnlyForCompleteReplay(t *testing.T) {
	oldFetch := fetchPlaylistBody
	t.Cleanup(func() { fetchPlaylistBody = oldFetch })
	const m3u8 = "https://prod-fastly-p.video.pscp.tv/Transcoding/v1/hls/audio-space/playlist.m3u8?type=replay"
	formats := []any{map[string]any{
		"format_id": "0", "url": m3u8, "protocol": "m3u8", "vcodec": "none", "acodec": "aac",
	}}
	info := map[string]any{
		"extractor": "twitter:spaces", "extractor_key": "TwitterSpaces",
		"live_status": "was_live", "formats": formats,
	}
	fetchPlaylistBody = func(_ config.Settings, _, u string) (string, error) {
		if u != m3u8 {
			t.Errorf("该读音频档的 m3u8：%q", u)
		}
		return "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:3.008,\na.aac\n#EXTINF:3.008,\nb.aac\n#EXT-X-ENDLIST\n", nil
	}
	p := &model.Preview{IsLive: false, LiveStatus: "was_live"}
	w := CheckWindow(info, config.Settings{}, p, "https://x.com/u/status/1")
	if !w.Checked || w.Complete == nil || !*w.Complete || w.DurationSec != 6 {
		t.Fatalf("回放窗口应从清单读到完整与时长：%+v", w)
	}
	p.Window = w
	fillDurationFromWindow(p)
	if p.DurationSec != 6 || p.Duration == "" {
		t.Errorf("回放时长该填进预览：%v %q", p.DurationSec, p.Duration)
	}

	fetchPlaylistBody = func(_ config.Settings, _, _ string) (string, error) {
		return "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:900\n#EXTINF:3.0,\na.aac\n", nil
	}
	liveInfo := map[string]any{
		"extractor": "twitter:spaces", "extractor_key": "TwitterSpaces",
		"live_status": "is_live", "is_live": true, "formats": formats,
	}
	lp := &model.Preview{IsLive: true, LiveStatus: "is_live"}
	lw := CheckWindow(liveInfo, config.Settings{}, lp, "https://x.com/u/status/1")
	if lw.Complete == nil || *lw.Complete {
		t.Errorf("还在播的 Space 不能判成完整：%+v", lw)
	}
	lp.Window = lw
	fillDurationFromWindow(lp)
	if lp.DurationSec != 0 {
		t.Errorf("正在播的 Space 不许从窗口造片长：%v", lp.DurationSec)
	}
}

// Human 的口径：十进制（1000 进位）与 yt-dlp / 文件管理器一致，单位串到 G 截止。
// 老实现按 1024 算，同一个 1.5 GB 的文件界面上会写出另一个数。
func TestHuman(t *testing.T) {
	cases := []struct {
		v    float64
		want string
	}{
		{234000000, "234.0 MB"},
		{999, "999 B"},
		{1000, "1.0 KB"},
		{1500000000, "1.5 G"},
		{1, "1 B"},
		{0, "—"},
		{-100, "—"},
	}
	for _, c := range cases {
		if got := Human(c.v); got != c.want {
			t.Errorf("Human(%v)=%q，应为 %q", c.v, got, c.want)
		}
	}
}

// 平台显示名不再直接裸露 yt-dlp 的提取器键：Twitch 直播是 TwitchStream，
// 与素材库、自研预览里的站点名统一成 Twitch。
func TestBuildPreviewPlatformUsesSiteLabel(t *testing.T) {
	cases := []struct {
		name, url, key, want string
	}{
		{"Twitch 直播", "https://www.twitch.tv/someone", "TwitchStream", "Twitch"},
		{"Twitch 回放", "https://www.twitch.tv/videos/123", "TwitchVod", "Twitch"},
		{"B 站直播", "https://live.bilibili.com/12345", "BiliLive", "哔哩哔哩"},
		{"不认识站点回退提取器键", "https://example.com/x", "SomeCustom", "SomeCustom"},
	}
	for _, c := range cases {
		p := BuildPreview(map[string]any{"extractor_key": c.key}, c.url)
		if p.Platform != c.want {
			t.Errorf("%s：平台应为 %q，实际 %q", c.name, c.want, p.Platform)
		}
	}
}

// Twitch 直播的「从开头」走本场回放，不按 HLS 序号判；预览卡要给得出起点选择，
// 不能因为提取器键叫 TwitchStream 就被归进普通视频分支。
func TestCheckWindowTwitchLiveOffersFromStart(t *testing.T) {
	info := map[string]any{
		"extractor": "twitch:stream", "extractor_key": "TwitchStream",
		"live_status": "is_live", "is_live": true,
		"formats": []any{map[string]any{"url": "https:///x.m3u8"}},
	}
	p := &model.Preview{IsLive: true, LiveStatus: "is_live", LiveCap: "dvr"}
	w := CheckWindow(info, config.Settings{}, p, "https://www.twitch.tv/someone")
	if !w.Checked || w.Rewind != "yes" || w.Complete == nil || *w.Complete {
		t.Fatalf("Twitch 直播窗口结论不对：%+v", w)
	}
	if w.Note == "" || !strings.Contains(w.Note, "直接录制") {
		t.Errorf("窗口说明该保留直播正在进行的状态：%q", w.Note)
	}
}

// 抖音点播依赖插件补 Argus 头：baseArgs 必须把 plugins 目录挂给 yt-dlp，
// 且其它站点平时不挂（不被 YouTube PO token 的救援回合误伤）。
func TestDouyinArgsCarryArgusPlugin(t *testing.T) {
	root := fakeSidecar(t)
	dy := strings.Join(baseArgs(config.Settings{}, "https://www.douyin.com/video/7696107398611717403", false), " ")
	if !strings.Contains(dy, "--plugin-dirs "+filepath.Join(root, "plugins")) {
		t.Errorf("抖音解析/下载没挂插件目录：%s", dy)
	}
	other := strings.Join(baseArgs(config.Settings{}, "https://example.com/x", false), " ")
	if strings.Contains(other, "--plugin-dirs") {
		t.Errorf("其它站点不该挂插件目录：%s", other)
	}
}
