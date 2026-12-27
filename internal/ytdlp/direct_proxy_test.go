package ytdlp

import (
	"strings"
	"testing"

	"nagi/internal/config"
)

// 直连时必须显式给 --proxy ""（空串）：否则 yt-dlp 会去读子进程继承的
// HTTP(S)_PROXY / ALL_PROXY。11-17 的线上事故就是境内 B 站已被判直连、命令行
// 没给 --proxy，而宿主环境里写死的 socks5://127.0.0.1:7897 没开，yt-dlp 自己
// 继承它，报 SocksHTTPSConnection ... WinError 10061。这里把"直连禁用继承"和
// "带代理时原样传一次"两条都钉住，防止以后又有人把 else 分支删掉。

// hasEmptyProxy 判断 argv 里是否存在 --proxy 后紧跟空串这一对参数。
func hasEmptyProxy(args []string) bool {
	for i, a := range args {
		if a == "--proxy" && i+1 < len(args) && args[i+1] == "" {
			return true
		}
	}
	return false
}

func countProxyFlag(args []string) int {
	n := 0
	for _, a := range args {
		if a == "--proxy" {
			n++
		}
	}
	return n
}

func TestDirectPassesEmptyProxyToOverrideInheritedEnv(t *testing.T) {
	u := "https://www.bilibili.com/video/BV1HyKG6pEK4/"
	// Proxy 空 + auto_proxy=false ⇒ Resolved 原样返回，走直连分支。
	s := config.Settings{AutoProxy: false}

	for name, args := range map[string][]string{
		"probe":    probeArgsWith(s, u, false),
		"base":     baseArgs(s, u, false),
		"rescue":   BaseArgsWith(s, u, true),
		"download": append(BaseArgsWith(s, u, false), "-f", "best"),
	} {
		if !hasEmptyProxy(args) {
			t.Errorf("%s：直连必须传 --proxy \"\" 覆盖继承的环境变量，实际 %v", name, args)
		}
		if n := countProxyFlag(args); n != 1 {
			t.Errorf("%s：--proxy 应恰好出现一次，实际 %d 次：%v", name, n, args)
		}
	}
}

func TestRealProxyIsPassedOnceWithoutEmptyOverride(t *testing.T) {
	u := "https://www.youtube.com/watch?v=jNQXAC9IVRw"
	s := config.Settings{AutoProxy: false, Proxy: "socks5://127.0.0.1:7897"}
	args := baseArgs(s, u, false)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--proxy socks5://127.0.0.1:7897") {
		t.Errorf("带代理时应原样传真实地址：%s", joined)
	}
	if hasEmptyProxy(args) {
		t.Errorf("带代理时不该再跟一条 --proxy \"\" 把自己清掉：%s", joined)
	}
	if n := countProxyFlag(args); n != 1 {
		t.Errorf("--proxy 应恰好出现一次，实际 %d 次：%s", n, joined)
	}
}
