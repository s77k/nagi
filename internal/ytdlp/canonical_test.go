package ytdlp

import "testing"

func TestCanonicalURLDouyinModal(t *testing.T) {
	// 用户 10-31 的真实链接（Unsupported URL 的现场）。
	got := CanonicalURL("https://www.douyin.com/user/self?from_tab_name=main&modal_id=7700104667904199936&showTab=post")
	want := "https://www.douyin.com/video/7700104667904199936"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	// 弹窗挂在任意页面上都一样折。
	if got := CanonicalURL("https://www.douyin.com/?recommend=1&modal_id=1234567890123456789"); got != "https://www.douyin.com/video/1234567890123456789" {
		t.Errorf("推荐页弹窗没折：%s", got)
	}
}

func TestCanonicalURLLeavesEverythingElseAlone(t *testing.T) {
	for _, u := range []string{
		"https://www.douyin.com/video/7700104667904199936",
		"https://www.bilibili.com/video/BV11BHw66ECU/",
		"https://live.bilibili.com/6",
		"https://www.douyin.com/user/self?showTab=post",
		"",
	} {
		if got := CanonicalURL(u); got != u {
			t.Errorf("%q 该原样返回，实得 %q", u, got)
		}
	}
	// 顺手把纯空白折成空串（TrimSpace 的语义），不算改动。
	if got := CanonicalURL("   "); got != "" {
		t.Errorf("空白该折成空串，实得 %q", got)
	}
}

// radiko 的分享链接（/share/?sid=&t=）yt-dlp 不认，只认 #!/ts/ 播放页。
// 两种顺序的查询参数都要折对；缺参数就原样交出去（让 yt-dlp 去报错）。
func TestCanonicalURLFoldsRadikoShare(t *testing.T) {
	cases := map[string]string{
		"https://radiko.jp/share/?sid=LFR&t=20261102203000":     "https://radiko.jp/#!/ts/LFR/20261102203000",
		"https://radiko.jp/share/?t=20261102203000&sid=LFR":     "https://radiko.jp/#!/ts/LFR/20261102203000",
		"https://www.radiko.jp/share/?sid=LFR&t=20261102203000": "https://radiko.jp/#!/ts/LFR/20261102203000",
		"https://radiko.jp/#!/ts/LFR/20261102203000":            "https://radiko.jp/#!/ts/LFR/20261102203000",
		"https://radiko.jp/share/?sid=LFR":                      "https://radiko.jp/share/?sid=LFR",
		"https://example.com/share/?sid=LFR&t=20261102203000":   "https://example.com/share/?sid=LFR&t=20261102203000",
	}
	for in, want := range cases {
		if got := CanonicalURL(in); got != want {
			t.Errorf("CanonicalURL(%q)\n  应为 %q\n  实际 %q", in, want, got)
		}
	}
}

// 各站镜像域 / 页面壳 / 官方短域的离线归一（不联网）：所有常见链接写法都要折到
// 同一份规范地址，识别门槛、防撞与台账唯一键才认得出它们是同一条。
func TestCanonicalURLSiteVariants(t *testing.T) {
	cases := map[string]string{
		// Instagram：镜像域、用户名层、/reels/ 别名、/share/ 保留分享形态
		"https://instagr.am/p/DRejTnnk6Yn/":                                "https://www.instagram.com/p/DRejTnnk6Yn/",
		"https://m.instagram.com/p/DRejTnnk6Yn/":                           "https://www.instagram.com/p/DRejTnnk6Yn/",
		"https://www.instagram.com/aoki_hina_official/p/DRejTnnk6Yn/":      "https://www.instagram.com/p/DRejTnnk6Yn/",
		"https://www.instagram.com/aoki_hina_official/reel/AbCdEf1/?hl=en": "https://www.instagram.com/reel/AbCdEf1/",
		"https://www.instagram.com/reels/AbCdEf1/":                         "https://www.instagram.com/reel/AbCdEf1/",
		"https://www.instagram.com/share/D-cmfxvVf":                        "https://www.instagram.com/share/D-cmfxvVf/",
		"https://www.instagram.com/aoki_hina_official/":                    "https://www.instagram.com/aoki_hina_official/",
		// X：镜像域、/i/web/ 旧网页形、媒体序号与追踪参数
		"https://twitter.com/user/status/123?s=20&t=abc":     "https://x.com/user/status/123",
		"https://mobile.twitter.com/user/status/123/photo/1": "https://x.com/user/status/123",
		"https://x.com/user/status/123/video/1":              "https://x.com/user/status/123",
		"https://x.com/user/statuses/123":                    "https://x.com/user/status/123",
		"https://x.com/i/web/status/123":                     "https://x.com/i/web/status/123",
		"https://twitter.com/i/web/status/123":               "https://x.com/i/web/status/123",
		"https://x.com/i/status/123":                         "https://x.com/i/status/123",
		"https://twitter.com/i/spaces/1mdrEyrzjRKokb?s=20":   "https://x.com/i/spaces/1mdrEyrzjRKokb?s=20",
		"https://twitter.com/i/broadcasts/1vOxwABCDEFGH":     "https://x.com/i/broadcasts/1vOxwABCDEFGH",
		"https://twitter.com/someone/live":                   "https://x.com/someone/live",
		"https://x.com/i/broadcasts/1vOxwABCDEFGH":           "https://x.com/i/broadcasts/1vOxwABCDEFGH",
		// B 站：动态页壳、m 站镜像；b23.tv 短链要联网展开，离线原样
		"https://t.bilibili.com/1224559768153096199":           "https://www.bilibili.com/opus/1224559768153096199",
		"https://www.bilibili.com/dynamic/1224559768153096199": "https://www.bilibili.com/opus/1224559768153096199",
		"https://m.bilibili.com/video/BV1fXsn69EFe/?p=2":       "https://www.bilibili.com/video/BV1fXsn69EFe/?p=2",
		"https://b23.tv/AbCdEf1":                               "https://b23.tv/AbCdEf1",
		"https://m.bilibili.com/dynamic/123?from=share":        "https://www.bilibili.com/opus/123",
		"https://t.bilibili.com/123abc":                        "https://t.bilibili.com/123abc",
		"ftp://x.com/user/status/123":                          "ftp://x.com/user/status/123",
		// YouTube：镜像域与 embed / v 旧写法
		"https://www.youtube-nocookie.com/embed/jNQXAC9IVRw?list=PL1&start=12": "https://www.youtube.com/watch?list=PL1&start=12&v=jNQXAC9IVRw",
		"https://www.youtube.com/embed/jNQXAC9IVRw?list=PL1":                   "https://www.youtube.com/watch?list=PL1&v=jNQXAC9IVRw",
		"https://m.youtube.com/watch?v=jNQXAC9IVRw":                            "https://www.youtube.com/watch?v=jNQXAC9IVRw",
		"https://music.youtube.com/watch?v=jNQXAC9IVRw&list=RD":                "https://www.youtube.com/watch?v=jNQXAC9IVRw&list=RD",
		"https://www.youtube.com/embed/jNQXAC9IVRw":                            "https://www.youtube.com/watch?v=jNQXAC9IVRw",
		"https://www.youtube.com/v/jNQXAC9IVRw":                                "https://www.youtube.com/watch?v=jNQXAC9IVRw",
		"https://youtu.be/jNQXAC9IVRw":                                         "https://youtu.be/jNQXAC9IVRw",
		"https://www.youtube.com/@NASA/live":                                   "https://www.youtube.com/@NASA/live",
		// niconico：nico.ms 官方短域（投稿 / 生放送）
		"https://nico.ms/sm9":         "https://www.nicovideo.jp/watch/sm9",
		"https://nico.ms/lv351628819": "https://live.nicovideo.jp/watch/lv351628819",
		// 抖音：iesdouyin 分享页（视频 / 图文 / 图集）
		"https://www.iesdouyin.com/share/video/7700104667904199936":  "https://www.douyin.com/video/7700104667904199936",
		"https://www.iesdouyin.com/share/note/7721336434518725499":   "https://www.douyin.com/note/7721336434518725499",
		"https://www.iesdouyin.com/share/slides/7721336434518725499": "https://www.douyin.com/note/7721336434518725499",
		"https://www.douyin.com/music/7717695908791470882":           "https://www.douyin.com/music/7717695908791470882",
		"https://v.douyin.com/abc123/":                               "https://v.douyin.com/abc123/",
		// Twitch：m 站镜像
		"https://m.twitch.tv/shroud": "https://www.twitch.tv/shroud",
	}
	for in, want := range cases {
		if got := CanonicalURL(in); got != want {
			t.Errorf("CanonicalURL(%q)\n  应为 %q\n  实际 %q", in, want, got)
		}
	}
}

// 批量入队没有解析结果，ExternalIDOf 要从 URL 里抠出各站编号；新增的分享形态
// （Instagram 短码、X 推文号、TikTok 视频号、nico.ms、X 网页形）都要认得。
func TestExternalIDOfSiteVariants(t *testing.T) {
	cases := map[string]string{
		"https://www.bilibili.com/video/BV1fXsn69EFe/":                  "BV1fXsn69EFe",
		"https://www.bilibili.com/video/av170001/":                      "av170001",
		"https://youtu.be/jNQXAC9IVRw?t=3":                              "jNQXAC9IVRw",
		"https://www.youtube.com/shorts/jNQXAC9IVRw":                    "jNQXAC9IVRw",
		"https://live.nicovideo.jp/watch/lv351628819":                   "lv351628819",
		"https://nico.ms/sm9":                                           "sm9",
		"https://www.douyin.com/video/7700104667904199936":              "7700104667904199936",
		"https://www.douyin.com/user/self?modal_id=7700104667904199936": "7700104667904199936",
		"https://www.douyin.com/note/7721336434518725499":               "7721336434518725499",
		"https://www.douyin.com/music/7717695908791470882":              "7717695908791470882",
		"https://www.iesdouyin.com/share/note/7721336434518725499":      "7721336434518725499",
		"https://www.instagram.com/p/DRejTnnk6Yn/":                      "DRejTnnk6Yn",
		"https://www.instagram.com/share/D-cmfxvVf":                     "D-cmfxvVf",
		"https://x.com/aoki__hina/status/2049313465358266402":           "2049313465358266402",
		"https://x.com/i/web/status/2049313465358266402":                "2049313465358266402",
		"https://x.com/i/spaces/1mdrEyrzjRKokb?s=20":                    "1mdrEyrzjRKokb",
		"https://www.tiktok.com/@someone/video/7423456789012345678":     "7423456789012345678",
		"https://www.tiktok.com/@someone/photo/7423456789012345678":     "7423456789012345678",
		"https://www.twitch.tv/videos/1234567890":                       "1234567890",
		"https://clips.twitch.tv/Abcdef123":                             "Abcdef123",
		"https://example.com/nothing":                                   "",
	}
	for in, want := range cases {
		if got := ExternalIDOf(in); got != want {
			t.Errorf("ExternalIDOf(%q) = %q，应为 %q", in, got, want)
		}
	}
}
