package errorsx

import "testing"

// TestLiveSiteJudgements 钉住直播取流这几条判据的归属。
// ⚠ 429 / Too Many Requests 表里面本来就有（码 rate_limited），别再新造一个
// 同义码 —— 造出来也只能排在后面、永远命中不到。
func TestLiveSiteJudgements(t *testing.T) {
	cases := []struct{ in, want string }{
		{"We regret to inform you that we have discontinued operating TikTok in your region.", "geo_block"},
		{"抖音：请完成验证后再试", "need_verify"},
		{"安全验证未通过", "need_verify"},
		{"操作频繁，请稍后再试", "rate_limited"},
		{"HTTP Error 429: Too Many Requests", "rate_limited"},
	}
	for _, c := range cases {
		code, _, _ := Classify(c.in)
		if code != c.want {
			t.Errorf("%q -> %s，期望 %s", c.in, code, c.want)
		}
	}
}
