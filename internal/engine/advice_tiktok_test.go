package engine

import (
	"strings"
	"testing"

	"nagi/internal/model"
)

// TikTok 直播"在播但识别成没播"和视频"地区不支持"都指向出口地区；
// 卡片上的建议必须把这个方向说清楚，不能只让人等开播。
func TestTikTokAdvicePointsAtEgressRegion(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	e.tasks["tk"] = &Task{ID: "tk", Site: "tiktok", Status: "error",
		Meta: model.Meta{}, StageSpans: map[string]float64{}}

	live := e.enrichAdvice("tk", "live_idle", "这个直播间现在没在开播")
	if !strings.Contains(live, "出口地区") || !strings.Contains(live, "日本") {
		t.Fatalf("TikTok 没播提示没指向地区：%q", live)
	}
	geo := e.enrichAdvice("tk", "geo_block", "内容在当前地区不可用")
	if !strings.Contains(geo, "出口地区") || !strings.Contains(geo, "cookies") {
		t.Fatalf("TikTok 地区限制提示不完整：%q", geo)
	}
	tls := e.enrichAdvice("tk", "tls_reset", "出口在握手中途把 TLS 掐断了")
	if !strings.Contains(tls, "TLS") || !strings.Contains(tls, "浏览器") {
		t.Fatalf("TikTok TLS 重置提示不完整：%q", tls)
	}
}
