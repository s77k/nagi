package errorsx

import (
	"strings"
	"testing"
)

// B站 风控与房间业务码的识别（用户 10-31「主要是避免B站识别」那条带出来的）。
// 参考 BililiveRecorder：它把 HTTP 412 单独认成 Http412Exception，并把 19002005
// （房间已加密）/19002000（房间不存在）排除在"请求失败"之外 —— 因为那两个不是
// 网络问题，落到 network 会给出"检查代理地址与端口"这种完全无关的建议。
// **只抄识别，不抄它的熔断**：用户明确否掉过会拦住他重试的冷却/计时器。

func TestClassifyBilibili412(t *testing.T) {
	code, text, advice := Classify("HTTP Error 412: Precondition Failed")
	if code != "ip_blocked" {
		t.Fatalf("412 该归 ip_blocked，实际 %s", code)
	}
	if !strings.Contains(text, "412") {
		t.Errorf("界面文案要把 412 说清楚，实际 %q", text)
	}
	// 不许出现冷却/计时器那类话术 —— 他撞墙后的真实动作是自己换节点立刻重跑。
	for _, bad := range []string{"等 30 分钟", "等待", "冷却", "分钟后再"} {
		if strings.Contains(advice, bad) {
			t.Errorf("412 的建议里不许有拦重试的冷却话术 %q：%q", bad, advice)
		}
	}
}

// 顺序就是判据：`HTTP Error 412` 里含 `HTTP Error 4`，而 patterns 首个命中。
// 412 排在 generic client_error 后面就会被抢走，然后给一句"链接或参数无效"，
// 把人引去改链接 —— 链接根本没坏。同一段里还有 "Unable to download webpage"，
// 那条在 fallbackCodes 里，抢判成 network 还会白起一次浏览器通道。
func TestClassify412BeatsGenericClientErrorAndNetwork(t *testing.T) {
	blob := "ERROR: [BiliLive] 23805029: Unable to download webpage: HTTP Error 412: Precondition Failed"
	code, _, _ := Classify(blob)
	if code != "ip_blocked" {
		t.Fatalf("412 必须先于 client_error 与 network 命中，实际 %s", code)
	}
}

func TestClassifyBilibiliRoomCodes(t *testing.T) {
	cases := []struct{ blob, want string }{
		{"ERROR: [BiliLive] 123: Unable to download JSON metadata: code 19002005 room encrypted", "room_encrypted"},
		{"ERROR: [BiliLive] 456: Unable to download JSON metadata: code 19002000 room not exist", "room_missing"},
	}
	for _, c := range cases {
		code, _, advice := Classify(c.blob)
		if code != c.want {
			t.Errorf("%q 该归 %s，实际 %s", c.blob, c.want, code)
		}
		if strings.Contains(advice, "代理地址与端口") {
			t.Errorf("%s 不是网络问题，不该叫人去查代理：%q", c.want, advice)
		}
	}
}

// 这三个码都不该进降级白名单：换浏览器走的是同一个出口，风控照拦。
// 白名单在 engine 那边，这里钉住"码名没被写成白名单里那几个"。
func TestNewBilibiliCodesAreNotFallbackCodes(t *testing.T) {
	fallback := map[string]bool{
		"forbidden": true, "need_login": true, "network": true,
		"timeout": true, "extract_fail": true, "empty_result": true,
	}
	for _, code := range []string{"ip_blocked", "room_encrypted", "room_missing"} {
		if fallback[code] {
			t.Errorf("%s 不该在降级白名单里（同一出口换浏览器照样被拦）", code)
		}
	}
}
