package uamap

import (
	"strings"
	"testing"
)

// 这个包是全站「对外自报身份」的唯一出处，而这里每一个值都是**从外面抄来的**：
// 它们是对面真的认的那一串，不是我们挑的。所以本文件的期望值一律写成字面量，
// 绝不拿 A 函数去校验 B 函数 —— 两处一起改就什么都发现不了。
//
// 三件最要命的事（也是这些测试存在的理由）：
//   - 抖音的 a_bogus 把 UA 混进摘要里：UA 一改，签名就废，而且废得很安静 ——
//     请求照样发得出去，只是对面不给数据。没有报错，只有录不到。
//   - 已经在正常录的站（YouTube / B站 / niconico / X）维持桌面 Chrome/130。
//     动它们中的任何一个，等于拿已经跑通的东西去赌。
//   - 取流端（Desktop，过网页风控）和拉流端（Recorder，ffmpeg 对 CDN）必须
//     是两个身份 —— 这个区分就是这个包存在的理由。

// 下面四条是逐字节抄下来的期望值。动 internal/uamap/uamap.go 里任何一个常量，
// 本文件至少有一行会红，逼着改动者拿真链接复验一次。
const (
	wantDesktopChrome130 = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"
	wantFirefox115       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:109.0) Gecko/20100101 Firefox/115.0"
	wantFirefox124       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:124.0) Gecko/20100101 Firefox/124.0"
	wantAndroidChrome120 = "Mozilla/5.0 (Linux; Android 12; SM-G973U) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36"
)

// TestDesktopPinsEverySite 钉住过网页风控那一侧的每一个出口。
//
// 已识别的站点与"不认识的站点"必须落在不同的行上：tiktok/douyin 是各自专属的
// Firefox，其余（twitter=X、bilibili、youtube、niconico、instagram、twitch、
// 空串、乱写的 key）全都走默认分支 —— 默认分支一旦被改，X 那条 --user-agent
// （internal/ytdlp 的 xUserAgent 就是 Desktop("twitter")）跟着变，所以这里
// 把默认分支也当"某个站点的值"来钉，而不是只钉两个特例。
func TestDesktopPinsEverySite(t *testing.T) {
	cases := []struct {
		name string
		site string
		want string
	}{
		{"douyin", "douyin", wantFirefox115},
		{"tiktok", "tiktok", wantFirefox124},
		{"twitter 走默认分支（X 的 --user-agent 就是它）", "twitter", wantDesktopChrome130},
		{"bilibili 走默认分支（已经在正常录）", "bilibili", wantDesktopChrome130},
		{"youtube 走默认分支（已经在正常录）", "youtube", wantDesktopChrome130},
		{"niconico 走默认分支（已经在正常录）", "niconico", wantDesktopChrome130},
		{"unknown 站点名", "other", wantDesktopChrome130},
		{"unknown 站点名 vimeo", "vimeo", wantDesktopChrome130},
		{"空串站点名", "", wantDesktopChrome130},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Desktop(c.site); got != c.want {
				t.Errorf("Desktop(%q) =\n  %q\n期望（字面量钉死）\n  %q", c.site, got, c.want)
			}
		})
	}
}

// TestRecorderPinsEverySite 钉住 ffmpeg 收流那一侧（CDN 看到的身份）。
//
// 只有抖音 / TikTok 换成移动端 UA（参考实现 DouyinLiveRecorder 的录制端就这么发），
// 其余站点**刻意与 Desktop 相同**、维持桌面 Chrome/130 —— 它们现在能正常录，
// 没必要冒换 UA 的风险。默认分支这一行要是被改掉，正在跑的 YouTube / B站
// 录制会当场变卦，所以它和上面那条一样要钉住。
func TestRecorderPinsEverySite(t *testing.T) {
	cases := []struct {
		name string
		site string
		want string
	}{
		{"douyin 换移动端", "douyin", wantAndroidChrome120},
		{"tiktok 换移动端", "tiktok", wantAndroidChrome120},
		{"bilibili 维持桌面", "bilibili", wantDesktopChrome130},
		{"youtube 维持桌面", "youtube", wantDesktopChrome130},
		{"niconico 维持桌面", "niconico", wantDesktopChrome130},
		{"twitter 维持桌面", "twitter", wantDesktopChrome130},
		{"unknown 站点名维持桌面", "other", wantDesktopChrome130},
		{"空串站点名维持桌面", "", wantDesktopChrome130},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Recorder(c.site); got != c.want {
				t.Errorf("Recorder(%q) =\n  %q\n期望（字面量钉死）\n  %q", c.site, got, c.want)
			}
		})
	}
}

// TestAcceptLanguagePinsEverySite 钉住语言头，**包括那一串空返回**。
//
// 空串是被设计出来的，不是漏写。它的含义是"这张表没登记该站"：B 站发的裸
// "zh-CN" 写在它自己文件里（internal/bilibili/room.go），YouTube / niconico /
// X 压根不发这个头 —— 把它们并进一个"默认语言"等于替所有站在电线上多加一个头，
// 而且是悄悄加。调用方是无条件 Header.Set 的，所以给新站点接这个函数之前，必须先
// 在表里加一条 case；下面这几条空串断言就是逼着改动者在这里停下来想一想。
//
// ⚠ 这个函数 11-02 被删过一次，原因是它当时给抖音回
// "zh-CN,zh;q=0.9,en;q=0.8"，而抖音真正发出去的是 "zh-CN,zh;q=0.9"。
// 现在是照着真实请求逐字节重写回来的。
func TestAcceptLanguagePinsEverySite(t *testing.T) {
	cases := []struct {
		name string
		site string
		want string
	}{
		{"douyin 中文优先", "douyin", "zh-CN,zh;q=0.9"},
		{"tiktok 英文优先", "tiktok", "en-US,en;q=0.9"},
		{"bilibili 必须回空（它自己发裸 zh-CN）", "bilibili", ""},
		{"twitter 必须回空", "twitter", ""},
		{"youtube 必须回空", "youtube", ""},
		{"niconico 必须回空", "niconico", ""},
		{"unknown 站点名必须回空", "other", ""},
		{"空串站点名必须回空", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := AcceptLanguage(c.site); got != c.want {
				t.Errorf("AcceptLanguage(%q) = %q，期望 %q", c.site, got, c.want)
			}
		})
	}
}

// wantDouyinEnterUA 是 internal/douyin/fetch.go 里 enterUA 的一份**影子抄本**，
// 只用来把"两件事"钉在这里：抖音签名那条路发的是 QQBrowser 那一串（Chrome/116
// 内核 + QQBrowser 版本号），它跟 uamap.Desktop("douyin") 的 Firefox/115 不等价，
// 谁都不是"更新的那个"。
//
// 为什么抄一份而不是 import 过来：internal/douyin 已经 import 了本包
// （fetch.go、page.go 都在取 AcceptLanguage），反过来 import 就是循环依赖，
// 编都编不过。所以真值仍然只在 douyin 那一份，这里这份**只是断言用的证据**，
// 上面那条 Firefox/115 的字面量才是本包的责任边界。
func TestDouyinKeepsTwoDeliberateIdentities(t *testing.T) {
	const wantDouyinEnterUA = "Mozilla/5.0 (Windows NT 10.0; WOW64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/116.0.5845.97 Safari/537.36 Core/1.116.567.400 QQBrowser/19.7.6764.400"

	t.Run("Desktop(douyin) 仍是 Firefox/115 那一字不差的一串", func(t *testing.T) {
		if got := Desktop("douyin"); got != wantFirefox115 {
			t.Errorf("Desktop(\"douyin\") =\n  %q\n期望 %q —— 这是 yt-dlp 侧取抖音播放列表时发的那串，"+
				"改它就去 internal/douyin 拿真链接复验", got, wantFirefox115)
		}
	})

	// 签名绑定的那条 UA 刻意留 douyin 包（a_bogus = SM3/RC4 里混了 UA，见
	// internal/douyin/abogus.go 的 uaSum）。把 Firefox/115 "顺手统一"成 QQBrowser
	// 那一串，或者反过来统一，都会当场改掉电线上真正发出去的字节 —— 前者让
	// uamap 说谎，后者直接把签名作废。
	t.Run("Desktop(douyin) 绝不等于签名那条 QQBrowser UA", func(t *testing.T) {
		got := Desktop("douyin")
		if got == wantDouyinEnterUA {
			t.Fatal("Desktop(\"douyin\") 被改成签名那条 QQBrowser UA 了 —— 抖音于是只剩一个身份，" +
				"而 enterUA 是被 a_bogus 绑死的那个，两边不该合并")
		}
		for _, frag := range []string{"QQBrowser", "Chrome/", "Core/"} {
			if strings.Contains(got, frag) {
				t.Errorf("Desktop(\"douyin\") 里出现了 %q，现在它是 %q —— 签名那条 UA 的指纹漏进本包了，"+
					"那条 UA 的家在 internal/douyin/fetch.go 的 enterUA", frag, got)
			}
		}
		if !strings.Contains(got, "Firefox/115.0") {
			t.Errorf("Desktop(\"douyin\") = %q，不含 Firefox/115.0", got)
		}
	})

	// 同一站点第三个身份：拉流端（Recorder）对 CDN 报的是移动端。三个身份各管
	// 各的出口，这条断言把"抖音绝不只有一个 UA"这件事写死。
	t.Run("douyin 三个出口三个身份，互不相同", func(t *testing.T) {
		desk, rec := Desktop("douyin"), Recorder("douyin")
		if desk == rec {
			t.Errorf("取流端与拉流端撞成同一个身份了：%q", desk)
		}
		if rec == wantDouyinEnterUA {
			t.Error("Recorder(\"douyin\") 不该是签名那条 UA")
		}
	})
}

// TestSitesDoNotShareIdentities 拦的是"顺手复制粘贴"这一类改动：把 tiktok 的
// 那行改成 douyin 的值，或者把移动端 UA 发给已经在正常录的站，编译器一声不响，
// 只有对面风控会响。这里先把必须分开的四个身份收集起来做两两比对，再钉住
// Recorder("douyin") != Desktop("douyin") —— 这个不等式就是本包存在的理由。
//
// ⚠ 反过来，"必须相同"也是设计：twitter / bilibili / youtube / niconico 全都
// 走桌面默认值，收流端除抖音系外也全走桌面默认值。所以本测试同时断言这两组
// 相等 —— 有人想给某个已经在正常录的站"再单独优化一下 UA"，就会在这里被拦住，
// 而这正是我们要的：那种改动该先过一次真机复验。
func TestSitesDoNotShareIdentities(t *testing.T) {
	// 必须互不相同的四个身份。
	four := []struct {
		who  string
		what string
	}{
		{`Desktop("douyin")`, Desktop("douyin")},
		{`Desktop("tiktok")`, Desktop("tiktok")},
		{`Desktop("bilibili")（桌面默认分支）`, Desktop("bilibili")},
		{`Recorder("douyin")（移动端分支）`, Recorder("douyin")},
	}
	for i := range four {
		for j := i + 1; j < len(four); j++ {
			t.Run(four[i].who+" vs "+four[j].who, func(t *testing.T) {
				if four[i].what == four[j].what {
					t.Errorf("%s 与 %s 撞成了同一个身份：%q —— 风控与签名认的是 UA 跟出口的配对，"+
						"撞在一起等于其中一个当场失效", four[i].who, four[j].who, four[i].what)
				}
			})
		}
	}

	t.Run("取流端与拉流端必须分开（douyin）", func(t *testing.T) {
		if Desktop("douyin") == Recorder("douyin") {
			t.Fatalf("Desktop(\"douyin\") == Recorder(\"douyin\") == %q —— 本包的存在理由就是这两个不同",
				Desktop("douyin"))
		}
	})
	t.Run("取流端与拉流端必须分开（tiktok）", func(t *testing.T) {
		if Desktop("tiktok") == Recorder("tiktok") {
			t.Fatalf("Desktop(\"tiktok\") == Recorder(\"tiktok\") == %q", Desktop("tiktok"))
		}
	})

	// 已经能录的站点：取流端与拉流端**都**维持桌面默认值，这是保守策略。
	t.Run("已经在正常录的站维持桌面默认值不动", func(t *testing.T) {
		for _, site := range []string{"bilibili", "youtube", "niconico", "twitter", "other", ""} {
			if got := Desktop(site); got != wantDesktopChrome130 {
				t.Errorf("Desktop(%q) 偏离桌面默认值：\n  %q", site, got)
			}
			if got := Recorder(site); got != wantDesktopChrome130 {
				t.Errorf("Recorder(%q) 偏离桌面默认值：\n  %q", site, got)
			}
		}
	})
}

// TestNoIdentityIsBlankOrSelfIdentifying 兜住最粗糙的一类改坏：返回空串，或者
// 又退回"工具名当 UA"（历史上当过 "Mozilla/5.0 … nagi/0.1"，等于自报爬虫）。
// 空 UA 与自带 UA 在对面的风控眼里都是"可以随便掐"的信号。
func TestNoIdentityIsBlankOrSelfIdentifying(t *testing.T) {
	sites := []string{"douyin", "tiktok", "twitter", "bilibili", "youtube", "niconico", "other", ""}
	kinds := []struct {
		name string
		get  func(string) string
	}{{"Desktop", Desktop}, {"Recorder", Recorder}}
	for _, site := range sites {
		for _, k := range kinds {
			got := k.get(site)
			t.Run(k.name+"/"+orBlank(site), func(t *testing.T) {
				if strings.TrimSpace(got) == "" {
					t.Fatalf("%s(%q) 返回了空 UA", k.name, site)
				}
				for _, frag := range []string{"nagi", "nagi", "bot", "Bot", "spider", "curl", "python-requests"} {
					if strings.Contains(got, frag) {
						t.Errorf("%s(%q) = %q 里带 %q —— 不能用工具名自报身份", k.name, site, got, frag)
					}
				}
			})
		}
	}
}

// orBlank 只为了让子测试名可读：空站点名当子测试名会变成 "Desktop//"。
func orBlank(site string) string {
	if site == "" {
		return "(空串)"
	}
	return site
}
