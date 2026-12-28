package ytdlp

import (
	"testing"
)

// 抖音原声页（/music/<id>）经插件解析后 yt-dlp 只回单条 mp3（没有 formats 数组）。
// BuildPreview 必须把它补成一条 audio 档位，否则预览卡没有任何格式行。
func TestBuildPreviewSingleAudioInfo(t *testing.T) {
	info := map[string]any{
		"id":            "7717695908791470882",
		"title":         "@冷少一点都不冷创作的原声",
		"uploader":      "冷少一点都不冷",
		"duration":      float64(29),
		"url":           "https://lf9-music-east.douyinstatic.com/obj/ies-music-hj/7717696026144000825.mp3",
		"ext":           "mp3",
		"vcodec":        "none",
		"acodec":        "mp3",
		"format_id":     "0",
		"format":        "0 - audio only",
		"thumbnail":     "https://p3-pc.douyinpic.com/a.jpeg",
		"webpage_url":   "https://www.douyin.com/music/7717695908791470882",
		"extractor_key": "DouyinMusic",
	}
	p := BuildPreview(info, "https://www.douyin.com/music/7717695908791470882")
	if len(p.Formats) != 1 {
		t.Fatalf("单音频 info 应补出 1 条格式，实际 %d 条", len(p.Formats))
	}
	f := p.Formats[0]
	if f.Kind != "audio" || f.Height != 0 {
		t.Fatalf("应判成 audio 档：%+v", f)
	}
	if p.DurationSec != 29 || p.Title != "@冷少一点都不冷创作的原声" {
		t.Fatalf("标题/时长不对：%+v", p)
	}
	// 预设里至少要有仅音频项；best 也要在（下载时 -f ba/b 能落到唯一格式）。
	var hasAudio, hasBest bool
	for _, pr := range PresetsFor(p.Formats, "douyin", false) {
		if pr.Key == "audio" {
			hasAudio = true
		}
		if pr.Key == "best" {
			hasBest = true
		}
	}
	if !hasAudio || !hasBest {
		t.Fatalf("预设缺项：%+v", PresetsFor(p.Formats, "douyin", false))
	}
}
