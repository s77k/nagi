//go:build windows

package browsers

import (
	"os"
	"sort"
	"strings"
	"syscall"
	"testing"
)

// 读值这一层不许把没展开的 %VAR% 交出去：交出去之后 putExe 只会因 stat 不过把它扔掉，
// 对外症状和"没装这个浏览器"一模一样。本机 App Paths 里确实有 6 条 REG_EXPAND_SZ
// （如 %SystemRoot%\system32\WindowsPowerShell\v1.0\PowerShell.exe），所以撤掉
// regDefaultValue 里那次展开，这条会红 —— 不是摆设。
func TestReadValuesAreNeverUnexpandedTemplates(t *testing.T) {
	ph, err := regOpen(syscall.HKEY_LOCAL_MACHINE, appPathsKey, syscall.KEY_WOW64_64KEY)
	if err != nil {
		t.Skip("这台机器上没有 App Paths 这个键")
	}
	defer syscall.RegCloseKey(ph)
	seen := 0
	for _, child := range regSubKeys(ph) {
		v, err := regDefaultValue(ph, child)
		if err != nil {
			continue
		}
		seen++
		if strings.Contains(v, "%") {
			t.Errorf("%s 的值没展开就交出来了：%q", child, v)
		}
	}
	if seen == 0 {
		t.Error("App Paths 一个值都没读到")
	}
	t.Logf("App Paths 读到 %d 个值，全部已展开", seen)
}

// 注册表那层是真要在 Windows 上跑一次的：视图开错、UTF-16 长度算错、值类型没认出来，
// 症状都是"一条都没读到"，而这在桩测里永远看不出来（桩测喂的是 map）。
// 断言只挑普遍成立的：读到的每一条都得是盘上真实的 exe。
//
// 商店别名（`\WindowsApps\`）那条**故意不在这里断言**：这台机器注册表里 13 条
// WindowsApps 值全都 stat 不过（那个目录普通用户没读权限），所以撤掉 putExe 里那道
// 判断，这个测试照样绿 —— 真正挡住它的是 stat，不是那道判断（变异体实测过）。
// 那道判断由 TestPutExeRejectsStoreAliasAndMissingFiles 钉，它会先造出文件再验。
func TestRegistryScanOnRealMachine(t *testing.T) {
	got := regScan()
	lines := make([]string, 0, len(got))
	for exe, p := range got {
		if !strings.HasSuffix(exe, ".exe") {
			t.Errorf("键名该是小写 exe 文件名：%q", exe)
		}
		if !strings.HasSuffix(strings.ToLower(p), ".exe") {
			t.Errorf("%s 收进来的不是 exe：%s", exe, p)
		}
		if strings.Contains(p, "%") {
			t.Errorf("%s 的环境变量没展开就收了：%s", exe, p)
		}
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s 指向一个不在盘上的路径：%s", exe, p)
		}
		lines = append(lines, exe+"="+p)
	}
	sort.Strings(lines)
	t.Logf("注册表读到 %d 项：%s", len(got), strings.Join(lines, " | "))
	if len(got) == 0 {
		t.Error("这台机器装着 Chrome / Edge / 千问，注册表却一条都没读到 —— 八成是解码或视图开错了")
	}
}

// 安装器把浏览器写成 REG_EXPAND_SZ（%SystemRoot%、%ProgramFiles% 这类）是常见形态。
// 不展开就只能拿 "%SystemRoot%\…chrome.exe" 去 stat，结果是"明明装了却说没装"，
// 而且只在这类安装方式的人机器上出现 —— 本机 App Paths 的 33 个子键里就有 6 条这么丢的。
func TestExpandEnvMakesExpandableValuesUsable(t *testing.T) {
	dir := t.TempDir()
	exe := touchExe(t, dir, `Chrome\Application\chrome.exe`)
	t.Setenv("nagiPF", dir)

	if got := expandEnv(`%nagiPF%\Chrome\Application\chrome.exe`); got != exe {
		t.Errorf("没展开成真实路径：%q", got)
	}
	// 注册表里变量的大小写全看安装器怎么写，Windows 的环境变量不区分大小写。
	if got := expandEnv(`%nagipf%\Chrome\Application\chrome.exe`); got != exe {
		t.Errorf("变量名大小写不同就该照样展开：%q", got)
	}
	out := map[string]string{}
	putExe(out, expandEnv(`"%nagiPF%\Chrome\Application\chrome.exe" -- "%1"`))
	if out["chrome.exe"] == "" {
		t.Errorf("带变量的注册表值没收进来：%v", out)
	}

	// 认不出的变量原样留着，随后被 stat 挡掉：宁可少收，也不拿半截模板当路径。
	putExe(out, expandEnv(`%nagiNoSuchVar%\Edge\msedge.exe`))
	if _, bad := out["msedge.exe"]; bad {
		t.Errorf("没展开的值被当成真路径收了：%v", out)
	}
}

// 第二次问不该再扫一遍注册表（每次刷新设置页都要问一轮，扫一次几十毫秒是看得见的）。
func TestRegistryScanIsCachedOnce(t *testing.T) {
	oldLookup, oldMap, oldDone := regLookup, regMap, regDone
	calls := 0
	regLookup = func() map[string]string { calls++; return regScan() }
	regMap, regDone = nil, false
	t.Cleanup(func() {
		regLookup, regMap, regDone = oldLookup, oldMap, oldDone
	})
	for i := 0; i < 3; i++ {
		regPath("chrome.exe")
	}
	if calls != 1 {
		t.Errorf("注册表被扫了 %d 次，该只扫一次", calls)
	}
}
