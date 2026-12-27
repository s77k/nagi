package ytdlp

import (
	"testing"

	"nagi/internal/model"
)

func TestWindowDurationNeverBecomesLiveProgramLength(t *testing.T) {
	growing := 15.0 // 5 片 × 3 秒的滑动窗口，10-30 实测 lv351698550
	p := &model.Preview{IsLive: true, Window: model.Window{Checked: true, DurationSec: growing}}
	fillDurationFromWindow(p)
	if p.DurationSec != 0 {
		t.Errorf("直播还在长就被填了片长：%v（界面上会是 %s）", p.DurationSec, p.Duration)
	}

	completed := true
	back := &model.Preview{Window: model.Window{Checked: true, Complete: &completed, DurationSec: 2640}}
	fillDurationFromWindow(back)
	if back.DurationSec != 2640 || back.Duration == "" {
		t.Errorf("回看（整场都在盘上）该填的没填：%+v", back)
	}

	// 站点自己给了时长时，窗口的数不许覆盖它
	got := &model.Preview{DurationSec: 100, Duration: "1 分 40 秒",
		Window: model.Window{Complete: &completed, DurationSec: 2640}}
	fillDurationFromWindow(got)
	if got.DurationSec != 100 {
		t.Errorf("已有的实测时长被窗口数顶掉了：%v", got.DurationSec)
	}
}

func TestSplitTracksOnlyWhenNoFormatCarriesBoth(t *testing.T) {
	one := func(kind string) []model.Format { return []model.Format{{Kind: kind}} }
	const master = "https://api.cdn.m3u8"
	if !liveSplitTracks(&model.Preview{IsLive: true, Formats: one("video"), Manifest: master}) {
		t.Error("只有画面档位、又拿到了 master 清单的直播该标成分流")
	}
	if liveSplitTracks(&model.Preview{IsLive: true, Formats: one("combined"), Manifest: master}) {
		t.Error("有一档画面+声音都在，就不是分流")
	}
	if liveSplitTracks(&model.Preview{IsLive: false, Formats: one("video"), Manifest: master}) {
		t.Error("点播不参与这个判断")
	}
	if liveSplitTracks(&model.Preview{IsLive: true, Formats: one("video")}) {
		t.Error("没有 master 清单就不许标分流 —— 那条通路跑不起来，标了就是虚报（B 站直播实测）")
	}
	if liveSplitTracks(&model.Preview{IsLive: true, Manifest: master}) {
		t.Error("一档都没列出来时不许瞎标")
	}
	// 只有声音的直播不是"分轨"：radiko 的时间平移给三档全是 audio，那三档是
	// 镜像站（tf-c / tf-f / dr-wowza），不是画面与声音两条轨（11-03 实测）。
	audioOnly := []model.Format{
		{FormatID: "tf-c", Kind: "audio", VCodec: "none"},
		{FormatID: "tf-f", Kind: "audio", VCodec: "none"},
		{FormatID: "dr-wowza", Kind: "audio", VCodec: "none"},
	}
	if liveSplitTracks(&model.Preview{IsLive: true, Formats: audioOnly, Manifest: master}) {
		t.Error("纯音频直播被标成了分轨 —— 会走错通路，还会摆出一个不存在的画面轨")
	}
	// 画面/声音两条 variant 的直播（nico 生放送）仍然是分轨。
	split := []model.Format{
		{FormatID: "hls-720", Kind: "video", VCodec: "avc1"},
		{FormatID: "hls-audio", Kind: "audio"},
	}
	if !liveSplitTracks(&model.Preview{IsLive: true, Formats: split, Manifest: master}) {
		t.Error("画面 + 声音两条 variant 应继续判成分轨")
	}
}

func TestPlaceholderCoverIsNotAPresentCover(t *testing.T) {
	// nico 生放送真的把这个地址填在 thumbnail 上，而它自己回 404。
	if !deadPlaceholderThumb("https://secure-dcdn.cdn.nimg.jp/comch/community-icon/64x64/404.jpg") {
		t.Error("没认出占位图")
	}
	if !deadPlaceholderThumb("https://example.com/x/404.PNG") {
		t.Error("大小写没算")
	}
	for _, u := range []string{
		"https://cdn-generated.seiga.nicovideo.jp/thumb/watch/lv351698550",
		"https://i.ytimg.com/vi/UskHvLfcQMI/maxresdefault.jpg",
		"https://example.com/404/not-the-file.jpg",
	} {
		if deadPlaceholderThumb(u) {
			t.Errorf("真封面被误杀：%q", u)
		}
	}
}

// 端到端一点：整条 BuildPreview 走完，卡片上不该再挂那张必然取不到的图。
func TestBuildPreviewDropsThePlaceholderCover(t *testing.T) {
	info := map[string]any{
		"id":        "lv351698550",
		"title":     "おかえりって言って‼️",
		"extractor": "niconico:live",
		"is_live":   true,
		"thumbnail": "https://secure-dcdn.cdn.nimg.jp/comch/community-icon/64x64/404.jpg",
		"thumbnails": []any{
			map[string]any{"url": "https://secure-dcdn.cdn.nimg.jp/comch/community-icon/64x64/404.jpg", "width": 64.0, "height": 64.0},
		},
	}
	p := BuildPreview(info, "https://live.nicovideo.jp/watch/lv351698550")
	if p.Thumbnail != "" {
		t.Errorf("占位图还留着当封面：%q", p.Thumbnail)
	}
}

// masterManifest 从档位里抓 master（multivariant）清单：取第一条 .m3u8 的
// manifest_url，不把 DASH 的 .mpd 误当 HLS，没有就空（下载侧照旧走老路）。
func TestMasterManifestPicksFirstHLS(t *testing.T) {
	mk := func(id, mu string) map[string]any {
		m := map[string]any{"format_id": id}
		if mu != "" {
			m["manifest_url"] = mu
		}
		return m
	}
	info := map[string]any{"formats": []any{
		mk("super_high", "https://dcdn.example/multivariant/variant.m3u8?tok=1"),
		mk("audio_high", "https://dcdn.example/multivariant/variant.m3u8?tok=1"),
	}}
	if got := masterManifest(info); got != "https://dcdn.example/multivariant/variant.m3u8?tok=1" {
		t.Errorf("该取第一条 m3u8 manifest_url，取到 %q", got)
	}
	// 只有 DASH：不能把 .mpd 当 HLS 清单交出去（ffmpeg 的 hls demuxer 吃不了）。
	dash := map[string]any{"formats": []any{
		mk("dash-1", "https://dcdn.example/manifest.mpd"),
	}}
	if got := masterManifest(dash); got != "" {
		t.Errorf("DASH 的 mpd 不该当清单：%q", got)
	}
	// 空 / 缺字段：空串，调用方按"不适用"处理。
	for _, c := range []map[string]any{
		{},
		{"formats": []any{mk("plain", "")}},
		{"formats": nil},
	} {
		if got := masterManifest(c); got != "" {
			t.Errorf("没有清单时该回空串：%q", got)
		}
	}
}
