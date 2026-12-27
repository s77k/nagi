package engine

import (
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// PCDN 过滤必须真的接进 buildArgs 的 -f，而不是只有一个没人调的助手函数。
// 只测 ytdlp.AvoidPCDN 会漏掉接线这一层（#114 那一族的教训）。
//
// 范围刻意收窄：**只有 B站 直播**。点播那条路现在能跑，不碰；YouTube 直播必须
// 保留原选择器（拆成 video-only+audio-only 会重演无声事故）。
func TestBuildArgsAvoidsPCDNOnlyForBilibiliLive(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()

	cases := []struct {
		name     string
		url      string
		site     string
		live     bool
		wantFilt bool
	}{
		{"B站直播·要过滤", "https://live.bilibili.com/23805029", "bilibili", true, true},
		{"B站点播·不碰", "https://www.bilibili.com/video/BV1xx", "bilibili", false, false},
		{"YouTube直播·不碰", "https://www.youtube.com/watch?v=x", "youtube", true, false},
		{"nico直播·不碰", "https://live.nicovideo.jp/watch/lv1", "niconico", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := New(func() config.Settings { return s })
			e.mu.Lock()
			e.tasks["t"] = &Task{ID: "t", URL: c.url, Site: c.site,
				Meta: model.Meta{ExternalID: "id1", Live: c.live, Title: "节目"}}
			e.mu.Unlock()

			args := e.buildArgs("t", c.url, "best", false, false, s)
			var sel string
			for i, a := range args {
				if a == "-f" && i+1 < len(args) {
					sel = args[i+1]
				}
			}
			if sel == "" {
				t.Fatalf("参数里没有 -f：%v", args)
			}
			has := strings.Contains(sel, ".mcdn.")
			if has != c.wantFilt {
				t.Errorf("PCDN 过滤=%v，期望 %v：%s", has, c.wantFilt, sel)
			}
			if c.wantFilt {
				// 回落段必须在：只给 PCDN 的房间不能因此被判成下不了。
				// 末尾是"原样回落"（LiveSelector 的语义）；fmp4 排除与 mcdn 躲避
				// 都必须逐子句上——第一组漏掉就会被 fmp4 的合并档抢先（10-31）。
				if !strings.HasSuffix(sel, "/best") {
					t.Errorf("末尾该保留原样回落，实得 %s", sel)
				}
				if strings.Count(sel, "[url!*=.mcdn.]") < 2 || strings.Count(sel, "[ext!~=fmp4]") < 2 {
					t.Errorf("每个子句都要带两个过滤，实得 %s", sel)
				}
			}
		})
	}
}
