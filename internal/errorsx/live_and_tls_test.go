package errorsx

import "testing"

// 10-30 日志里真落进 raw 的两句话。raw 意味着界面上是一整串英文、而这条其实
// 有明确的中文答案，等于把已经知道的判断扔掉不要。
func TestIdleTikTokRoomSaysNotOnAir(t *testing.T) {
	msg := "ERROR: [tiktok:live] tv_asahi_news: The channel is not currently live"
	code, text, advice := Classify(msg)
	if code != "live_idle" {
		t.Errorf("没开播的直播间该归 live_idle，实得 %q（%s）", code, text)
	}
	if text == msg || advice == "" {
		t.Errorf("还是把原文当结论：%q / %q", text, advice)
	}
	if got := Reclassify(code, "https://www.tiktok.com/@tv_asahi_news/live"); got != "live_idle" {
		t.Errorf("直播路由把它改成了 %q —— 直播间没开播不该被说成\"去看图片\"", got)
	}
}

// 出口在 TLS 半路掐断。它必须和 network 分开：network 在降级白名单里，
// 会白起一次 Chrome 走同一个出口，照样断（§7.10 同一族浪费）。
func TestTLSResetIsItsOwnCodeNotNetwork(t *testing.T) {
	msg := `ERROR: [NiconicoChannelPlus] channels/hinarin_2525: Unable to fetch channel list: [SSL: UNEXPECTED_EOF_WHILE_READING] EOF occurred in violation of protocol (_ssl.c:1010)`
	code, text, _ := Classify(msg)
	if code != "tls_reset" {
		t.Errorf("该归 tls_reset，实得 %q（%s）", code, text)
	}
	// "会不会白起一次 Chrome"这件事归 engine 的降级白名单管，
	// 那边有一条专门的测试（TestTLSResetIsNotAFallbackCode），这里不重复断言死分支。
}

// 真实那条报错长这样：`Unable to download webpage: [SSL: UNEXPECTED_EOF_WHILE_READING]`。
// 它必须先命中 tls_reset，而不是被那句 "Unable to download webpage" 抢成 network ——
// network 在降级白名单里，会白起一次浏览器通道；建议还会把人引去查代理端口（端口是通的）。
func TestPageFetchTLSEOFIsNotJustNetwork(t *testing.T) {
	msg := "ERROR: [niconico:live] lv351699759: Unable to download webpage: " +
		"[SSL: UNEXPECTED_EOF_WHILE_READING] EOF occurred in violation of protocol (_ssl.c:1010)"
	code, text, advice := Classify(msg)
	if code != "tls_reset" {
		t.Fatalf("整句被判成 %q（%s）—— 会被当成 network 去起浏览器通道", code, text)
	}
	if advice == "" {
		t.Error("没有给出能动手的建议")
	}
	// 纯网络错误仍要留在 network，别把这一改扩大化。
	if c, _, _ := Classify("ERROR: Unable to download webpage: <urlopen error [Errno 111]>"); c != "network" {
		t.Errorf("纯连接失败被改判成 %q", c)
	}
	// 带状态码的仍归状态码那一支（它们排在 network 之前）。
	if c, _, _ := Classify("ERROR: Unable to download webpage: HTTP Error 400"); c != "bad_request" {
		t.Errorf("400 被改判成 %q", c)
	}
}
