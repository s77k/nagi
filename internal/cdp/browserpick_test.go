package cdp

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/browsers"
	"nagi/internal/config"
)

// targetsOf 按路径造候选，顺手给几个真实Label —— 测试关心的是"按顺序试、错误里报名字"，
// 不是注册表里到底怎么写。
func targetsOf(paths ...string) []browsers.CdpTarget {
	out := []browsers.CdpTarget{}
	for _, p := range paths {
		label := strings.TrimSuffix(filepath.Base(p), ".exe")
		key := label
		switch {
		case strings.Contains(p, "QQBrowser"):
			label, key = "QQ浏览器", "qq"
		case strings.Contains(p, "360chrome"):
			// 必须排在 chrome.exe 前面：`X:\360\360chrome.exe` 里也含 "chrome.exe"，
			// 先判 chrome 就把 360 极速版错标成了 Chrome（第一版就是这么翻的车）。
			label, key = "360极速浏览器", "360chrome"
		case strings.Contains(p, "chrome.exe"):
			label, key = "Chrome", "chrome"
		}
		out = append(out, browsers.CdpTarget{Key: key, Label: label, Path: p})
	}
	return out
}

// 找到 exe ≠ 开得出调试端口。国产壳子最常见的失败就是忽略
// --remote-debugging-port：进程起来了、窗口也弹了，DevTools 端口永远不等。
// 所以候选必须**挨个试到成功为止**，不能拿第一个找到的就一条道走到黑。
func TestStartBrowserFallsBackThroughCandidates(t *testing.T) {
	oldC, oldL := cdpTargets, launchBrowser
	t.Cleanup(func() { cdpTargets, launchBrowser = oldC, oldL })

	tried := []string{}
	cdpTargets = func() []browsers.CdpTarget {
		return targetsOf(`X:\Tencent\QQBrowser\QQBrowser.exe`, `X:\Google\Chrome\Application\chrome.exe`)
	}
	launchBrowser = func(exe string, _ config.Settings, _ bool, _ time.Duration) (*browserProc, error) {
		tried = append(tried, exe)
		if strings.Contains(exe, "QQBrowser") {
			return nil, errors.New("等待调试端口超时")
		}
		return &browserProc{wsURL: "ws://127.0.0.1:9/chrome"}, nil
	}

	b, err := startBrowser(config.Settings{}, true, time.Second)
	if err != nil {
		t.Fatalf("第二个候选能用就该成功：%v", err)
	}
	if b.wsURL != "ws://127.0.0.1:9/chrome" {
		t.Errorf("返回的不是那个能用的浏览器：%+v", b)
	}
	if len(tried) != 2 || !strings.Contains(tried[0], "QQBrowser") || !strings.Contains(tried[1], "chrome.exe") {
		t.Errorf("试的顺序不对：%v", tried)
	}
}

// 全都不行时，错误里必须写清"试了谁、各为什么"，并给一条不依赖浏览器的退路。
// 一句"未找到浏览器"会让人以为机器上没装，而实际上是装了五个都不肯开端口。
func TestStartBrowserErrorNamesEveryAttempt(t *testing.T) {
	oldC, oldL := cdpTargets, launchBrowser
	t.Cleanup(func() { cdpTargets, launchBrowser = oldC, oldL })

	cdpTargets = func() []browsers.CdpTarget {
		return targetsOf(`X:\Tencent\QQBrowser\QQBrowser.exe`, `X:\360\360chrome.exe`)
	}
	launchBrowser = func(string, config.Settings, bool, time.Duration) (*browserProc, error) {
		return nil, errors.New("启动即退出")
	}

	_, err := startBrowser(config.Settings{}, true, time.Second)
	if err == nil {
		t.Fatal("全都失败了却没报错")
	}
	msg := err.Error()
	for _, want := range []string{"QQ浏览器", "360极速浏览器", "启动即退出", "cookies.txt", "2 个"} {
		if !strings.Contains(msg, want) {
			t.Errorf("错误里缺少 %q：%s", want, msg)
		}
	}
	if strings.Contains(msg, "QQBrowser.exe") {
		t.Errorf("该报显示名，不要甩 exe 名：%s", msg)
	}
}

// 一个候选都没有时的话也要能看懂：不是"程序坏了"，是这台机器没有 Chromium 系
// 浏览器，而且只要登录态就还有另一条路。
func TestStartBrowserWithoutAnyBrowser(t *testing.T) {
	oldC := cdpTargets
	t.Cleanup(func() { cdpTargets = oldC })
	cdpTargets = func() []browsers.CdpTarget { return nil }

	_, err := startBrowser(config.Settings{}, true, time.Second)
	if err == nil {
		t.Fatal("没找到浏览器该报错")
	}
	msg := err.Error()
	if !strings.Contains(msg, "Chromium") || !strings.Contains(msg, "cookies.txt") {
		t.Errorf("文案该同时给出\"缺什么\"和\"退路\"：%s", msg)
	}
	if strings.Contains(msg, "未找到系统") {
		t.Errorf("旧的半截提示又回来了：%s", msg)
	}
	if Available() {
		t.Error("没候选还报可用")
	}
}

// 设置页那行提示要说清"会依次试谁"，用目录里的显示名而不是 exe 名。
func TestCandidateNamesFollowPickOrder(t *testing.T) {
	oldC := cdpTargets
	t.Cleanup(func() { cdpTargets = oldC })
	cdpTargets = func() []browsers.CdpTarget {
		return targetsOf(`X:\Google\Chrome\Application\chrome.exe`, `X:\Tencent\QQBrowser\QQBrowser.exe`)
	}
	got := CandidateNames()
	if len(got) != 2 || got[0] != "Chrome" || got[1] != "QQ浏览器" {
		t.Errorf("名字/顺序不对：%v", got)
	}
	if !Available() {
		t.Error("有候选却报了不可用")
	}
}
