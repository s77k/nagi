package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestMain 把包级默认根挪进临时目录。
//
// 不然只要有任何一次 EnsureDirs（或某个忘了 tempRoot 的测试）落到默认根上，
// 源码树里就会长出 internal/config/data/tmp 这种鬼东西 —— 而 .gitignore 里
// `data/` 不锚定时它连 git status 都进不去，谁也不知道它在那儿。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nagi-config-root")
	if err != nil {
		panic(err)
	}
	SetRoot(dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func tempRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := Root
	SetRoot(dir)
	t.Cleanup(func() { SetRoot(old) })
	return dir
}

func TestSanitizeTemplateBlank(t *testing.T) {
	if got := SanitizeTemplate("  "); got != DefaultNameTemplate {
		t.Fatalf("留空应恢复默认，实际 %q", got)
	}
}

func TestSanitizeTemplateKeepsNormal(t *testing.T) {
	in := "%(title)s [%(id)s].%(ext)s"
	if got := SanitizeTemplate(in); got != in {
		t.Fatalf("正常模板被改动：%q", got)
	}
}

func TestSanitizeTemplateRejectsTraversal(t *testing.T) {
	for _, bad := range []string{"..\\evil.mp4", "../../etc/passwd", "sub/../../x.mp4"} {
		if got := SanitizeTemplate(bad); got != DefaultNameTemplate {
			t.Fatalf("目录穿越没拦住 %q → %q", bad, got)
		}
	}
}

func TestSanitizeTemplateRejectsAbsolute(t *testing.T) {
	for _, bad := range []string{"/etc/x.mp4", `C:\Windows\x.mp4`, `\x.mp4`} {
		if got := SanitizeTemplate(bad); got != DefaultNameTemplate {
			t.Fatalf("绝对路径没拦住 %q → %q", bad, got)
		}
	}
}

func TestSanitizeRateAccepted(t *testing.T) {
	cases := map[string]string{
		"5M": "5M", "500K": "500K", "1.5M": "1.5M",
		"": "", "0": "0",
	}
	for in, want := range cases {
		if got := SanitizeRate(in); got != want {
			t.Fatalf("SanitizeRate(%q)=%q，期望 %q", in, got, want)
		}
	}
}

func TestSanitizeRateRejectsJunk(t *testing.T) {
	for _, bad := range []string{"abc", "5M; rm -rf", "1G", "--foo"} {
		if got := SanitizeRate(bad); got != "" {
			t.Fatalf("非法限速没拦住 %q → %q", bad, got)
		}
	}
}

// "infinite" 以前从这条路一并放过，结果拼进 --limit-rate infinite，
// 每条下载都死在解析参数上 —— 限速没有"无限"这种写法。
func TestSanitizeRateNoLongerAcceptsInfinite(t *testing.T) {
	for _, in := range []string{"infinite", "inf", "none", "-1"} {
		if got := SanitizeRate(in); got != "" {
			t.Errorf("限速不该认 %q，实际 %q", in, got)
		}
	}
}

// 缺陷#8：infinite 一旦真进了命令行，死链就把唯一的工作线程永久占住，
// 队列不再排空、空闲退出永不触发。上限是夹住，不是拒绝——直播确实要很大值。
func TestSanitizeRetriesCapsTheBudget(t *testing.T) {
	cases := []struct {
		in       string
		want     string
		wantNote bool
	}{
		{"", "", false},
		{"20", "20", false},
		{"0", "0", false},
		{"100", "100", false},
		{"infinite", strconv.Itoa(MaxRetryLimit), true},
		{"INFINITE", strconv.Itoa(MaxRetryLimit), true},
		{"100000", strconv.Itoa(MaxRetryLimit), true},
		{"abc", "", true},
		{"20; rm -rf", "", true},
	}
	for _, c := range cases {
		got, note := SanitizeRetries(c.in)
		if got != c.want {
			t.Errorf("SanitizeRetries(%q)=%q，期望 %q", c.in, got, c.want)
		}
		if (note != "") != c.wantNote {
			t.Errorf("SanitizeRetries(%q) 的提示该有=%v，实际 %q", c.in, c.wantNote, note)
		}
		if got != "" {
			// 幂等：夹完的值再过一遍不该被改，也不该再多一条提示。
			if v, n := SanitizeRetries(got); v != got || n != "" {
				t.Errorf("不幂等：%q → %q（提示 %q）", c.in, got, n)
			}
		}
	}
}

// 被改过写法必须有中文提示落到日志里；同时存进设置的必须是数字，
// 因为 run.go 只信设置里那份值。
func TestPatchApplyClampsRetryBudget(t *testing.T) {
	tempRoot(t)
	infinite := "infinite"
	got := Patch{RetryLimit: &infinite}.Apply(Defaults())
	if got.RetryLimit != strconv.Itoa(MaxRetryLimit) {
		t.Fatalf("patch 后应夹到上限，实际 %q", got.RetryLimit)
	}
	junk := "infinite or whatever"
	dropped := Patch{RetryLimit: &junk}.Apply(Defaults())
	if dropped.RetryLimit != "" {
		t.Fatalf("读不出数字时不该下发，实际 %q", dropped.RetryLimit)
	}
	// 落盘再读回来也要是夹过的值（run.go 依赖这一点）。
	if err := Save(got); err != nil {
		t.Fatal(err)
	}
	back, err := LoadErr()
	if err != nil {
		t.Fatalf("回读失败：%v", err)
	}
	if back.RetryLimit != got.RetryLimit {
		t.Errorf("重试上限没存住：写 %q 读 %q", got.RetryLimit, back.RetryLimit)
	}
}

// 缺陷#3：设置与台账都必须是原子写。os.WriteFile 先把目标截成 0 字节，
// 进程或机器在那一瞬间没了，用户那份设置就永久没了；并发写还会互相截断，
// 而读端把读不懂的文件当成"没有设置"，下一次保存就用默认值覆盖了一切。
func TestSaveIsAtomicAndSerialised(t *testing.T) {
	tempRoot(t)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				s := Defaults()
				s.Proxy = fmt.Sprintf("socks5://127.0.0.1:%d", 10000+g*100+i)
				s.OutputDir = fmt.Sprintf("media-%d", g)
				s.Concurrent = g%4 + 1
				if err := Save(s); err != nil {
					t.Errorf("Save 失败：%v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	raw, err := os.ReadFile(SettingsFile())
	if err != nil {
		t.Fatalf("设置读不出来：%v", err)
	}
	var back Settings
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("并发写把设置文件写成了半个 JSON：%v（%q）", err, raw)
	}
	if back.OutputDir == "" || !strings.HasPrefix(back.OutputDir, "media-") {
		t.Errorf("读到一份拼盘设置：%+v", back)
	}
	leftovers, _ := filepath.Glob(SettingsFile() + ".tmp-*")
	if len(leftovers) > 0 {
		t.Errorf("临时文件留在盘上：%v", leftovers)
	}
}

// 解析失败要说得清、并且不许把原件弄丢：这是"用户的代理、输出目录、并发数
// 全没了却一句提示都没有"的那条路。
func TestLoadErrReportsAndPreservesCorruptFile(t *testing.T) {
	tempRoot(t)
	EnsureDirs()
	body := `{"proxy":"socks5://127.0.0.1:7897","output_dir":"D:/素材",`
	if err := os.WriteFile(SettingsFile(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LoadErr()
	if err == nil {
		t.Fatal("读不懂时必须回报错误，不能静默回落默认值")
	}
	if got.Proxy != Defaults().Proxy || got.OutputDir != Defaults().OutputDir {
		t.Errorf("读不懂时应整体按默认值走（不留半份数据），实际 %+v", got)
	}
	msg := err.Error()
	for _, want := range []string{"settings.json", "默认", "保留"} {
		if !strings.Contains(msg, want) {
			t.Errorf("错误信息该说清「哪个文件、回落了默认、原件在哪」，缺 %q：%s", want, msg)
		}
	}
	// 原件必须还能捞回来。
	matches, _ := filepath.Glob(SettingsFile() + ".bad-*")
	if len(matches) != 1 {
		t.Fatalf("该留一份原件备份，实际 %v", matches)
	}
	kept, err := os.ReadFile(matches[0])
	if err != nil || string(kept) != body {
		t.Errorf("备份内容与原件不符：%q %v", kept, err)
	}
	// Load 也要把这件事写进日志（返回值形状没变，老调用方照旧安全）。
	if Load().Proxy != Defaults().Proxy {
		t.Errorf("Load 的回落路径不该变")
	}
	if _, err := os.ReadFile(SettingsFile()); err != nil {
		t.Errorf("LoadErr 不该把原文件删掉或改坏：%v", err)
	}
	// 再读一次只留一份备份，别把用户的目录堆成一排 .bad。
	_ = Load()
	if matches, _ := filepath.Glob(SettingsFile() + ".bad-*"); len(matches) != 1 {
		t.Errorf("备份重复了：%v", matches)
	}
}

// 设置里写对的值必须一个都不掉：这条是"静默回落 Defaults"的反面。
func TestLoadKeepsEveryUserValue(t *testing.T) {
	tempRoot(t)
	want := Defaults()
	want.Proxy = "http://127.0.0.1:7890"
	want.OutputDir = "D:/素材库"
	want.Concurrent = 4
	want.RetryLimit = "60"
	want.SubLangs = "ja,ko"
	if err := Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadErr()
	if err != nil {
		t.Fatalf("合法设置被判定为坏了：%v", err)
	}
	if got.Proxy != want.Proxy || got.OutputDir != want.OutputDir || got.Concurrent != want.Concurrent ||
		got.SubLangs != want.SubLangs || got.RetryLimit != want.RetryLimit {
		t.Errorf("用户的设置掉了几个：got %+v want %+v", got, want)
	}
}

func TestWriteFileAtomicCreatesMissingDir(t *testing.T) {
	root := tempRoot(t)
	path := filepath.Join(root, "没有这一层", "settings.json")
	if err := WriteFileAtomic(path, []byte(`{}`), 0o644); err != nil {
		t.Fatalf("缺目录时应先建出来：%v", err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "{}" {
		t.Errorf("写进去的内容不对：%q %v", raw, err)
	}
}

// archive.txt 是 yt-dlp 全程开着 append 的文件，Windows 上改名替换会被挡。
// 挡下来不能就不写了，否则台账里那一行永远删不掉。
func TestWriteWholeFallsBackWhenTargetIsHeld(t *testing.T) {
	root := tempRoot(t)
	path := filepath.Join(root, "archive.txt")
	if err := os.WriteFile(path, []byte("youtube a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Skipf("本机打不开追加句柄，跳过：%v", err)
	}
	defer f.Close()

	want := "youtube a\nyoutube b\n"
	if err := WriteWhole(path, []byte(want), 0o644); err != nil {
		t.Fatalf("目标被占着也必须写成功：%v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != want {
		t.Errorf("内容不对：%q %v", raw, err)
	}
	leftovers, _ := filepath.Glob(path + ".tmp-*")
	if len(leftovers) > 0 {
		t.Errorf("改名失败的临时文件没清掉：%v", leftovers)
	}
}

func TestApplyPatchesOnlyPresentFields(t *testing.T) {
	base := Defaults()
	name := "%(uploader)s - %(title)s.%(ext)s"
	conc := 3
	p := Patch{NameTemplate: &name, Concurrent: &conc}
	got := p.Apply(base)
	if got.NameTemplate != name {
		t.Fatalf("命名模板没生效：%q", got.NameTemplate)
	}
	if got.Concurrent != 3 {
		t.Fatalf("并发没生效：%d", got.Concurrent)
	}
	// 没给的字段保持原值
	if got.OutputDir != base.OutputDir {
		t.Fatalf("未指定的字段被改动：%q", got.OutputDir)
	}
	if got.AutoProxy != base.AutoProxy {
		t.Fatalf("未指定的字段被改动：%v", got.AutoProxy)
	}
}

func TestApplyClampsConcurrent(t *testing.T) {
	for _, tc := range []struct{ in, want int }{{0, 1}, {99, 4}, {-5, 1}} {
		n := tc.in
		got := Patch{Concurrent: &n}.Apply(Defaults())
		if got.Concurrent != tc.want {
			t.Fatalf("并发 %d 应夹到 %d，实际 %d", tc.in, tc.want, got.Concurrent)
		}
	}
}

func TestApplyRejectsUnsafeTemplate(t *testing.T) {
	bad := "../../escape.mp4"
	got := Patch{NameTemplate: &bad}.Apply(Defaults())
	if got.NameTemplate != DefaultNameTemplate {
		t.Fatalf("不安全的模板应被拒：%q", got.NameTemplate)
	}
}

func TestApplyClearsProxyWhenEmpty(t *testing.T) {
	base := Defaults()
	base.Proxy = "socks5://127.0.0.1:7897"
	empty := ""
	got := Patch{Proxy: &empty}.Apply(base)
	if got.Proxy != "" {
		t.Fatalf("空串应表示清除代理，实际 %q", got.Proxy)
	}
}

func TestDefaults(t *testing.T) {
	d := Defaults()
	// 空闲自动退出 11-01 已整体删除（前后台一体：前台没退，程序就不退）。
	// 这里钉住它的**替代品**：队列排空后的动作默认是「什么都不做」，
	// 也就是默认绝不自动退出 —— 要退必须用户自己选。
	if d.AfterFinish != "none" {
		t.Fatalf("默认不该自动退出，实际 after_finish=%q", d.AfterFinish)
	}
	if d.AutoRetry != 1 {
		t.Fatalf("自动重试默认应为 1 次，实际 %d", d.AutoRetry)
	}
	if !d.AutoCleanTemp {
		t.Fatal("自动清理碎片默认应开启")
	}
	if d.NameTemplate != DefaultNameTemplate {
		t.Fatalf("命名模板默认应为内置值，实际 %q", d.NameTemplate)
	}
	if !afterFinishAllowed[d.AfterFinish] {
		t.Fatalf("完成后动作默认值非法：%q", d.AfterFinish)
	}
}

func TestOutputDirResolvesRelativeToRoot(t *testing.T) {
	root := tempRoot(t)
	got, err := OutputDir(Defaults())
	if err != nil {
		t.Fatalf("OutputDir 失败：%v", err)
	}
	want := filepath.Join(root, "media")
	if got != want {
		t.Fatalf("相对目录应解析到项目根下：got %q want %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("输出目录应被自动创建：%v", err)
	}
}

func TestOutputDirKeepsAbsolute(t *testing.T) {
	tempRoot(t)
	abs := filepath.Join(os.TempDir(), "nagi-abs-test")
	got, err := OutputDir(Settings{OutputDir: abs})
	if err != nil {
		t.Fatalf("OutputDir 失败：%v", err)
	}
	if got != abs {
		t.Fatalf("绝对路径不该被改写：got %q want %q", got, abs)
	}
	_ = os.RemoveAll(abs)
}

func TestWritableDetectsBadDir(t *testing.T) {
	if Writable(filepath.Join(os.TempDir(), "nagi-no-such-dir-xyz-123")) {
		t.Fatal("不存在的目录应判定为不可写")
	}
	if !Writable(os.TempDir()) {
		t.Fatal("临时目录应判定为可写")
	}
}

func TestChildEnvForcesUTF8(t *testing.T) {
	env := ChildEnv()
	seen := 0
	for _, kv := range env {
		if kv == "PYTHONIOENCODING=utf-8" || kv == "PYTHONUTF8=1" {
			seen++
		}
	}
	if seen != 2 {
		t.Fatalf("子进程应强制 UTF-8，实际命中 %d 项", seen)
	}
}

// A scheme-less address is what people actually type. It used to reach yt-dlp as
// --proxy "127.0.0.1:7897", which yt-dlp rejects outright.
//
// SOCKS 的默认端口也必须补上：以前 internal/proxy 与这里各有一份归一化，而这边
// 那份不补端口，于是手填 socks5://127.0.0.1 的人会把一条没有端口的地址交给 PO
// token 边车（见 potProxy），报出来的错和"代理坏了"长得一模一样。两份合一之后
// 这一条被钉在这里。
func TestNormalizeProxy(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"  ", ""},
		{"127.0.0.1:7897", "http://127.0.0.1:7897"},
		{"socks5://127.0.0.1:7897", "socks5://127.0.0.1:7897"},
		{"socks5://127.0.0.1", "socks5://127.0.0.1:1080"},
		{"socks5://user:pass@127.0.0.1", "socks5://user:pass@127.0.0.1:1080"},
		{"socks5://[::1]", "socks5://[::1]:1080"},
		{"socks5://[::1]:1080", "socks5://[::1]:1080"},
		{"http://[::1]:8080", "http://[::1]:8080"},
		{"SOCKS5://127.0.0.1", "SOCKS5://127.0.0.1:1080"},
	}
	for _, c := range cases {
		if got := NormalizeProxy(c.in); got != c.want {
			t.Errorf("NormalizeProxy(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// potProxy 吃的是同一份归一化：手填不带端口的 socks5 也必须能交到边车手上。
func TestPotProxyBackfillsSOCKSPort(t *testing.T) {
	s := Defaults()
	s.Proxy = "socks5://127.0.0.1"
	if got := potProxy(s); got != "socks5://127.0.0.1:1080" {
		t.Errorf("potProxy 该补默认端口，实际 %q", got)
	}
}

// The scheme decides which variables are safe: HTTP(S)_PROXY are read by
// Python's urllib too, and a socks5 value there makes it choke.
func TestProxyEnvVarsByScheme(t *testing.T) {
	http := strings.Join(proxyEnvVars(Settings{Proxy: "http://127.0.0.1:7890"}), "\n")
	for _, want := range []string{"HTTP_PROXY=http://127.0.0.1:7890", "http_proxy=http://127.0.0.1:7890",
		"HTTPS_PROXY=http://127.0.0.1:7890", "https_proxy=http://127.0.0.1:7890",
		"ALL_PROXY=http://127.0.0.1:7890", "all_proxy=http://127.0.0.1:7890"} {
		if !strings.Contains(http, want) {
			t.Errorf("http 代理缺少 %s", want)
		}
	}
	socks := strings.Join(proxyEnvVars(Settings{Proxy: "socks5://127.0.0.1:7897"}), "\n")
	if !strings.Contains(socks, "ALL_PROXY=socks5://127.0.0.1:7897") ||
		!strings.Contains(socks, "all_proxy=socks5://127.0.0.1:7897") {
		t.Errorf("socks5 应写 ALL_PROXY 两种大小写：%s", socks)
	}
	if strings.Contains(socks, "HTTP_PROXY=") || strings.Contains(socks, "http_proxy=") {
		t.Errorf("socks5 不该写进 HTTP(S)_PROXY，urllib 会不认：%s", socks)
	}
	if got := proxyEnvVars(Settings{}); got != nil {
		t.Errorf("没有代理时不该导出任何变量：%v", got)
	}
	if got := proxyEnvVars(Settings{Proxy: "127.0.0.1:7897"}); len(got) == 0 {
		t.Errorf("缺 scheme 的地址也要补全后导出，不能直接放弃")
	}
}

// #14：子进程（以及 yt-dlp 内嵌的 Python）会在 %TEMP% 里建临时目录。有些机器上
// 那目录被策略禁写，Python 的 mkdtemp 直接 EPERM，报错里一个字都不会提临时目录。
// 所以统一指到便携目录里我们自己的 data\tmp —— 那是我们建的，一定能写。
func TestChildEnvRedirectsTempIntoPortableFolder(t *testing.T) {
	tempRoot(t)
	// 宿主的旧值必须被换掉，否则新值排在后头也盖不住前面的。
	t.Setenv("TMP", `C:\Windows\Temp`)
	t.Setenv("TEMP", `C:\Windows\Temp`)

	env := ChildEnv()
	want := "TMP=" + TmpDir()
	var got string
	hostLeft := false
	for _, kv := range env {
		if kv == want {
			got = kv
		}
		if kv == `TMP=C:\Windows\Temp` || kv == `TEMP=C:\Windows\Temp` {
			hostLeft = true
		}
	}
	if got == "" {
		t.Fatalf("TMP 没有指向 data\\tmp（期望 %s）", want)
	}
	if hostLeft {
		t.Error("宿主的 TMP/TEMP 没被换掉，新值会被旧值盖住")
	}
	for _, want := range []string{"TEMP=" + TmpDir(), "TMPDIR=" + TmpDir()} {
		found := false
		for _, kv := range env {
			if kv == want {
				found = true
			}
		}
		if !found {
			t.Errorf("缺少 %s", want)
		}
	}
	if _, err := os.Stat(TmpDir()); err != nil {
		t.Errorf("临时目录该由 ChildEnv 顺手建出来：%v", err)
	}
}

// #38：env 通道以前会把不认识的写法静默丢掉 —— 设置了代理而子进程一个代理变量
// 都没有，排查时完全看不出来。裸 "socks://" 就是这么没的。
func TestProxyEnvVarsNoLongerDropsBareSocks(t *testing.T) {
	for _, raw := range []string{"socks://127.0.0.1:7897", "socks5://127.0.0.1:7897",
		"socks5h://127.0.0.1:7897"} {
		got := strings.Join(proxyEnvVars(Settings{Proxy: raw}), "\n")
		if !strings.Contains(got, "ALL_PROXY="+raw) {
			t.Errorf("%s 应写进 ALL_PROXY，实际：%q", raw, got)
		}
		if strings.Contains(got, "HTTP_PROXY=") {
			t.Errorf("%s 不该写进 HTTP_PROXY，urllib 不认：%q", raw, got)
		}
	}
	// socks4 仍然明确拒绝（本程序不支持），不能因为"不丢"就把它也放过去。
	if got := proxyEnvVars(Settings{Proxy: "socks4://127.0.0.1:7897"}); got != nil {
		t.Errorf("socks4 该被拒绝，实际：%v", got)
	}
}

// The token must be minted on the same egress that later presents it, so
// ffmpeg_proxy no longer gets to redirect it.
func TestPotProxyFollowsMainEgress(t *testing.T) {
	got := potProxy(Settings{Proxy: "socks5://127.0.0.1:7897", FfmpegProxy: "http://127.0.0.1:7890"})
	if got != "socks5://127.0.0.1:7897" {
		t.Errorf("potProxy 被 ffmpeg_proxy 带偏了：%q", got)
	}
}

// yt-dlp reads --plugin-dirs as a container whose subdirectories are the plugin
// packages. Flattening the tree one level up looks tidier and silently loads
// nothing, so PotPluginDir has to refuse the flattened shape.
func TestPotPluginDirRequiresPackageLayout(t *testing.T) {
	root := tempRoot(t)
	flat := filepath.Join(root, "plugins", "yt_dlp_plugins", "extractor")
	if err := os.MkdirAll(flat, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(flat, "getpot_bgutil_cli.py"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := PotPluginDir(); got != "" {
		t.Fatalf("拍平的目录 yt-dlp 找不到插件，应判为不可用，实际 %q", got)
	}
	nested := filepath.Join(root, "plugins", "bgutil-ytdlp-pot-provider", "yt_dlp_plugins", "extractor")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "getpot_bgutil_cli.py"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := PotPluginDir(); got != filepath.Join(root, "plugins") {
		t.Fatalf("嵌套布局应返回容器目录，实际 %q", got)
	}
}

func TestPotAvailableNeedsBothHalves(t *testing.T) {
	root := tempRoot(t)
	on := true
	off := false
	if PotAvailable(Settings{PoToken: on}) {
		t.Fatal("空目录里不该判定为可用")
	}
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "bgutil-pot.exe"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if PotAvailable(Settings{PoToken: on}) {
		t.Fatal("只有 exe 没有插件目录时不可用")
	}
	inner := filepath.Join(root, "plugins", "bgutil-ytdlp-pot-provider", "yt_dlp_plugins", "extractor")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if !PotAvailable(Settings{PoToken: on}) {
		t.Fatal("两半都齐时应判定可用")
	}
	if PotAvailable(Settings{PoToken: off}) {
		t.Fatal("设置里关掉就不该挂")
	}
}

// PotArgs is only ever emitted for the rescue round, and its separator rules are
// what made the token silently unused once already.
func TestPotArgsShape(t *testing.T) {
	root := tempRoot(t)
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "bgutil-pot.exe"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "plugins", "bgutil-ytdlp-pot-provider",
		"yt_dlp_plugins", "extractor"), 0o755); err != nil {
		t.Fatal(err)
	}
	args := PotArgs(Settings{PoToken: true}, false)
	if args != nil {
		t.Fatalf("平时不该挂 PO token 参数：%v", args)
	}
	joined := strings.Join(PotArgs(Settings{PoToken: true}, true), " ")
	if !strings.Contains(joined, "player_client=web;fetch_pot=always") {
		t.Errorf("两个键必须用分号分隔，逗号会被当成同一个键的取值列表：%s", joined)
	}
	// 11-29 全修 P1：player_skip=webpage 会跳掉观看页，带登录态时拿不到
	// Data Sync ID，GVS PO Token 铸不出（同出口对照实验去掉后即成功）。
	// 这条断言钉住「不许再加回来」。
	if strings.Contains(joined, "player_skip") {
		t.Errorf("救援轮不能跳过观看页：%s", joined)
	}
	if strings.Contains(joined, "bgutil-ytdlp-pot-provider") {
		t.Errorf("--plugin-dirs 应指向拍平后的 plugins 目录：%s", joined)
	}
}

// 老设置文件里没写的键，必须保持默认值而不是零值。这条是被真 bug 逼出来的：
// data/settings.json 里没有 po_token 这一键，而 LoadErr 以前把文件解到另一个变量
// 再整份替换（s = doc），于是 po_token 静默变成 false —— PO token 救援回合
// "装了但一次都没跑过"，界面只淡淡的来一句"设置里已关闭"，谁也不会想到去查。
func TestLoadKeepsDefaultsForMissingKeys(t *testing.T) {
	tempRoot(t)
	// 只写三个键，模拟一份很老的文件
	if err := WriteFileAtomic(SettingsFile(),
		[]byte(`{"proxy":"http://127.0.0.1:7890","concurrent":3,"output_dir":"media"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got := Load()
	d := Defaults()
	if !got.PoToken {
		t.Errorf("文件里没有 po_token 这一键，该保持默认 %v，实际读成了 false", d.PoToken)
	}
	if got.NameTemplate != d.NameTemplate {
		t.Errorf("缺 name_template 该回默认，实际 %q", got.NameTemplate)
	}
	if got.SubLangs != d.SubLangs {
		t.Errorf("缺 sub_langs 该回默认，实际 %q", got.SubLangs)
	}
	if got.LiveSplitMin != d.LiveSplitMin {
		t.Errorf("直播切片分钟数缺键没回默认：%d", got.LiveSplitMin)
	}
	// 写了的那几个必须照用户的来
	if got.Proxy != "http://127.0.0.1:7890" || got.Concurrent != 3 || got.OutputDir != "media" {
		t.Errorf("用户写过的值丢了：%+v", got)
	}
}

// 反过来也成立：显式写了 false 就必须是 false。设置页那颗 PO 开关靠这条才有意义。
func TestLoadHonoursExplicitFalse(t *testing.T) {
	tempRoot(t)
	if err := WriteFileAtomic(SettingsFile(), []byte(`{"po_token":false,"auto_clean_temp":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got := Load()
	if got.PoToken || got.AutoCleanTemp {
		t.Errorf("显式写了 false 却被读成默认：po_token=%v auto_clean_temp=%v", got.PoToken, got.AutoCleanTemp)
	}
}

// 文件坏了必须按默认值走，而且不能把"解析到一半"的半成品留在手里。
func TestLoadCorruptFileReturnsPureDefaults(t *testing.T) {
	tempRoot(t)
	broken := []byte(`{"proxy":"http://127.0.0.1:7890","concurrent":`)
	if err := WriteFileAtomic(SettingsFile(), broken, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LoadErr()
	if err == nil {
		t.Fatal("坏文件该报错")
	}
	if got.Proxy != Defaults().Proxy || !got.PoToken {
		t.Errorf("坏了却返回了半份用户设置：%+v", got)
	}
}

// 直连（Proxy 为空）时子进程不许继承宿主的代理变量：11-17 的 B 站事故就是
// 境内站判直连后 yt-dlp 读了宿主残留的 socks5 环境变量（连接被拒）。配置了
// 代理的场景不受影响：proxyEnvVars 仍按既有规则注入配置值。
func TestChildEnvForStripsHostProxyOnDirect(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://10.0.0.1:7890")
	t.Setenv("HTTPS_PROXY", "http://10.0.0.1:7890")
	t.Setenv("ALL_PROXY", "socks5://10.0.0.1:7897")
	env := ChildEnvFor(Settings{})
	for _, kv := range env {
		up := strings.ToUpper(kv)
		if strings.HasPrefix(up, "HTTP_PROXY=") || strings.HasPrefix(up, "HTTPS_PROXY=") || strings.HasPrefix(up, "ALL_PROXY=") {
			t.Fatalf("直连时不该继承宿主代理变量：%s", kv)
		}
	}
	env2 := ChildEnvFor(Settings{Proxy: "socks5://127.0.0.1:7897"})
	found := false
	for _, kv := range env2 {
		if strings.Contains(kv, "socks5://127.0.0.1:7897") {
			found = true
		}
	}
	if !found {
		t.Fatalf("配置代理时 proxyEnvVars 注入值丢失")
	}
}

// 12-11 全修：宿主残留的 NO_PROXY 会让刚注入的配置代理被 Python/urllib
// 按域名悄悄绕开，表现和"代理没生效"一样。ChildEnvFor 里对 kv 做 ToUpper，
// 所以大小写两种拼写都由同一条判据挡住（Windows 环境变量名大小写不敏感，
// 这里只设小写那一种来验证）。
func TestChildEnvForStripsHostNoProxy(t *testing.T) {
	t.Setenv("no_proxy", ".youtube.com,localhost")
	for _, s := range []Settings{
		{},
		{Proxy: "socks5://127.0.0.1:7897"},
	} {
		for _, kv := range ChildEnvFor(s) {
			if strings.HasPrefix(strings.ToUpper(kv), "NO_PROXY=") {
				t.Fatalf("子进程不该继承宿主 NO_PROXY：%s", kv)
			}
		}
	}
}
