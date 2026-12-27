// Package gating turns "I can't see 4K" into something the user can act on.
// It only compares against publicly known ceilings and never asserts a site's
// private API behaviour.
package gating

import (
	"strconv"
	"strings"

	"nagi/internal/model"
)

type ceiling struct {
	note  string
	needs string
	// loginCap > 0 表示"这个站可见的档位真的随登录态变化"：未登录时最高只到
	// loginCap。只有在这种站上，"实测最高档偏低"才推得出"登录态没生效"。
	// YouTube 不适用（填 0）：它不登录也把 4K 档全列出来，拿站点天花板去比
	// 只会冤枉原生低分辨率的老视频 —— 320x240 被提示"要多登录才能拿 4K"。
	loginCap int
}

var siteCeiling = map[string]ceiling{
	"bilibili":     {note: "B站公开档位：未登录 480p，登录 1080p，大会员 1080p 高码率 / 4K", needs: "登录，部分需大会员", loginCap: 480},
	"niconicolive": {note: "生放送免费回看常见 720p，会员/付费档可能有更高", needs: "会员或购买"},
	"niconico":     {note: "投稿视频常见 720p，会员可高画质", needs: "会员"},
	"youtube":      {note: "YouTube 通常不登录也能到 4K；看不到更高档多为年龄或会员限制", needs: "登录（仅这条真被限制时需要）"},
}

// restrictedAvailability 是 yt-dlp 顶层 availability 里真正代表"取不全"的几种。
// 实测（media/ 下的 .info.json + B站无 cookie 解析）：YouTube、B站、niconico 的
// 普通视频这个值一律是 null，只有被限制时才有值。所以空值 = 没证据 = 不许说被挡。
// "unlisted" 不在此列：不公开列出但拿到链接照样能满画质下。
var restrictedAvailability = map[string]string{
	"needs_auth":      "需要登录",
	"premium_only":    "需要付费",
	"subscriber_only": "需要频道会员",
	"private":         "私有",
}

func lookup(platform string) (ceiling, bool) {
	// extractor_key casing differs by site (Bilibili returns "BiliBili").
	c, ok := siteCeiling[strings.ToLower(platform)]
	return c, ok
}

// Hints returns the actionable badges for a preview.
func Hints(p *model.Preview, cookie model.CookieStats) []model.Hint {
	out := []model.Hint{}
	platform := p.Platform
	seen := 0
	for _, f := range p.Formats {
		if f.Height > seen {
			seen = f.Height
		}
	}
	ceil, hasCeil := lookup(platform)
	hasCookie := cookie.Exists

	// 站点级：只有"可见档位随登录态变化"的站（B站未登录封顶 480p）才比。
	// ⚠ 这里比的是物理像素高，不是站点档位号：B站「480P 标清」的流实测 800×450，
	// 450 与 480 属同一档，所以只说"落在未登录可见的档位区间"，不说"正好卡在 480p"；
	// 配了 cookie 也不许断言它过期 —— 源本身只有这一档时（BV1nW411V7vV：登录有效，
	// 这条也只给 480P/360P）那是误报，会让人反复去导 cookie。
	if hasCeil && ceil.loginCap > 0 && seen > 0 && seen <= ceil.loginCap {
		text := prefixHeight(seen) + "，落在 " + platform + " 未登录可见的档位区间"
		advice := ceil.note + "；先到网页端确认这条源本身有哪些档，只有这一档就不用管"
		if hasCookie {
			advice = "已配登录态：先到网页端确认这条源本身的最高清度；网页有更高档就更新 cookie 重新导出，网页也只有这些档就不用管。" + ceil.note
		}
		out = append(out, model.Hint{
			Code: "quality_locked", Text: text, Advice: advice, Action: "login",
		})
	}
	if reason, ok := restrictedAvailability[strings.ToLower(p.Availability)]; ok {
		action := "login"
		if hasCookie {
			action = "none"
		}
		text := "这条被标为「" + reason + "」"
		if seen > 0 {
			text += "，" + prefixHeight(seen)
		}
		advice := "先确认登录态再重新解析"
		if hasCeil {
			advice = ceil.note + "；需要：" + ceil.needs
		}
		out = append(out, model.Hint{
			Code:   "quality_locked",
			Text:   text,
			Advice: advice,
			Action: action,
		})
	}
	for _, f := range p.Formats {
		if f.HasDRM {
			out = append(out, model.Hint{Code: "drm", Text: "该链接含 DRM 加密档位",
				Advice: "本工具不处理加密内容，请在官方客户端观看", Action: "none"})
			break
		}
	}
	// 回看不完整：只对**有回看能力**的房间提示（YouTube DVR 这类——从开头
	// 录到的部分跟着清单走）；rewind=no 的直播间没有「开头」概念，这条只会
	// 与 live_now 重复三遍同一件事（11-22 直播卡实测：三条警示堆叠且矛盾）。
	// 回看进度提示只服务**非直播**的窗口计数（首映/预热页：窗口在涨、还不
	// 能录）。直播房间的状态与起点能力由 live_now 一条 + 卡上的录制起点选择
	// 器表达——原来 window_open/live_now/w.note 三条把同一件事说三遍（11-22
	// 直播卡实测），11-24 回归审查 L5 确认 rewind=yes 一侧也没治干净。
	if p.Window.Checked && p.Window.Complete != nil && !*p.Window.Complete &&
		p.LiveStatus != "is_live" && p.LiveStatus != "is_upcoming" {
		out = append(out, model.Hint{Code: "window_open", Text: "回看尚未完整：能从开头录到的部分以当前清单为准",
			Advice: "要整期成品就等档案完整；现在要就点上面的录制", Action: "retry_later"})
	}
	archiveReady := p.Window.Checked && p.Window.Complete != nil && *p.Window.Complete
	if (p.LiveStatus == "is_live" || p.LiveStatus == "is_upcoming") && !archiveReady {
		// is_live 与 is_upcoming 分开说（原来合成一句「正在直播或尚未开播」，
		// 两态各说各话）。起点能力交给卡上的录制起点选择器表达，这里不越位。
		// ⚠ is_upcoming 的 advice 不能指向「上面的录制」——全仓没有
		// --wait-for-video，对未开播链接入队会立即失败（11-24 回归审查 L6）。
		text, advice := "正在直播", "整期成品要等播完生成档案；现在就要就用上面的录制"
		if p.LiveStatus == "is_upcoming" {
			text, advice = "尚未开播", "整期成品要等开播并播完生成档案，到时再入队下载"
		}
		out = append(out, model.Hint{Code: "live_now", Text: text,
			Advice: advice, Action: "retry_later"})
	}
	if hasCeil && !hasCookie && len(out) == 0 {
		// 天花板是"这个站最高能到多少"，不是"这条视频还藏着更高档"。
		// 所以这里只说"你没配登录态 + 这条现在能取到多少"，不替用户下结论。
		text := "未配置 " + platform + " 登录态"
		if seen > 0 {
			text += "，" + prefixHeight(seen)
		}
		out = append(out, model.Hint{Code: "no_cookie", Text: text,
			Advice: ceil.note, Action: "login"})
	}
	return out
}

func prefixHeight(h int) string { return "当前可见最高 " + strconv.Itoa(h) + "p" }
