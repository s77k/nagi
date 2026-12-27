package ytdlp

import (
	"strings"
	"testing"

	"nagi/internal/model"
)

// X / YouTube 的「最佳」= 最高一档 H.264 + AAC。参考项目的默认就是这组：
// 4K 往往只有 AV1/VP9 + Opus，合进 mp4 后 Windows 播放器与剪辑软件打不开。
func TestYouTubeBestIsCompatiblePair(t *testing.T) {
	formats := []model.Format{
		{FormatID: "399", Height: 2160, Kind: "video", VCodec: "av01.0.12M.08"},
		{FormatID: "137", Height: 1080, Kind: "video", VCodec: "avc1.640028"},
		{FormatID: "140", Kind: "audio", VCodec: "none"},
	}
	got := PresetsFor(formats, "youtube", false)
	if got[0].Key != "best" || got[0].Label != "最佳（1080p H.264）" {
		t.Fatalf("YouTube 最佳档应标成 1080p H.264，实际 %+v", got[0])
	}
	has2160 := false
	for _, p := range got {
		if p.Key == "h2160" {
			has2160 = true
		}
	}
	if !has2160 {
		t.Fatal("4K 档必须留在列表里，兼容优先不等于砍掉高画质")
	}
}

// 别的站点不跟着改：B 站之类仍按最高分辨率当「最佳」。
func TestOtherSitesKeepBestHeight(t *testing.T) {
	formats := []model.Format{
		{FormatID: "399", Height: 2160, Kind: "video", VCodec: "av01.0.12M.08"},
		{FormatID: "137", Height: 1080, Kind: "video", VCodec: "avc1.640028"},
		{FormatID: "140", Kind: "audio", VCodec: "none"},
	}
	got := PresetsFor(formats, "bilibili", false)
	if got[0].Label != "最佳（2160p）" {
		t.Fatalf("非 X/YouTube 的最佳档标签不该变，实际 %+v", got[0])
	}
}

// 没有音轨可配时不能假装兼容：标签仍报最高高度，实际选择器会落到
// 最后的 /bv*+ba/b 兜底。
func TestNoAudioTrackKeepsPlainBest(t *testing.T) {
	formats := []model.Format{
		{FormatID: "399", Height: 2160, Kind: "video", VCodec: "av01.0.12M.08"},
		{FormatID: "137", Height: 1080, Kind: "video", VCodec: "avc1.640028"},
	}
	got := PresetsFor(formats, "youtube", false)
	if got[0].Label != "最佳（2160p）" {
		t.Fatalf("没有音轨时不该标成兼容档，实际 %+v", got[0])
	}
}

func TestPresetForOnlyRewritesXAndYouTubeBest(t *testing.T) {
	for _, site := range []string{"youtube", "twitter"} {
		if s := PresetFor(site, "best", false).Selector; !strings.Contains(s, "vcodec^=avc") || !strings.Contains(s, "acodec^=mp4a") {
			t.Fatalf("%s 的最佳档应优先 H.264+AAC，实际 %q", site, s)
		}
		if got := PresetFor(site, "h1080", false); got != HeightPreset(1080) {
			t.Fatalf("%s 的显式高度档不该被改写，实际 %+v", site, got)
		}
	}
	if got := PresetFor("bilibili", "best", false); got != Presets[0] {
		t.Fatalf("B 站最佳档应保持原选择器，实际 %+v", got)
	}
}

// 直播不能套兼容档：YouTube 直播有合成轨，硬拆成视频轨+音频轨会退回
// 「视频永远下不完、音频根本不下」的老问题（§7.1 的 niconico 教训）。
func TestLiveKeepsPlainBest(t *testing.T) {
	formats := []model.Format{
		{FormatID: "137", Height: 1080, Kind: "video", VCodec: "avc1.640028"},
		{FormatID: "140", Kind: "audio", VCodec: "none"},
	}
	if got := PresetsFor(formats, "youtube", true); got[0].Label != "最佳（1080p）" {
		t.Fatalf("直播的最佳档不该标成 H.264 兼容档，实际 %+v", got[0])
	}
	if got := PresetFor("youtube", "best", true); got != Presets[0] {
		t.Fatalf("直播必须保留原选择器，实际 %+v", got)
	}
}

// BuildFormats 必须把 vcodec 带出来，兼容档的判据全靠它。
func TestBuildFormatsCarriesVCodec(t *testing.T) {
	raw := []any{
		map[string]any{"format_id": "137", "url": "https://example.com/v", "height": 1080.0, "vcodec": "avc1.640028", "acodec": "none", "ext": "mp4"},
	}
	got := BuildFormats(raw)
	if len(got) != 1 || got[0].VCodec != "avc1.640028" || got[0].Kind != "video" {
		t.Fatalf("vcodec 没带出来：%+v", got)
	}
}

// 格式行 detail 该写物理尺寸（宽×高），不该再拿物理像素冒充档位号：
// 夹具形状来自实测（B 站 30032：width 800 / height 450、format 自带档位名），
// 物理像素 450 与「480P 标清」里的档位号 480 是两套刻度，拼一个 450p 只会误导。
// 变异体：退回 heightText+"p" 旧拼法 —— Detail 含 450p，这支红。
func TestBuildFormatsWritesPhysicalSize(t *testing.T) {
	raw := []any{
		map[string]any{
			"format_id": "30032", "format": "480P 标清", "url": "https://example.com/v",
			"width": 800.0, "height": 450.0, "ext": "mp4", "tbr": 790.0,
			"vcodec": "avc1.640028", "acodec": "mp4a.40.2",
		},
	}
	got := BuildFormats(raw)
	if len(got) != 1 {
		t.Fatalf("该产出 1 条格式，实际 %+v", got)
	}
	if got[0].Label != "480P 标清" {
		t.Errorf("Label 该保留来源自带的档位名，实际 %q", got[0].Label)
	}
	if !strings.Contains(got[0].Detail, "800×450") {
		t.Errorf("Detail 该含物理尺寸 800×450，实际 %q", got[0].Detail)
	}
	if strings.Contains(got[0].Detail, "450p") {
		t.Errorf("Detail 不该拿物理像素拼 450p（档位号 480 是另一套刻度），实际 %q", got[0].Detail)
	}
}

// 只有 height 没有 width 时退回 Np 兜底，两个数都没有时落「—」占位：
// 变异体 1：兜底丢掉 "p" 后缀（1080 变裸数字）—— 第一支红；
// 变异体 2：空值兜底被改成空串再拼 "p"（出现 —p）—— 第二支红。
func TestBuildFormatsHeightOnlyFallsBackToP(t *testing.T) {
	heightOnly := BuildFormats([]any{
		map[string]any{"format_id": "137", "url": "https://example.com/v", "height": 1080.0, "ext": "mp4"},
	})
	if len(heightOnly) != 1 || !strings.Contains(heightOnly[0].Detail, "1080p") {
		t.Fatalf("只有 height 该退回 1080p 形态，实际 %+v", heightOnly)
	}
	if strings.Contains(heightOnly[0].Detail, "×") {
		t.Errorf("没有 width 不该出现 ×，实际 %q", heightOnly[0].Detail)
	}

	noSize := BuildFormats([]any{
		map[string]any{"format_id": "140", "url": "https://example.com/a", "ext": "m4a"},
	})
	if len(noSize) != 1 {
		t.Fatalf("该产出 1 条格式，实际 %+v", noSize)
	}
	if !strings.HasPrefix(noSize[0].Detail, "— · ") {
		t.Errorf("宽高全缺时 Detail 首段该是 — 占位，实际 %q", noSize[0].Detail)
	}
	if strings.Contains(noSize[0].Detail, "—p") {
		t.Errorf("— 后面不该再拼 p（出现 —p 是拼装错位），实际 %q", noSize[0].Detail)
	}
}
