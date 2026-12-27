package proxy

import (
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 境内站直连（用户 10-31 定的口径：「按直连的做，只不过如果延迟过高就走代理端口，
// 所有代理都要考虑到」）。判据是**实测直连延迟**，不是"境内/境外"这个标签 ——
// 用户在国外时直连未必行。
//
// 为什么值得做：实测直连/socks5/http 三条路，B站 看到的客户端 IP 完全相同
// （120.242.9.20，安徽移动家宽）—— 他的代理按域名分流，境内域名本来就直连。
// 所以走代理并不改变 B站 看到什么，只是**多依赖一个本地进程**：那个进程不在时
// yt-dlp 撞 socks5://127.0.0.1:7897 报 WinError 10061，而 B站 本身完全可达
// （10-31 00:09 实测）。直连就是把这份依赖去掉。

// 后缀必须落在点分隔的一级上，与 /api/thumb 那道 SSRF 闸门同一条铁律。
// byteimg.com 故意不收：字节系共用图床，TikTok（境外）也在用。
func TestDomesticProbeForNeedsDotBoundary(t *testing.T) {
	yes := []string{
		"bilibili.com", "live.bilibili.com", "api.bilibili.com",
		"i0.hdslb.com", "biliimg.com", "cn-jssz-bilivideo.com.bilivideo.com",
		"b23.tv", "www.douyin.com", "iesdouyin.com", "douyinpic.com",
		"LIVE.BILIBILI.COM", ".bilibili.com.",
	}
	no := []string{
		"notbilibili.com", "bilibili.com.evil.com", "evilbilibili.com",
		"youtube.com", "x.com", "nicovideo.jp", "tiktok.com",
		"byteimg.com", "", "bilibili", "hdslb.com.evil.com",
	}
	for _, h := range yes {
		if domesticProbeFor(h) == "" {
			t.Errorf("%q 该认成境内站", h)
		}
	}
	for _, h := range no {
		if got := domesticProbeFor(h); got != "" {
			t.Errorf("%q 不该认成境内站，却给了探测地址 %q", h, got)
		}
	}
}

// 直连够快才丢掉代理；不够快就保留（人在国外的情形）。境外站一律不受影响。
func TestScopedDropsProxyForDomesticOnlyWhenDirectIsFast(t *testing.T) {
	s := config.Defaults()
	s.Proxy = "socks5://127.0.0.1:7897"
	s.AutoProxy = true

	cases := []struct {
		name     string
		fast     bool
		target   string
		wantDrop bool
	}{
		{"B站直播·直连够快", true, "https://live.bilibili.com/23805029", true},
		{"B站图床·直连够快", true, "https://i0.hdslb.com/bfs/live/x.jpg", true},
		{"抖音·直连够快", true, "https://live.douyin.com/123", true},
		{"B站直播·直连太慢", false, "https://live.bilibili.com/23805029", false},
		{"YouTube·直连够快也不许直连", true, "https://www.youtube.com/watch?v=x", false},
		{"X·直连够快也不许直连", true, "https://x.com/i/broadcasts/1", false},
		{"niconico·境外", true, "https://live.nicovideo.jp/watch/lv1", false},
		{"TikTok 图床·共用域名不算境内", true, "https://p16.byteimg.com/x.jpg", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			info := model.ProxyInfo{Proxy: s.Proxy, Checked: true, DomesticDirect: c.fast, DomesticMS: 150}
			got := scoped(s, info, c.target)
			dropped := got.Proxy == ""
			if dropped != c.wantDrop {
				t.Errorf("直连够快=%v 目标=%s：丢代理=%v，期望 %v",
					c.fast, c.target, dropped, c.wantDrop)
			}
		})
	}
}

// 没有代理时这条规则是恒等的，不许凭空造出一个代理来。
func TestScopedDomesticRuleIsNoOpWithoutProxy(t *testing.T) {
	s := config.Defaults()
	s.Proxy = ""
	info := model.ProxyInfo{Proxy: "socks5://127.0.0.1:7897", Checked: false, DomesticDirect: true}
	if got := scoped(s, info, "https://live.bilibili.com/1"); got.Proxy != "" {
		t.Errorf("本来就没代理，不该变出 %q", got.Proxy)
	}
}

// 最关键的一条：**境外探测全灭时，境内直连判定照样要有**。00:09 那次就是代理
// 进程不在（所有候选都过不去），而 B站 本身完全可达 —— 如果境内判定跟着境外
// 一起失败，这条修复就等于没做。
func TestDetectProbesDomesticEvenWhenAllEgressesFail(t *testing.T) {
	defer stubProbe(t, map[string]time.Duration{})()
	oldDom := domesticProbeFn
	domesticProbeFn = func(string) (int64, bool) { return 147, true }
	defer func() { domesticProbeFn = oldDom }()
	ResetCache()
	defer ResetCache()

	s := config.Defaults()
	s.Proxy = "socks5://127.0.0.1:7897"
	s.AutoProxy = true
	info := Detect(s, true)
	if info.Checked {
		t.Fatalf("桩里所有候选都失败，不该有验通的出口：%+v", info)
	}
	if !info.DomesticDirect || info.DomesticMS != 147 {
		t.Fatalf("境外全灭时境内直连判定丢了：direct=%v ms=%d", info.DomesticDirect, info.DomesticMS)
	}
	// 而且这个判定要真的能用在选路上。
	if got := ForTarget(s, "https://live.bilibili.com/23805029"); got.Proxy != "" {
		t.Errorf("代理全灭 + 直连够快，B站 该直连，实得 %q", got.Proxy)
	}
}

// 直连太慢时回落到的，是 Detect 选出的那个出口（候选表含手填/系统/环境变量/
// VPN/本地端口），不是只认手填那一个。
func TestDomesticSlowFallsBackToChosenEgress(t *testing.T) {
	defer stubProbe(t, map[string]time.Duration{})()
	oldDom := domesticProbeFn
	domesticProbeFn = func(string) (int64, bool) { return 4200, false }
	defer func() { domesticProbeFn = oldDom }()
	ResetCache()
	defer ResetCache()

	s := config.Defaults()
	s.Proxy = "socks5://127.0.0.1:7897"
	s.AutoProxy = true
	info := Detect(s, true)
	if info.DomesticDirect {
		t.Fatal("4200ms 远超 800ms 上限，不该判成直连够快")
	}
	if got := ForTarget(s, "https://live.bilibili.com/23805029"); got.Proxy == "" {
		t.Error("直连太慢就该回落代理，不该还是直连")
	}
}

// 阈值本身要有依据：实测国内直连 B站 ~150ms、抖音 ~315ms，800ms 是 2.5~5 倍余量。
// 它不是"比代理慢就回落"—— 代理只是多本地一跳、反而快约 50ms，那样设会永远走代理。
func TestDomesticThresholdLeavesRoomForNormalLatency(t *testing.T) {
	for _, ms := range []int64{147, 315, 800} {
		if ms > domesticDirectMaxMS {
			t.Errorf("正常境内延迟 %dms 不该被阈值 %dms 拒掉", ms, domesticDirectMaxMS)
		}
	}
	if domesticDirectMaxMS <= 315 {
		t.Errorf("阈值 %dms 太紧，抖音实测 315ms 会被误判", domesticDirectMaxMS)
	}
}
