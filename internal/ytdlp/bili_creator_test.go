package ytdlp

import (
	"testing"

	"nagi/internal/model"
)

// 问主播名的闸门：只有「B 站 + 直播 + 名字缺失」三条同时成立才发请求。
// 点播、别的站点、已经有名字的，一次网络请求都不许多打。
func TestNeedsBiliCreator(t *testing.T) {
	const live = "https://live.bilibili.com/1741666338"
	cases := []struct {
		name string
		p    *model.Preview
		url  string
		want bool
		why  string
	}{
		{"B站直播+占位", &model.Preview{IsLive: true, Creator: "—"}, live, true, "占位符等于没名字"},
		{"B站直播+空", &model.Preview{IsLive: true}, live, true, "空也要补"},
		{"B站直播+已有名字", &model.Preview{IsLive: true, Creator: "此去昭昭"}, live, false, "有名字就别再打"},
		{"B站点播", &model.Preview{IsLive: false, Creator: "—"}, "https://www.bilibili.com/video/BV1xx", false, "点播不需要"},
		{"别的站直播", &model.Preview{IsLive: true, Creator: "—"}, "https://www.youtube.com/watch?v=x", false, "只补 B 站"},
		{"空预览", nil, live, false, "nil 不许 panic"},
	}
	for _, c := range cases {
		if got := needsBiliCreator(c.p, c.url); got != c.want {
			t.Errorf("%s：应 %v，实得 %v（%s）", c.name, c.want, got, c.why)
		}
	}
}

// 预取只对 B 站直播房间发起：点播、别的站、带尾部斜杠的直播链接都按预期判。
func TestBiliCreatorPrefetchable(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://live.bilibili.com/1741666338", true},
		{"https://live.bilibili.com/6/", true},
		{"https://www.bilibili.com/video/BV1xx", false},
		{"https://www.youtube.com/watch?v=x", false},
		{"https://live.douyin.com/123", false},
		{"not a url", false},
	}
	for _, c := range cases {
		if got := biliCreatorPrefetchable(c.url); got != c.want {
			t.Errorf("biliCreatorPrefetchable(%q) = %v, want %v", c.url, got, c.want)
		}
	}
}
