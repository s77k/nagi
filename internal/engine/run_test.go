package engine

import "testing"

// TestBackoffFor 钉住错误风暴退避的形状：
// 偶发单条失败几乎不多等，成片失败才明显放慢，且有上限（不会越拖越长）。
func TestBackoffFor(t *testing.T) {
	cases := []struct {
		streak int
		want   float64 // 秒
	}{
		{1, 3},
		{2, 6},
		{5, 15},
		{20, 60},
		{50, 60}, // 上限：不能无限拖
	}
	for _, c := range cases {
		got := backoffFor(c.streak).Seconds()
		if got != c.want {
			t.Errorf("streak=%d -> %vs，期望 %vs", c.streak, got, c.want)
		}
	}
}
