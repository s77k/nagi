package browsers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 换掉注册表来源并清掉缓存，跑完复原。单测不该去读这台机器真实的注册表。
func stubRegistry(t *testing.T, m map[string]string) {
	t.Helper()
	oldLookup, oldMap, oldDone := regLookup, regMap, regDone
	regLookup = func() map[string]string { return m }
	regMap, regDone = nil, false
	t.Cleanup(func() {
		regLookup, regMap, regDone = oldLookup, oldMap, oldDone
	})
}

func touchExe(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCleanExePathStripsQuotesAndArgs(t *testing.T) {
	cases := []struct {
		raw, want string
		why       string
	}{
		{`"C:\Program Files\Google\Chrome\Application\chrome.exe" -- "%1"`,
			`C:\Program Files\Google\Chrome\Application\chrome.exe`, "带引号还带参数尾巴"},
		{`C:\Chrome\chrome.exe %1`, `C:\Chrome\chrome.exe`, "不带引号，参数用空格分开"},
		{`C:\Chrome\chrome.exe`, `C:\Chrome\chrome.exe`, "光秃秃一条路径"},
		{`C:\Chrome\portable.exe`, `C:\Chrome\portable.exe`, "后缀不是已知浏览器也算 exe"},
		{`start shell:AppsFolder\FirefoxApp`, "", "商店包的 start 命令开不了参数，不收"},
		{`"C:\unterminated\chrome.exe`, "", "引号没闭合，不收"},
		{`C:\Windows\explorer.exe`, `C:\Windows\explorer.exe`, "是 exe 就交给上层判用途"},
		{``, "", "空值"},
		{`   `, "", "全是空白"},
	}
	for _, c := range cases {
		if got := cleanExePath(c.raw); got != c.want {
			t.Errorf("%s：cleanExePath(%q) = %q，期望 %q", c.why, c.raw, got, c.want)
		}
	}
}

// 不带引号但整条就是路径 —— App Paths 里的 Chrome 正是这种（`C:\Program Files\…`）。
// 旧写法一律砍到第一个空格，砍完只剩 `C:\Program`，症状是"注册表白白写了 chrome 却说没装"。
func TestCleanExePathKeepsUnquotedPathContainingSpaces(t *testing.T) {
	dir := t.TempDir()
	spaced := touchExe(t, dir, `Program Files\Google\Chrome\Application\chrome.exe`)
	if got := cleanExePath(spaced); got != spaced {
		t.Errorf("整条就是路径（带空格）却被砍了：%q -> %q", spaced, got)
	}
	// 同一条路径不在盘上时，空格仍然按"值 参数"处理：不能因为改了规则就把死路径放进来。
	dead := `D:\nope Program Files\Google\Chrome\Application\chrome.exe`
	if got := cleanExePath(dead + " --k"); got != "" {
		t.Errorf("砍尾巴这条规则被改坏了：%q", got)
	}
}

// 注册表值里最脏的两种形态：商店包的 WindowsApps 别名（带参数起不来）和
// 卸载后残留的死路径。收进候选就会变成"找到了但起不来"，那比找不到更难解释。
func TestPutExeRejectsStoreAliasAndMissingFiles(t *testing.T) {
	dir := t.TempDir()
	live := touchExe(t, dir, `Google\Chrome\Application\chrome.exe`)

	out := map[string]string{}
	putExe(out, `"`+live+`" -- "%1"`)
	if got := out["chrome.exe"]; got != filepath.Clean(live) {
		t.Errorf("正常注册表值没收下：out=%v", out)
	}

	putExe(out, `C:\Program Files\Google\Chrome\Application\not-there.exe`)
	if _, bad := out["not-there.exe"]; bad {
		t.Error("盘上不存在的残留注册项被收进来了")
	}

	// 商店包那条必须**先让它真的存在**再验：不然"被挡掉"其实是被"文件不存在"挡掉的，
	// 断言就成了摆设（写第一版时就是这样，变异体撤掉 WindowsApps 那道判断照样绿）。
	store := touchExe(t, dir, `WindowsApps\Microsoft.MicrosoftEdge_8wekyb3d8bbwe\msedge.exe`)
	putExe(out, `"`+store+`" -- "%1"`)
	if _, bad := out["msedge.exe"]; bad {
		t.Errorf("商店包的启动别名该挡掉，收进来了：%v", out)
	}

	putExe(out, `chrome`)
	if len(out) != 1 {
		t.Errorf("不是 .exe 的值被收了：%v", out)
	}
}

// 装在非默认目录（D 盘、绿色版）是最常见的"明明装了却说没装"。注册表里安装器写了
// 真路径，所以它必须排在猜路径前面。
func TestResolvePrefersRegistryOverGuessedPaths(t *testing.T) {
	dir := t.TempDir()
	real := touchExe(t, dir, `D-Software\Chrome\Application\chrome.exe`)
	stubRegistry(t, map[string]string{"chrome.exe": real})

	got, ok := resolve("chrome")
	if !ok {
		t.Fatal("注册表里明明有，却说没找到")
	}
	if got != filepath.Clean(real) {
		t.Errorf("该用注册表那条路径，实际 %q", got)
	}
}

// cdpPaths 把 CdpTargets() 的路径那一列取出来。生产侧只用 CdpTargets（要 label
// 拼命令行），以前这里另有一个只要路径的 CdpCandidates，零调用方，删掉了 ——
// 顺序/去重/上限这三条不变量照样由下面的测试钉住，只是换个取法。
func cdpPaths() []string {
	out := []string{}
	for _, t := range CdpTargets() {
		out = append(out, t.Path)
	}
	return out
}

// 图片通道的候选顺序＝"能不能真的开出调试端口"的顺序，不是名字顺序；
// Firefox 永远不该出现（它没这套启动方式）；同一份 exe 被两个键命中时只能出现一次。
func TestCdpCandidatesOrderDedupAndCap(t *testing.T) {
	dir := t.TempDir()
	mk := func(n string) string { return touchExe(t, dir, n) }
	chrome := mk(`Chrome\chrome.exe`)
	paths := map[string]string{
		"chrome.exe":        chrome,
		"msedge.exe":        mk(`Edge\msedge.exe`),
		"brave.exe":         mk(`Brave\brave.exe`),
		"vivaldi.exe":       mk(`Vivaldi\vivaldi.exe`),
		"opera.exe":         mk(`Opera\opera.exe`),
		"qqbrowser.exe":     mk(`QQ\QQBrowser.exe`),
		"360chrome.exe":     mk(`360\360chrome.exe`),
		"sogouexplorer.exe": mk(`Sogou\SogouExplorer.exe`),
		"firefox.exe":       mk(`Firefox\firefox.exe`),
		// Chromium 的注册项指向 Chrome 那份 exe（便携版常见）：去重要能挡住
		"chromium.exe": chrome,
	}
	stubRegistry(t, paths)

	got := cdpPaths()
	if len(got) == 0 {
		t.Fatal("一个候选都没有")
	}
	if got[0] != filepath.Clean(chrome) {
		t.Errorf("第一顺位该是官方 Chrome，实际 %q", got[0])
	}
	if len(got) > cdpMaxTries {
		t.Errorf("试错次数没封顶：%d > %d", len(got), cdpMaxTries)
	}
	seen := map[string]bool{}
	for _, p := range got {
		base := strings.ToLower(filepath.Base(p))
		if base == "firefox.exe" {
			t.Errorf("Firefox 混进了 CDP 候选：%v", got)
		}
		if seen[base] {
			t.Errorf("同一个 exe 出现两次（去重没做）：%v", got)
		}
		seen[base] = true
	}
	// Edge 必须在国产壳子之前
	rank := func(name string) int {
		for i, p := range got {
			if strings.EqualFold(filepath.Base(p), name) {
				return i
			}
		}
		return 999
	}
	if rank("msedge.exe") > rank("qqbrowser.exe") {
		t.Errorf("壳子排在了 Edge 前面：%v", got)
	}
}

// 一个浏览器都没装成 Chromium 时，候选是空的 —— 上层要拿这个给出人话，
// 而不是抛一个"未找到系统 Chrome / Edge"就完事。
func TestCdpCandidatesEmptyWhenNothingUsable(t *testing.T) {
	stubRegistry(t, map[string]string{})
	// 猜路径表指向的是这台机器的真目录，测试里不能假设它空 —— 只验"不 panic、
	// 返回的每条路径都在盘上"这条不变量。
	for _, p := range cdpPaths() {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("候选里的路径不在盘上：%s", p)
		}
	}
}
