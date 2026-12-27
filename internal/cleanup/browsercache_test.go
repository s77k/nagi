package cleanup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
)

// 通道 Profile（data/browser-profile）里的白名单桶，每一项都放一个文件，尺寸好对账。
func cacheFixture() map[string]int {
	return map[string]int{
		"Default/Cache/Cache_Data/data_1":                          4000,
		"Default/Code Cache/js/index":                              2000,
		"Default/Service Worker/CacheStorage/entry":                3000,
		"optimization_guide_model_store/99/ABC/model.bin":          1500,
		"BrowserMetrics/Chrome-BrowserMetrics.pma":                 700,
		"GrShaderCache/data_1":                                     600,
		"GPUPersistentCache/C8XKVBNU67VHNRQJFJVOJVH7F4CU4IAK/mmap": 500,
	}
}

// webviewCacheFixture 是独立窗口的 WebView2 数据（data/webview/EBWebView）。
// 目录名照 11-03 在他机器上实际列出来的那一层写：GPUCache / DawnGraphiteCache /
// ShaderCache 只有 WebView2 有，Service Worker 与网页优化模型只在名单里给了通道。
func webviewCacheFixture() map[string]int {
	return map[string]int{
		"Default/Cache/Cache_Data/data_0":                    5000,
		"Default/Code Cache/js/index":                        1000,
		"Default/GPUCache/data_1":                            800,
		"Default/DawnGraphiteCache/graphite":                 300,
		"Default/DawnWebGPUCache/webgpu":                     200,
		"BrowserMetrics/WebView2-BrowserMetrics.pma":         400,
		"GrShaderCache/data_0":                               600,
		"ShaderCache/data_0":                                 100,
		"GPUPersistentCache/C8XKVBNU67VHNRQJFJVOJVH7F4/mmap": 900,
	}
}

// sessionFixture 是绝对不能碰的登录会话，外加几个"看着也像缓存"但不在名单里的目录。
func sessionFixture() map[string]int {
	return map[string]int{
		"Default/Cookies":                                       111,
		"Default/Network/Cookies":                               111,
		"Default/Network/TransportSecurity":                     111,
		"Default/Login Data":                                    111,
		"Default/Local Storage/leveldb/CURRENT":                 111,
		"Default/Session Storage/CURRENT":                       111,
		"Default/IndexedDB/https_x_0.indexeddb.leveldb/CURRENT": 111,
		"Default/Preferences":                                   111,
		"Default/Secure Preferences":                            111,
		"Default/Web Data":                                      111,
		// 名单外：既不该被统计，也不该被删。
		"Default/Shared Dictionary/cache/data_0": 800,
		"component_crx_cache/blob":               900,
		"segmentation_platform/ukm_db":           700,
	}
}

// webviewSessionFixture 同理：WebView2 里也有自己的登录态，另外三类是"想收都得
// 让他联网重下"的组件（DRM、崩溃转储、广告过滤器），11-03 定案先不收。
//
// 注意这里只列**名单桶外面**的东西：桶里的一切（Default/Cache 底下的任何文件）
// 按设计整目录回收，所以不能拿来当"必须存活"的断言。
func webviewSessionFixture() map[string]int {
	return map[string]int{
		"Default/Cookies":                        111,
		"Default/Network/Cookies":                111,
		"Default/Local Storage/leveldb/CURRENT":  111,
		"Default/Session Storage/CURRENT":        111,
		"Default/Preferences":                    111,
		"Default/Login Data":                     111,
		"WidevineCdm/_platform_specific/x.dll":   800,
		"Crashpad/settings.dat":                  700,
		"Subresource Filter/Unindexed Rules/lic": 600,
		"component_crx_cache/blob":               500,
	}
}

// sessionRels 返回通道 Profile 里必须存活的会话路径。
func sessionRels() []string {
	return []string{
		"Default/Cookies",
		"Default/Network/Cookies",
		"Default/Network/TransportSecurity",
		"Default/Login Data",
		"Default/Local Storage/leveldb/CURRENT",
		"Default/Session Storage/CURRENT",
		"Default/IndexedDB/https_x_0.indexeddb.leveldb/CURRENT",
		"Default/Preferences",
		"Default/Secure Preferences",
		"Default/Web Data",
	}
}

func webviewSessionRels() []string {
	return []string{
		"Default/Cookies",
		"Default/Network/Cookies",
		"Default/Local Storage/leveldb/CURRENT",
		"Default/Session Storage/CURRENT",
		"Default/Preferences",
		"Default/Login Data",
		"WidevineCdm/_platform_specific/x.dll",
		"Crashpad/settings.dat",
		"Subresource Filter/Unindexed Rules/lic",
		"component_crx_cache/blob",
	}
}

func outsideRels() []string {
	return []string{"Default/Shared Dictionary/cache/data_0", "component_crx_cache/blob", "segmentation_platform/ukm_db"}
}

// writeTree 在指定的 Profile 根下铺一批文件。
func writeTree(t *testing.T, base string, files map[string]int) {
	t.Helper()
	for rel, size := range files {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("建目录失败：%v", err)
		}
		write(t, p, size)
	}
}

func merge(a, b map[string]int) map[string]int {
	out := map[string]int{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// buildProfiles 把两处 Profile 都铺满：各自的缓存桶 + 各自的会话与名单外文件。
// 只测一处的话，"漏掉 134 MB"和"把窗口里的登录态删了"这两类错都测不出来。
func buildProfiles(t *testing.T) {
	t.Helper()
	tempRoot(t)
	writeTree(t, config.ProfileDir(), merge(cacheFixture(), sessionFixture()))
	writeTree(t, config.WebviewProfileDir(), merge(webviewCacheFixture(), webviewSessionFixture()))
}

func cacheBytes() int64 {
	var total int64
	for _, size := range cacheFixture() {
		total += int64(size)
	}
	return total
}

func webviewCacheBytes() int64 {
	var total int64
	for _, size := range webviewCacheFixture() {
		total += int64(size)
	}
	return total
}

func profilePath(rel string) string {
	return filepath.Join(config.ProfileDir(), filepath.FromSlash(rel))
}

func webviewPath(rel string) string {
	return filepath.Join(config.WebviewProfileDir(), filepath.FromSlash(rel))
}

func whitelisted(base, rel string) bool {
	for _, e := range browserCacheWhitelist {
		if e.base == base && e.rel == rel {
			return true
		}
	}
	return false
}

// 同一份 rel 在两个 base 下是两码事：名单里 "Default/Cache" 出现两次，
// 一次归通道、一次归窗口，扫描出来的必须是两行、各算各的体积。
func TestScanBrowserCacheCountsBothProfiles(t *testing.T) {
	buildProfiles(t)

	rep := ScanBrowserCache()

	if want := cacheBytes() + webviewCacheBytes(); rep.TotalBytes != want {
		t.Fatalf("可回收统计不对：得 %d 要 %d", rep.TotalBytes, want)
	}
	if want := len(cacheFixture()) + len(webviewCacheFixture()); rep.TotalFiles != want {
		t.Fatalf("文件数不对：得 %d 要 %d", rep.TotalFiles, want)
	}
	if !rep.Exists {
		t.Fatal("两处 Profile 都已建好，应报 exists")
	}

	banned := map[string][]string{
		baseProfile: append(sessionRels(), outsideRels()...),
		baseWebview: webviewSessionRels(),
	}
	var fromChannel, fromWindow int
	seen := map[string]bool{}
	for _, it := range rep.Items {
		base := baseProfile
		if strings.HasPrefix(it.Label, "窗口") {
			base = baseWebview
		}
		if !whitelisted(base, it.Rel) {
			t.Fatalf("明细里出现白名单外的项：%q / %q", base, it.Rel)
		}
		if !it.Present {
			t.Fatalf("已存在的项被报成缺失：%q", it.Rel)
		}
		if it.Label == "" {
			t.Fatalf("明细缺中文名：%q", it.Rel)
		}
		key := base + "\x00" + it.Rel
		if seen[key] {
			t.Fatalf("同一个 Profile 的同一档报了两次：%q", key)
		}
		seen[key] = true
		for _, rel := range banned[base] {
			if it.Rel == rel || strings.HasPrefix(rel, it.Rel+"/") {
				t.Fatalf("会话/名单外数据被当成缓存：%q → %q", base, rel)
			}
		}
		if base == baseProfile {
			fromChannel++
		} else {
			fromWindow++
		}
	}
	if fromChannel != len(cacheFixture()) || fromWindow != len(webviewCacheFixture()) {
		t.Fatalf("两处各应有 %d / %d 项，实际 %d / %d",
			len(cacheFixture()), len(webviewCacheFixture()), fromChannel, fromWindow)
	}
	// 明细按体量降序，UI 直接把最大项摆在第一行。
	for i := 1; i < len(rep.Items); i++ {
		if rep.Items[i-1].Size < rep.Items[i].Size {
			t.Fatalf("明细没按大小排序：%+v", rep.Items)
		}
	}
}

func TestScanBrowserCacheOnMissingProfile(t *testing.T) {
	tempRoot(t)
	// EnsureDirs 只建了空 Profile，从没跑过浏览器：应该什么都扫不到。
	rep := ScanBrowserCache()
	if rep.TotalBytes != 0 || rep.TotalFiles != 0 {
		t.Fatalf("空 Profile 不该扫到东西：%+v", rep)
	}
	for _, it := range rep.Items {
		if it.Present {
			t.Fatalf("没有文件的项不应 present：%+v", it)
		}
	}
	// 连目录都没有时也不许报错，只报 exists=false。
	if err := os.RemoveAll(config.ProfileDir()); err != nil {
		t.Fatalf("删空 Profile 失败：%v", err)
	}
	if err := os.RemoveAll(config.WebviewProfileDir()); err != nil {
		t.Fatalf("删空 WebView2 数据失败：%v", err)
	}
	if rep := ScanBrowserCache(); rep.Exists {
		t.Fatal("两处 Profile 目录都不存在时应报 exists=false")
	}
}

// 只收通道的那几档绝不能顺手也去窗口里找 —— 两边的目录层级不是一回事。
func TestScanBrowserCacheKeepsPerProfileWhitelist(t *testing.T) {
	buildProfiles(t)
	rep := ScanBrowserCache()
	for _, it := range rep.Items {
		switch {
		case strings.HasPrefix(it.Label, "通道"):
			if _, err := os.Stat(profilePath(it.Rel)); err != nil {
				t.Fatalf("通道项 %q 其实不在通道 Profile 里", it.Rel)
			}
		case strings.HasPrefix(it.Label, "窗口"):
			if _, err := os.Stat(webviewPath(it.Rel)); err != nil {
				t.Fatalf("窗口项 %q 其实不在 EBWebView 里", it.Rel)
			}
		default:
			t.Fatalf("项名没写清是哪一处：%q", it.Label)
		}
	}
	// Service Worker 只给了通道：窗口那边同名目录存在时也不该收。
	for _, rel := range []string{"Default/Service Worker/CacheStorage/entry", "optimization_guide_model_store/99/ABC/model.bin"} {
		p := webviewPath(rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, p, 1234)
	}
	before := ScanBrowserCache().TotalBytes
	freed, removed, _, _ := CleanCaches()
	if _, err := os.Stat(webviewPath("Default/Service Worker/CacheStorage/entry")); err != nil {
		t.Fatalf("窗口里的 Service Worker 被删了（名单只给了通道）：%v", err)
	}
	if got := ScanBrowserCache().TotalBytes; got != before-freed {
		t.Fatalf("回收对不上账：before %d freed %d 剩 %d", before, freed, got)
	}
	if removed == 0 {
		t.Fatal("没删任何文件却跑完了回收")
	}
}

func TestResolveCachePathRefusesEverythingElse(t *testing.T) {
	root := tempRoot(t)
	type case_ struct {
		name string
		e    browserCacheEntry
		ok   bool
	}
	var cases []case_
	add := func(base, rel string, ok bool) {
		tag := map[string]string{baseProfile: "通道", baseWebview: "窗口", "other": "未知"}[base]
		name := tag
		if rel != "" {
			name += "/" + rel
		}
		cases = append(cases, case_{name: name, e: browserCacheEntry{base: base, rel: rel}, ok: ok})
	}

	// 通道 Profile：名单里的两项 + 一堆必须拒绝的写法。
	add(baseProfile, "Default/Cache", true)
	add(baseProfile, "GPUPersistentCache", true)
	add(baseProfile, "../cookies/browser.json", false)
	add(baseProfile, "Default/Cache/../../Cookies", false)
	add(baseProfile, "..", false)
	add(baseProfile, filepath.Join(root, "data", "cookies"), false)
	add(baseProfile, "/etc/passwd", false)
	add(baseProfile, "C:/Windows/win.ini", false)
	add(baseProfile, `\\host\share\x`, false)
	add(baseProfile, "Default/Network", false)
	add(baseProfile, "Default/Cookies", false)
	add(baseProfile, "Default/Login Data", false)
	add(baseProfile, "Default/Local Storage", false)
	add(baseProfile, "Default", false)
	add(baseProfile, ".", false)
	add(baseProfile, "", false)
	add(baseProfile, "default/cache", false)

	// 窗口 Profile 走同一套闸门：会话目录换到 EBWebView 底下照样得拒绝。
	// "Service Worker" 那档只给了通道，在窗口里也必须算名单外。
	add(baseWebview, "Default/Cache", true)
	add(baseWebview, "Default/GPUCache", true)
	add(baseWebview, "Default/Service Worker", false)
	add(baseWebview, "optimization_guide_model_store", false)
	add(baseWebview, "Default/Network", false)
	add(baseWebview, "Default/Cookies", false)
	add(baseWebview, "Default/Local Storage", false)
	add(baseWebview, "WidevineCdm", false)
	add(baseWebview, "Crashpad", false)
	add(baseWebview, "Subresource Filter", false)
	add(baseWebview, "component_crx_cache", false)
	add(baseWebview, "../webview", false)
	add(baseWebview, "Default", false)

	// 未知的 base 一律不认：省得以后新增一处 Profile 时忘了加进 cacheBaseDir。
	add("other", "Default/Cache", false)

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := resolveCachePath(c.e)
			if ok != c.ok {
				t.Fatalf("resolveCachePath(%+v) 得 ok=%v，要 ok=%v", c.e, ok, c.ok)
			}
			if !ok {
				return
			}
			base := cacheBaseDir(c.e.base)
			if !Allowed(got, []string{base}) {
				t.Fatalf("解析出的路径落在该 Profile 外：%q", got)
			}
			if c.e.base == baseWebview && !strings.Contains(got, "EBWebView") {
				t.Fatalf("窗口项没落在 EBWebView 里：%q", got)
			}
			seg := strings.Split(c.e.rel, "/")
			if filepath.Base(got) != seg[len(seg)-1] {
				t.Fatalf("解析出的路径和名单项不符：%q", got)
			}
		})
	}
}

func TestCleanBrowserCacheKeepsSessionFiles(t *testing.T) {
	buildProfiles(t)
	cookiesDir := config.CookiesDir()
	if err := os.MkdirAll(cookiesDir, 0o755); err != nil {
		t.Fatalf("建 cookies 目录失败：%v", err)
	}
	write(t, filepath.Join(cookiesDir, "www.youtube.com_cookies.json"), 300)
	// 用户数据目录本身也不许动：回收只进 Profile 里面。
	media := filepath.Join(config.Root, "media", "图", "a.jpg")
	if err := os.MkdirAll(filepath.Dir(media), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, media, 2000)

	res := CleanBrowserCache()

	if want := cacheBytes() + webviewCacheBytes(); res.Freed != want {
		t.Fatalf("实际释放统计不对：得 %d 要 %d", res.Freed, want)
	}
	if res.Skipped != 0 || len(res.Notes) != 0 {
		t.Fatalf("没人占用时不该有跳过：%+v", res)
	}
	if res.After.TotalBytes != 0 {
		t.Fatalf("清完应无余量：%+v", res.After)
	}
	for _, rel := range append(sessionRels(), outsideRels()...) {
		if _, err := os.Stat(profilePath(rel)); err != nil {
			t.Fatalf("通道里不该被删的东西消失了：%q", rel)
		}
	}
	for _, rel := range webviewSessionRels() {
		if _, err := os.Stat(webviewPath(rel)); err != nil {
			t.Fatalf("窗口里不该被删的东西消失了：%q", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(cookiesDir, "www.youtube.com_cookies.json")); err != nil {
		t.Fatal("data/cookies 里导出的 cookie 被删了")
	}
	if _, err := os.Stat(media); err != nil {
		t.Fatal("media 里的素材被删了")
	}
	// Default 是会话的容器，只能删掉它下面的缓存桶，桶本身归浏览器重建。
	for _, p := range []string{config.ProfileDir(), config.WebviewProfileDir()} {
		if _, err := os.Stat(filepath.Join(p, "Default")); err != nil {
			t.Fatalf("%s 下的 Default 目录本身不该消失", p)
		}
	}
	if _, err := os.Stat(profilePath("Default/Cache")); !os.IsNotExist(err) {
		t.Fatal("通道的 HTTP 缓存桶没删干净")
	}
	if _, err := os.Stat(webviewPath("Default/Cache")); !os.IsNotExist(err) {
		t.Fatal("窗口的 HTTP 缓存桶没删干净 —— 那 134 MB 就是它")
	}
}

func TestCleanBrowserCacheSkipsLockedFileAndContinues(t *testing.T) {
	buildProfiles(t)
	locked := profilePath("Default/Cache/Cache_Data/data_1")
	held := tryLockFile(t, locked)

	res := CleanBrowserCache()

	_, statErr := os.Stat(locked)
	stillThere := !os.IsNotExist(statErr)
	if held && !stillThere {
		t.Fatal("明明被占用却删掉了，skipped 就永远不会出现在结果里")
	}
	if !held {
		t.Logf("该平台锁不住文件，降级为只断言其余照删")
	}
	if res.Freed == 0 {
		t.Fatal("一个文件被占用不该拖垮整轮回收")
	}
	if stillThere {
		if res.Skipped == 0 {
			t.Fatalf("被占用的文件要计入 skipped：%+v", res)
		}
		if len(res.Notes) == 0 {
			t.Fatal("结果里必须说明跳过了什么")
		}
		// 账要能对上：删掉的 + 剩下的 = 清理前扫到的。
		if res.Before.TotalBytes != res.Freed+res.After.TotalBytes {
			t.Fatalf("回收量对不上账：before %d freed %d after %d", res.Before.TotalBytes, res.Freed, res.After.TotalBytes)
		}
	}
	// 同桶的兄弟、另一处的同名桶都照删：通道被占用不能把窗口那 134 MB 也带停。
	for _, pair := range [][2]string{
		{baseProfile, "Default/Code Cache/js/index"},
		{baseProfile, "GrShaderCache/data_1"},
		{baseProfile, "BrowserMetrics/Chrome-BrowserMetrics.pma"},
		{baseWebview, "Default/Cache/Cache_Data/data_0"},
		{baseWebview, "Default/GPUCache/data_1"},
		{baseWebview, "GPUPersistentCache/C8XKVBNU67VHNRQJFJVOJVH7F4/mmap"},
	} {
		var p string
		if pair[0] == baseWebview {
			p = webviewPath(pair[1])
		} else {
			p = profilePath(pair[1])
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("其余桶没删：%q", p)
		}
	}
	for _, rel := range sessionRels() {
		if _, err := os.Stat(profilePath(rel)); err != nil {
			t.Fatalf("有文件被占用时会话文件反被删了：%q", rel)
		}
	}
}

func TestCleanBrowserCacheOnMissingProfileIsQuiet(t *testing.T) {
	tempRoot(t)
	res := CleanBrowserCache()
	if res.Freed != 0 || res.Removed != 0 || res.Skipped != 0 || len(res.Notes) != 0 {
		t.Fatalf("Profile 还没长出来时不该有任何动作：%+v", res)
	}
}

// 白名单一次写错就是删会话，这几条断言是给改名单的人兜底的。
func TestBrowserCacheWhitelistStaysClearOfSessions(t *testing.T) {
	banned := map[string][]string{
		baseProfile: append(sessionRels(), outsideRels()...),
		baseWebview: webviewSessionRels(),
	}
	for _, e := range browserCacheWhitelist {
		if e.label == "" {
			t.Fatalf("白名单项 %q 缺中文名", e.rel)
		}
		if e.base != baseProfile && e.base != baseWebview {
			t.Fatalf("白名单项 %q 的 base %q 不认识", e.rel, e.base)
		}
		if !strings.HasPrefix(e.label, map[string]string{baseProfile: "通道", baseWebview: "窗口"}[e.base]) {
			t.Fatalf("白名单项 %q 的标签没写明是哪一处 Profile：%q", e.rel, e.label)
		}
		for _, seg := range strings.Split(e.rel, "/") {
			if browserSessionNames[seg] {
				t.Fatalf("白名单项 %q 撞上会话目录名 %q", e.rel, seg)
			}
		}
		for _, rel := range banned[e.base] {
			if rel == e.rel || strings.HasPrefix(rel, e.rel+"/") {
				t.Fatalf("白名单项 %q 覆盖了 %q 里不该碰的 %q", e.rel, e.base, rel)
			}
		}
	}
}

// 两处 Profile 各有一批"必须存在才收得到"的目录名，这里把口径钉住：
// config 里的路径改了（比如 EBWebView 那层没了），测试要立刻变红。
func TestCacheBasesMatchConfigPaths(t *testing.T) {
	tempRoot(t)
	if got, want := cacheBaseDir(baseProfile), config.ProfileDir(); got != want {
		t.Fatalf("通道 base 不对：%q != %q", got, want)
	}
	if got, want := cacheBaseDir(baseWebview), config.WebviewProfileDir(); got != want {
		t.Fatalf("窗口 base 不对：%q != %q", got, want)
	}
	if !strings.HasSuffix(cacheBaseDir(baseWebview), "EBWebView") {
		t.Fatalf("窗口 base 少了 EBWebView 这一层：%q", cacheBaseDir(baseWebview))
	}
	// 两个 base 不许指向同一个目录，否则"通道 · HTTP 缓存"和"窗口 · HTTP 缓存"会互删。
	if config.SamePath(cacheBaseDir(baseProfile), cacheBaseDir(baseWebview)) {
		t.Fatal("两处 Profile 指向了同一个目录")
	}
}
