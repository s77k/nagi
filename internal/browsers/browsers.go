// Package browsers discovers which desktop browsers are installed so the
// settings page can offer a one-click route to the matching extension page.
//
// Deliberately read-only: it only stats known install paths. It never writes
// policies, never launches anything, and never touches a browser's cookie store.
// Standard library only, matching the rest of the project.
package browsers

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Kind separates the two extension ecosystems we can give directions for.
type Kind string

const (
	// KindChromium covers Chrome, Edge and every Chromium-based domestic browser
	// (QQ, 360, Sogou, 2345, Twinkstar...). They all load unpacked MV3
	// extensions from chrome://extensions.
	KindChromium Kind = "chromium"
	// KindFirefox uses about:debugging and a different manifest flavour.
	KindFirefox Kind = "firefox"
)

// Browser is one entry in the catalog, filled in with what we found on disk.
type Browser struct {
	Key string `json:"key"`
	// Label is the name shown in the UI.
	Label string `json:"label"`
	// Kind picks the wording of the install steps.
	Kind Kind `json:"kind"`
	// Found is true when the executable exists on this machine.
	Found bool `json:"found"`
	// Path is the resolved executable, empty when not found.
	Path string `json:"path"`
	// ExtPage is the browser's own extension management URL.
	ExtPage string `json:"ext_page"`
	// StoreURL opens the add-on store already filtered to cookie exporters.
	StoreURL string `json:"store_url"`
}

// catalog is the browser list we know how to guide the user through. Order
// matters: the first matching path wins, and the UI keeps this order.
var catalog = []Browser{
	{Key: "edge", Label: "Edge", Kind: KindChromium,
		ExtPage:  "edge://extensions",
		StoreURL: "https://microsoftedge.microsoft.com/addons/search/cookies.txt%20export"},
	{Key: "chrome", Label: "Chrome", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "qq", Label: "QQ浏览器", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "360chrome", Label: "360极速浏览器", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "360se", Label: "360安全浏览器", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "sogou", Label: "搜狗浏览器", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "2345", Label: "2345加速浏览器", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "twinkstar", Label: "星愿浏览器", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "brave", Label: "Brave", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "opera", Label: "Opera", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "vivaldi", Label: "Vivaldi", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	// Chromium 开源版：绿色版/便携版用户装的就是它，不认识 chrome.exe 这个名字。
	{Key: "chromium", Label: "Chromium", Kind: KindChromium,
		ExtPage:  "chrome://extensions",
		StoreURL: "https://chromewebstore.google.com/search/cookies.txt%20export"},
	{Key: "firefox", Label: "Firefox", Kind: KindFirefox,
		ExtPage:  "about:debugging#/runtime/this-firefox",
		StoreURL: "https://addons.mozilla.org/firefox/search/?q=cookies.txt"},
}

// Windows install paths per catalog key. "%APPDATA%" expands to the user
// roaming dir, "%LOCALAPPDATA%" to the local one.
//
// Order matters: cheap, canonical locations first, then the root-level
// installs that domestic browsers favour. QQ浏览器 in particular is very often
// dropped straight into C:\QQBrowser\, so guessing only Program Files silently
// misses it even while the browser is running.
var windowsPaths = map[string][]string{
	"chrome": {
		`%ProgramFiles%\Google\Chrome\Application\chrome.exe`,
		`%ProgramFiles(x86)%\Google\Chrome\Application\chrome.exe`,
		`%LOCALAPPDATA%\Google\Chrome\Application\chrome.exe`,
		`C:\Chrome\Application\chrome.exe`,
	},
	"edge": {
		`%ProgramFiles(x86)%\Microsoft\Edge\Application\msedge.exe`,
		`%ProgramFiles%\Microsoft\Edge\Application\msedge.exe`,
		`%LOCALAPPDATA%\Microsoft\Edge\Application\msedge.exe`,
	},
	"qq": {
		`%LOCALAPPDATA%\Tencent\QQBrowser\QQBrowser.exe`,
		`%ProgramFiles(x86)%\Tencent\QQBrowser\QQBrowser.exe`,
		`%ProgramFiles%\Tencent\QQBrowser\QQBrowser.exe`,
		`C:\QQBrowser\QQBrowser.exe`,
		`C:\Program Files\QQBrowser\QQBrowser.exe`,
	},
	"360chrome": {
		`%LOCALAPPDATA%\360Chrome\Chrome\Application\360chrome.exe`,
		`%ProgramFiles(x86)%\360\360Chrome\Chrome\Application\360chrome.exe`,
		`%ProgramFiles%\360\360Chrome\Chrome\Application\360chrome.exe`,
		`C:\360Chrome\Chrome\Application\360chrome.exe`,
		`%APPDATA%\360Chrome\Chrome\Application\360chrome.exe`,
	},
	"360se": {
		`%ProgramFiles(x86)%\360\360se6\Application\360se.exe`,
		`%ProgramFiles%\360\360se6\Application\360se.exe`,
		`%LOCALAPPDATA%\360se6\Application\360se.exe`,
		`C:\360se6\Application\360se.exe`,
		`%APPDATA%\360se6\Application\360se.exe`,
	},
	"sogou": {
		`%LOCALAPPDATA%\SogouExplorer\SogouExplorer.exe`,
		`%ProgramFiles(x86)%\Sogou\SogouExplorer\SogouExplorer.exe`,
		`%ProgramFiles%\Sogou\SogouExplorer\SogouExplorer.exe`,
		`C:\SogouExplorer\SogouExplorer.exe`,
	},
	"2345": {
		`%LOCALAPPDATA%\2345Explorer\2345Explorer.exe`,
		`%ProgramFiles(x86)%\2345Soft\2345Explorer\2345Explorer.exe`,
		`%ProgramFiles%\2345Soft\2345Explorer\2345Explorer.exe`,
		`C:\2345Explorer\2345Explorer.exe`,
	},
	"twinkstar": {
		`%LOCALAPPDATA%\Twinkstar\TSBrowser\TSBrowser.exe`,
		`C:\TSBrowser\TSBrowser.exe`,
	},
	"brave": {
		`%LOCALAPPDATA%\BraveSoftware\Brave-Browser\Application\brave.exe`,
		`%ProgramFiles%\BraveSoftware\Brave-Browser\Application\brave.exe`,
	},
	"opera": {
		// 只猜真 exe，不猜 launcher.exe：那个壳子会再拉起一次 opera.exe，
		// 我们等的 DevToolsActivePort 就落在死掉的第一个进程手里。
		`%LOCALAPPDATA%\Programs\Opera\opera.exe`,
		`%ProgramFiles%\Opera\opera.exe`,
	},
	"vivaldi": {
		`%LOCALAPPDATA%\Vivaldi\Application\vivaldi.exe`,
		`%ProgramFiles%\Vivaldi\Application\vivaldi.exe`,
	},
	"chromium": {
		`%LOCALAPPDATA%\Chromium\Application\chrome.exe`,
		`%ProgramFiles%\Chromium\Application\chrome.exe`,
	},
	"firefox": {
		`%ProgramFiles%\Mozilla Firefox\firefox.exe`,
		`%ProgramFiles(x86)%\Mozilla Firefox\firefox.exe`,
	},
}

// Detect walks the catalog and reports which browsers exist on this machine.
func Detect() []Browser {
	out := make([]Browser, 0, len(catalog))
	for _, b := range catalog {
		if p, ok := resolve(b.Key); ok {
			b.Found = true
			b.Path = p
		}
		out = append(out, b)
	}
	return out
}

// ByKey returns the catalog entry (found or not) for a key.
func ByKey(key string) *Browser {
	key = strings.ToLower(strings.TrimSpace(key))
	for i := range catalog {
		if catalog[i].Key == key {
			b := catalog[i]
			if p, ok := resolve(b.Key); ok {
				b.Found = true
				b.Path = p
			}
			return &b
		}
	}
	return nil
}

// resolve 找一个浏览器的可执行文件。顺序：
//  1. 注册表（App Paths / StartMenuInternet）—— 安装器自己写的，装在哪个盘都知道；
//  2. 猜路径表 —— 注册表缺项的老安装、绿色版；
//  3. 都没有就算没装。
//
// 不搜 PATH：Go 在 Windows 上的 LookPath 会连"当前目录"一起搜，而本程序的当前目录
// 就是项目根 —— 谁往文件夹里丢一个 chrome.exe，我们就可能去起它，那不是特性。
func resolve(key string) (string, bool) {
	for _, exe := range exeNames[key] {
		if p, ok := regPath(exe); ok {
			return p, true
		}
	}
	for _, p := range candidates(key) {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
	}
	return "", false
}

// exeNames 是各浏览器在注册表 / 磁盘上的 exe 名（小写）。一个键可以有多个：
// Chromium 的注册项叫 chromium.exe，装完的可执行文件却叫 chrome.exe。
var exeNames = map[string][]string{
	"chrome": {"chrome.exe"},
	"edge":   {"msedge.exe"},
	// 只认 chromium.exe：写上 chrome.exe 会让"装了 Chrome"的机器同时报"装了
	// Chromium"，设置页多出一样的一行。
	"chromium":  {"chromium.exe"},
	"brave":     {"brave.exe"},
	"opera":     {"opera.exe"},
	"vivaldi":   {"vivaldi.exe"},
	"firefox":   {"firefox.exe"},
	"qq":        {"qqbrowser.exe"},
	"360chrome": {"360chrome.exe", "360chromeex.exe"},
	"360se":     {"360se.exe"},
	"sogou":     {"sogouexplorer.exe"},
	"2345":      {"2345explorer.exe"},
	"twinkstar": {"tsbrowser.exe"},
}

// 注册表读来的那张表整个进程只扫一次：设置页每次刷新都要问"装了哪些浏览器"，
// 而浏览器不会用着用着就换目录。regLookup 与 regDone 是给测试留的缝
// （单测不该真去读这台机器的注册表）。
var (
	regMu     sync.Mutex
	regMap    map[string]string
	regDone   bool
	regLookup = func() map[string]string { return regScan() }
)

func regPath(exe string) (string, bool) {
	regMu.Lock()
	defer regMu.Unlock()
	if !regDone {
		regMap, regDone = regLookup(), true
	}
	p, ok := regMap[strings.ToLower(exe)]
	return p, ok
}

// putExe 收一条注册表值：解析得出、后缀是 .exe、真的在盘上、而且不是商店包的
// 启动别名。商店（Microsoft Store）版浏览器的路径形如 `...\WindowsApps\...`，
// 那种塞不进 --remote-debugging-port 这类参数，收了也起不来。
func putExe(out map[string]string, raw string) {
	p := cleanExePath(raw)
	if p == "" {
		return
	}
	low := strings.ToLower(p)
	if strings.Contains(low, `\windowsapps\`) {
		return
	}
	if _, err := os.Stat(p); err != nil {
		return
	}
	out[filepath.Base(low)] = p
}

// cleanExePath 从注册表值里剥出可执行文件路径：去引号、去掉 ` %1` 这类参数尾巴。
// 认不出 .exe 的一律返回空 —— 宁可不收，也不要往候选里塞一个开不起来的东西。
func cleanExePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		i := strings.Index(s[1:], `"`)
		if i < 0 {
			return ""
		}
		s = s[1 : i+1]
	} else if i := strings.IndexAny(s, " %"); i > 0 {
		// 不带引号时不能直接砍到第一个空格：`C:\Program Files\Google\Chrome\…\chrome.exe`
		// 这种整条就是路径（App Paths 里 Chrome 就是这么写的，本机实测砍完只剩
		// `C:\Program`）。先按整条试，盘上真有就用它；没有才当"值 参数"那种形态砍掉尾巴。
		if _, err := os.Stat(s); err != nil {
			s = strings.TrimSpace(s[:i])
		}
	}
	if !strings.HasSuffix(strings.ToLower(s), ".exe") {
		return ""
	}
	return filepath.Clean(s)
}

// cdpOrder 是"能真的开出调试端口"的优先级，不是名字好不好听：官方 Chrome / Edge
// 最标准，Chromium 与几个真 Chromium 分支次之，国产壳子排最后 —— 它们最常见的
// 问题不是找不到，而是**忽略 --remote-debugging-port**，起来一个看得见摸不着的窗口。
// Firefox 故意不在表里：它没有这套 CDP 启动方式。
var cdpOrder = []string{"chrome", "edge", "chromium", "brave", "vivaldi", "opera",
	"360chrome", "qq", "sogou", "360se", "2345", "twinkstar"}

// cdpMaxTries 给"挨个试"设个上限：每个候选都要等到超时才算失败，机器上装了五个
// 壳子的时候，全试一遍能把一次取流拖成几分钟。
const cdpMaxTries = 4

// CdpTarget 是"图片通道打算试的这个浏览器"：路径拿去启动，Label 给界面说人话用。
type CdpTarget struct {
	Key   string
	Label string
	Path  string
}

// CdpTargets 返回自动化通道愿意依次尝试的浏览器，按 §cdpOrder 的优先级排、去重、
// 不含 Firefox。上限 cdpMaxTries：每个候选都要等到超时才算失败，装了五个壳子的
// 机器上全试一遍，能把一次取流拖成几分钟。
func CdpTargets() []CdpTarget {
	out := []CdpTarget{}
	seen := map[string]bool{}
	for _, key := range cdpOrder {
		if len(out) >= cdpMaxTries {
			break
		}
		p, ok := resolve(key)
		if !ok {
			continue
		}
		k := strings.ToLower(p)
		if seen[k] {
			continue
		}
		seen[k] = true
		label := key
		for _, b := range catalog {
			if b.Key == key {
				label = b.Label
			}
		}
		out = append(out, CdpTarget{Key: key, Label: label, Path: p})
	}
	return out
}

// candidates 给一个浏览器键拼出"该去哪儿找它"。目标平台只有 Windows：
// 猜路径表 + 注册表（`reg_windows.go`），不做跨平台 —— 这台程序永远跑在 Windows 上，
// 留着 darwin/linux 两张表只会让人以为换平台也能用（Linux/macOS 上现在一条都猜不到，
// 因为按 §5.4 的口径，非 Windows 根本没有支持的通道）。
func candidates(key string) []string {
	out := []string{}
	for _, raw := range windowsPaths[key] {
		out = append(out, expandWindows(raw))
	}
	return out
}

// expandWindows substitutes the %VAR% segments used in the path table.
func expandWindows(raw string) string {
	repl := map[string]string{
		"%ProgramFiles%":      os.Getenv("ProgramFiles"),
		"%ProgramFiles(x86)%": os.Getenv("ProgramFiles(x86)"),
		"%LOCALAPPDATA%":      os.Getenv("LOCALAPPDATA"),
		"%APPDATA%":           os.Getenv("APPDATA"),
	}
	out := raw
	for k, v := range repl {
		if v != "" {
			out = strings.ReplaceAll(out, k, v)
		}
	}
	// Collapse a path that still contains an unresolved variable to empty so
	// the caller skips it.
	if strings.Contains(out, "%") {
		return ""
	}
	return filepath.Clean(out)
}
