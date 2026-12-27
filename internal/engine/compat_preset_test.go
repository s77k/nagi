package engine

import (
	"strings"
	"testing"

	"nagi/internal/ytdlp"
)

// 只有「解析结果明确说不是直播」的 X / YouTube 任务才换成 H.264+AAC 兼容档。
// 直播、批量入队（没有解析结果）都保留原选择器 —— 这条闸门一旦松掉，
// YouTube 直播会被拆成视频轨+音频轨分开下，声音就没了（§7.1）。
func TestAddPicksCompatibleBestOnlyForKnownVOD(t *testing.T) {
	tempRoot(t)
	e := newEngine()

	vod := e.Add("https://www.youtube.com/watch?v=abc", "best", "", false, false,
		map[string]any{"is_live": false})
	if !strings.Contains(vod.Selector, "vcodec^=avc") || !strings.Contains(vod.Selector, "acodec^=mp4a") {
		t.Fatalf("YouTube 点播应使用兼容档，实际 %q", vod.Selector)
	}

	live := e.Add("https://www.youtube.com/watch?v=live", "best", "", false, false,
		map[string]any{"is_live": true})
	if live.Selector != ytdlp.PresetByKey("best").Selector {
		t.Fatalf("直播必须保留原选择器，实际 %q", live.Selector)
	}

	batch := e.Add("https://www.youtube.com/watch?v=batch", "best", "", false, false, nil)
	if batch.Selector != ytdlp.PresetByKey("best").Selector {
		t.Fatalf("没有解析结果的批量任务必须保守，实际 %q", batch.Selector)
	}

	other := e.Add("https://www.bilibili.com/video/BV1xx411c7mD", "best", "", false, false,
		map[string]any{"is_live": false})
	if other.Selector != ytdlp.PresetByKey("best").Selector {
		t.Fatalf("非 X/YouTube 站点不该被改写，实际 %q", other.Selector)
	}
}
