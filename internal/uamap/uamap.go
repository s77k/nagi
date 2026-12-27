// Package uamap 按站点给出「对外自报的身份」。
//
// 为什么要分站点，而不是一把 UA 通吃所有站：
//   - 各站敏感点不同：B站的接口要 live.bilibili.com 的 Referer/Origin 才给数；
//     TikTok 的风控更认 Firefox；抖音的 a_bogus 签名跟 UA **强绑定**（换个 UA
//     签名就对不上）。
//   - 更关键的是**取流端和拉流端是两件事**：取流要过网页风控，用桌面浏览器 UA；
//     拉流（ffmpeg 去收流）面对的是 CDN，参考实现 DouyinLiveRecorder 用的是
//     移动端 UA。混用一把 UA 等于两边都不讨好。
//
// ⚠ 改默认值会影响已经在正常录制的站点，所以策略是**保守**：
// 已经能录的（YouTube / B站 / niconico）维持原来的 Chrome/130，不去冒险；
// 只对本来就没走通的（抖音 / TikTok）换成参考验证过的形态。
package uamap

// desktopDefault 取流/过网页风控时的通用桌面身份。
const desktopDefault = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"

// 字节系（抖音 / TikTok）的网页风控更认 Firefox —— 参考实现在抖音用
// Firefox/115、TikTok 用 Firefox/124，签名与 cookie 都是照着这套调的。
const firefox115 = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:109.0) Gecko/20100101 Firefox/115.0"
const firefox124 = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:124.0) Gecko/20100101 Firefox/124.0"

// androidDefault 拉流时自报的移动端身份（参考实现的录制端做法）。
const androidDefault = "Mozilla/5.0 (Linux; Android 12; SM-G973U) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36"

// Desktop 是**过网页风控**时自报的身份：Go 侧直接发请求、以及交给 yt-dlp 时用。
//
// ⚠ 绝不能用"工具名"当 UA —— 以前这里写的是 "Mozilla/5.0 … nagi/0.1"，
// 等于主动告诉对方"我是爬虫"，风控一眼就认出来。
//
// ⚠ 抖音那一路**没有被 internal/douyin 用上**：它自己发请求用的是 QQBrowser/116
// 那一串，因为 a_bogus 把 UA 混进了摘要里（见 internal/douyin/fetch.go 的 enterUA）。
// 同一个站点于是有两个身份：这里给的是"yt-dlp/我们替它取网页"时用的 Firefox/115，
// 那边是"它自己签名取流"时用的 QQBrowser/116。两者不等价，别顺手合并。
func Desktop(site string) string {
	switch site {
	case "tiktok":
		return firefox124
	case "douyin":
		return firefox115
	default:
		return desktopDefault
	}
}

// Recorder 是 ffmpeg **去收流**时自报的身份（CDN 那一侧看到的）。
//
// 只对抖音 / TikTok 换成移动端：这两个我们本来就没走通，值得试参考实现验证过
// 的形态；其余站点维持原桌面 UA —— 它们现在能正常录，没必要冒这个险。
func Recorder(site string) string {
	switch site {
	case "douyin", "tiktok":
		return androidDefault
	default:
		return desktopDefault
	}
}

// 表里收了两个站的语言偏好：抖音中文优先、TikTok 英文优先（抖音那两个出口——页面路
// 与接口路——发的是同一串）。这两串是**逐字节**抄自它们真正发出去的头，
// 不是"我们觉得该发什么"。
const acceptLangDouyin = "zh-CN,zh;q=0.9"
const acceptLangTiktok = "en-US,en;q=0.9"

// AcceptLanguage 是**过网页风控**时带的 Accept-Language 头。
//
// 表里只列抖音与 TikTok。B站 也发这个头，但发的是裸 "zh-CN"（
// internal/bilibili/room.go:233），那是它自己那一套，并进默认值等于悄悄改了
// 已经在正常工作的请求 —— 所以它继续写在自己文件里。
//
// ⚠ 空串是"这张表没登记该站"的信号，**不是"什么都不用发"**。现在三处调用都传
// 站点字面量，取不到空串；但调用方是无条件 Header.Set 的，给新站点直接套这个
// 函数会把空头发出去。要加站就先在这儿加一条 case。
//
// ⚠ 这个函数 11-02 被删过一次，原因就是它当时给抖音回 "zh-CN,zh;q=0.9,en;q=0.8"
// 而抖音实际发的是 "zh-CN,zh;q=0.9"。这次是按着真实请求重写回来的，别再改值。
func AcceptLanguage(site string) string {
	switch site {
	case "douyin":
		return acceptLangDouyin
	case "tiktok":
		return acceptLangTiktok
	default:
		return ""
	}
}
