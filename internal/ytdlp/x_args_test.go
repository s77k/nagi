package ytdlp

import (
	"strings"
	"testing"

	"nagi/internal/config"
)

// X 的网页/接口对默认 UA 比较敏感；参考项目 X-video-downloader 给 X 单独挂了
// 桌面 Chrome UA 和 20 秒 socket 超时。这条只对 X 生效，别把 UA 扩散到别的站。
func TestXGetsChromeUAAndLongerTimeout(t *testing.T) {
	s := config.Defaults()
	s.AutoProxy = false
	// 本轮：xUserAgent 不再在本包抄一份，它就是 uamap 的桌面默认身份。这一行把
	// **字面量**钉住 —— 上面那句 `--user-agent `+xUserAgent 是自指的，改默认值它
	// 跟着变、什么都发现不了；钉住之后，谁动 uamap 的 desktopDefault，X 这条就红，
	// 逼着他拿真链接复验 X 一次。
	const wantUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36"
	if xUserAgent != wantUA {
		t.Fatalf("X 的 UA 必须还是这一串桌面 Chrome，现在是 %q（要 %q）", xUserAgent, wantUA)
	}
	x := strings.Join(baseArgs(s, "https://x.com/someone/status/2114692026306646175", false), " ")
	if !strings.Contains(x, "--user-agent "+xUserAgent) {
		t.Fatalf("X 应带桌面 Chrome UA，实际 %q", x)
	}
	if !strings.Contains(x, "--socket-timeout 20") {
		t.Fatalf("X 应把 socket 超时抬到 20 秒，实际 %q", x)
	}
	for _, u := range []string{
		"https://www.youtube.com/watch?v=jNQXAC9IVRw",
		"https://www.bilibili.com/video/BV1GJ411x7h7",
	} {
		if got := strings.Join(baseArgs(s, u, false), " "); strings.Contains(got, "--user-agent") {
			t.Fatalf("非 X 站点不该被塞 UA：%s", got)
		}
	}
}
