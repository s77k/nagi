package engine

import "testing"

func TestQualityLabelSamples(t *testing.T) {
	cases := []struct {
		h    int
		fps  float64
		want string
	}{
		{1080, 60, "1080p60"}, {1080, 29.97, "1080p30"}, {1080, 59.94, "1080p60"},
		{2160, 60, "4K60"}, {2160, 30, "4K30"}, {1440, 60, "2K60"},
		{720, 30, "720p30"}, {240, 30, "240p30"}, {480, 0, "480p"},
		{0, 60, ""},
	}
	for _, c := range cases {
		if got := qualityLabel(c.h, c.fps); got != c.want {
			t.Errorf("qualityLabel(%d, %v) = %q, want %q", c.h, c.fps, got, c.want)
		}
	}
}

// 竖屏是这里最容易写错的地方：ffmpeg 输出 2160x3840 是竖着的 4K，
// 只取第二个数会得到 3840，标签直接错一档。
func TestShortSide(t *testing.T) {
	cases := []struct {
		w, v, want int
	}{
		{1920, 1080, 1080}, // 横屏 1080p
		{3840, 2160, 2160}, // 横屏 4K
		{1080, 1920, 1080}, // 竖屏 1080p
		{2160, 3840, 2160}, // 竖屏 4K
		{1080, 1080, 1080}, // 方形
		{0, 720, 720},      // 只有一边有值
		{0, 0, 0},
	}
	for _, c := range cases {
		if got := shortSide(c.w, c.v); got != c.want {
			t.Errorf("shortSide(%d, %d) = %d, want %d", c.w, c.v, got, c.want)
		}
	}
}
