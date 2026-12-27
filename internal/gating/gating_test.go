package gating

import (
	"strings"
	"testing"

	"nagi/internal/model"
)

// prev 造一个只有画质档位不同的预览。Formats 只填高度——gating 只看高度。
func prev(platform string, heights ...int) *model.Preview {
	p := &model.Preview{Platform: platform}
	for _, h := range heights {
		p.Formats = append(p.Formats, model.Format{FormatID: "f", Height: h})
	}
	return p
}

func hasCode(hints []model.Hint, code string) bool {
	for _, h := range hints {
		if h.Code == code {
			return true
		}
	}
	return false
}

func find(hints []model.Hint, code string) (model.Hint, bool) {
	for _, h := range hints {
		if h.Code == code {
			return h, true
		}
	}
	return model.Hint{}, false
}

// 这次要修的误报：320x240 的老视频（jNQXAC9IVRw 就是这种）被提示"要多登录才能拿 4K"。
// 天花板是"这个站最高能到多少"，推不出"这条视频还藏着更高档"，所以不该报受限。
func TestNativelyLowResIsNotReportedAsLocked(t *testing.T) {
	p := prev("youtube", 240, 144)
	p.Availability = ""

	hints := Hints(p, model.CookieStats{Exists: false})
	if hasCode(hints, "quality_locked") {
		t.Errorf("原生低分辨率不该报画质受限：%+v", hints)
	}
	// 但"没配登录态 + 现在能取到多少"这种客观信息仍然要给。
	h, ok := find(hints, "no_cookie")
	if !ok {
		t.Fatalf("没配登录态应当仍有一条提示：%+v", hints)
	}
	if !strings.Contains(h.Text, "240p") {
		t.Errorf("未配置登录态的提示里应当带上当前可见最高档：%q", h.Text)
	}
}

func TestOldBehaviorWouldHaveFlaggedIt(t *testing.T) {
	// 钉住"高度低于天花板"这个条件本身：它现在不能单独触发受限提示。
	p := prev("youtube", 240)
	p.Availability = "public"
	if hasCode(Hints(p, model.CookieStats{Exists: true}), "quality_locked") {
		t.Error("availability=public 时不该报受限，哪怕高度远低于站点天花板")
	}
}

// 真的被挡：顶层 availability 明确说了需要会员/付费/登录。
func TestRestrictedAvailabilityIsReported(t *testing.T) {
	cases := map[string]string{
		"needs_auth":      "需要登录",
		"premium_only":    "需要付费",
		"subscriber_only": "需要频道会员",
		"private":         "私有",
	}
	for avail, want := range cases {
		p := prev("youtube", 1080, 720)
		p.Availability = avail
		h, ok := find(Hints(p, model.CookieStats{Exists: false}), "quality_locked")
		if !ok {
			t.Errorf("%s 应当报画质受限", avail)
			continue
		}
		if !strings.Contains(h.Text, want) {
			t.Errorf("%s 的提示里应当写清原因「%s」：%q", avail, want, h.Text)
		}
		if !strings.Contains(h.Text, "1080p") {
			t.Errorf("%s 的提示里应当带上当前可见最高档：%q", avail, h.Text)
		}
		if h.Action != "login" {
			t.Errorf("%s 且未配登录态时应当是 login，得到 %q", avail, h.Action)
		}
	}
}

// 有登录态还被挡，就不是"去登录"能解决的了——别再指去设置页。
func TestRestrictedWithCookie(t *testing.T) {
	p := prev("youtube", 1080)
	p.Availability = "subscriber_only"
	h, _ := find(Hints(p, model.CookieStats{Exists: true}), "quality_locked")
	if h.Action != "none" {
		t.Errorf("已配登录态时 action 应为 none，得到 %q", h.Action)
	}
}

// 大小写：yt-dlp 的值理论上固定小写，但提取器改起来没商量，别让它悄悄失效。
func TestAvailabilityIsCaseInsensitive(t *testing.T) {
	p := prev("youtube", 1080)
	p.Availability = "NEEDS_AUTH"
	if !hasCode(Hints(p, model.CookieStats{Exists: false}), "quality_locked") {
		t.Error("availability 大小写不该影响判定")
	}
}

// unlisted 只是不公开列出，拿到链接照样满画质，不该算被挡。
func TestUnlistedIsNotRestricted(t *testing.T) {
	p := prev("youtube", 1080)
	p.Availability = "unlisted"
	if hasCode(Hints(p, model.CookieStats{Exists: true}), "quality_locked") {
		t.Error("unlisted 不算画质受限")
	}
}

// 不在天花板表里的站点，只要拿到了受限证据也要报——证据优先于站点常量表。
func TestUnknownSiteStillUsesEvidence(t *testing.T) {
	p := prev("somesite", 720)
	p.Availability = "needs_auth"
	h, ok := find(Hints(p, model.CookieStats{Exists: false}), "quality_locked")
	if !ok {
		t.Fatal("未知站点拿到受限证据也应当报")
	}
	if h.Advice == "" {
		t.Error("没有天花板表时也要给一句能操作的处置")
	}
}

// B站是"未登录封顶 480p"真的成立的站，这个信号不能一起砍掉。
// 实测：带 cookie 解析 BV1GJ411x7h7 也只有 480p，正是这个提示该出现的时候。
// 措辞是"落在未登录可见的档位区间"，不断言 cookie。
func TestBilibiliLoginCapIsStillReported(t *testing.T) {
	p := prev("bilibili", 480, 360)
	h, ok := find(Hints(p, model.CookieStats{Exists: false}), "quality_locked")
	if !ok {
		t.Fatal("B站刚好卡在未登录上限应当提示")
	}
	if !strings.Contains(h.Text, "480p") {
		t.Errorf("提示里应当带上当前可见最高档：%q", h.Text)
	}
	if h.Action != "login" {
		t.Errorf("应当指向登录：%q", h.Action)
	}
}

// 已配登录态还落在低档：cookie 是可操作项，但不能武断断言过期——
// 源本身只有 480P 时（BV1nW411V7vV）那是误报。
func TestBilibiliCapWithCookieKeepsCookieActionableButNotAsserted(t *testing.T) {
	p := prev("bilibili", 480)
	h, ok := find(Hints(p, model.CookieStats{Exists: true}), "quality_locked")
	if !ok {
		t.Fatal("已配登录态仍落在未登录档位区间应当提示")
	}
	if !strings.Contains(h.Advice, "cookie") {
		t.Errorf("advice 里 cookie 应仍是可操作项（更新 cookie 重新导出）：%q", h.Advice)
	}
	if strings.Contains(h.Advice, "多半是 cookie 过期") {
		t.Errorf("不许武断断言 cookie 过期（回填旧话术必红）：%q", h.Advice)
	}
	if h.Action != "login" {
		t.Errorf("action 应保持 login：%q", h.Action)
	}
}

// B站「480P 标清」的流实测 800×450：物理像素高 450 与 480 属同一档。
// 450 照样命中 ≤ 未登录上限的判定，但措辞不许说"正好卡在"，
// 配了 cookie 也不许武断断言过期。
func TestBilibiliPhysical450IsNotAStaleCookieVerdict(t *testing.T) {
	h, ok := find(Hints(prev("bilibili", 450, 360), model.CookieStats{Exists: true}), "quality_locked")
	if !ok {
		t.Fatal("450 ≤ 未登录上限 480，应当命中 quality_locked")
	}
	if !strings.Contains(h.Text, "450p") {
		t.Errorf("提示里应当带实测物理像素高 450p：%q", h.Text)
	}
	if strings.Contains(h.Text, "正好卡在") {
		t.Errorf("450 与 480 属同一档，措辞不许说「正好卡在」：%q", h.Text)
	}
	if strings.Contains(h.Advice, "多半是 cookie 过期") {
		t.Errorf("不许武断断言 cookie 过期：%q", h.Advice)
	}
}

// 未配登录态落在未登录档位区间：保留"源本身只有这一档就不用管"的豁免口径，
// 且指引先到网页端核实，而不是让人直接去导 cookie。
func TestBilibiliCapNoCookieKeepsSourceOnlyCaveat(t *testing.T) {
	h, ok := find(Hints(prev("bilibili", 480), model.CookieStats{Exists: false}), "quality_locked")
	if !ok {
		t.Fatal("未配登录态落在未登录档位区间应当提示")
	}
	if !strings.Contains(h.Advice, "只有这一档就不用管") {
		t.Errorf("advice 应保留源本身只有这一档的豁免口径：%q", h.Advice)
	}
	if !strings.Contains(h.Advice, "网页端") {
		t.Errorf("advice 应指引先到网页端核实：%q", h.Advice)
	}
}

// 高过未登录上限就说明登录态是生效的，不该再提示。
func TestAboveLoginCapIsNotReported(t *testing.T) {
	p := prev("bilibili", 1080, 720)
	if hasCode(Hints(p, model.CookieStats{Exists: true}), "quality_locked") {
		t.Error("1080p 说明登录态生效，不该再提示画质受限")
	}
}

// 直播没有"档位表"这一说，天花板比对对它没意义；这里只要求别把它当受限。
func TestLiveIsNotReportedAsLocked(t *testing.T) {
	p := prev("youtube", 1080)
	p.IsLive = true
	p.LiveStatus = "is_live"
	p.Availability = ""
	if hasCode(Hints(p, model.CookieStats{Exists: true}), "quality_locked") {
		t.Error("直播不该被判成画质受限")
	}
}
