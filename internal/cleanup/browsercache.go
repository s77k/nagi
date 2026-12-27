// 浏览器通道的缓存回收。11-03 起盖住**两处** Profile：
//
//	data/browser-profile   直播解析（cdp.Resolve）与「去登录」窗口共用的自动化 Profile（实测 855 MB）
//	data/webview/EBWebView 独立窗口自己的 WebView2 用户数据（实测 134 MB）
//
// 两边都是"跑久了就涨"的可再生缓存为主，但**都混着不能丢的东西**：通道 Profile 里
// 有他在「去登录」窗口里登录过的站点，WebView2 里有窗口自己的站点存储。所以这里
// 坚持白名单而不是黑名单：Chromium 每次改版都会往 Profile 里添新目录，黑名单永远
// 追不上，而一次误判就是会话全丢。名单里只列实测过、删掉浏览器会自己重建的目录；
// 将来要多加一档必须显式写一行，不接受任何外部传进来的路径。
package cleanup

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"nagi/internal/config"
)

// 一项属于哪一个 Profile。
const (
	baseProfile = "profile"
	baseWebview = "webview"
)

// browserCacheEntry 是白名单里的一项。rel 用 / 书写，落地时转成本机分隔符；
// label 直接给界面显示，所以把"通道/窗口"写在前头，前端一行都不用改。
type browserCacheEntry struct {
	base  string
	rel   string
	label string
}

var browserCacheWhitelist = []browserCacheEntry{
	{baseProfile, "Default/Cache", "通道 · HTTP 缓存"},
	{baseProfile, "Default/Code Cache", "通道 · 代码缓存"},
	{baseProfile, "Default/Service Worker", "通道 · Service Worker 缓存"},
	{baseProfile, "optimization_guide_model_store", "通道 · 网页优化模型"},
	{baseProfile, "BrowserMetrics", "通道 · 运行指标"},
	{baseProfile, "GrShaderCache", "通道 · 图形着色器缓存"},
	{baseProfile, "GPUPersistentCache", "通道 · GPU 持久缓存"},
	// 下面这些目录名是 11-03 在他机器上实际列出来的 EBWebView 层级，逐个核过：
	// WidevineCdm（DRM 组件）、Crashpad（退出时还被进程握着）、Subresource Filter
	// 与 component_crx_cache 都要联网重下 —— 先不收，宁可少回收也别让他等一次重下。
	{baseWebview, "Default/Cache", "窗口 · HTTP 缓存"},
	{baseWebview, "Default/Code Cache", "窗口 · 代码缓存"},
	{baseWebview, "Default/GPUCache", "窗口 · GPU 缓存"},
	{baseWebview, "Default/DawnGraphiteCache", "窗口 · Dawn 图形缓存"},
	{baseWebview, "Default/DawnWebGPUCache", "窗口 · Dawn WebGPU 缓存"},
	{baseWebview, "BrowserMetrics", "窗口 · 运行指标"},
	{baseWebview, "GrShaderCache", "窗口 · 图形着色器缓存"},
	{baseWebview, "ShaderCache", "窗口 · 着色器缓存"},
	{baseWebview, "GPUPersistentCache", "窗口 · GPU 持久缓存"},
}

// cacheBaseDir 把 base 换成它的绝对路径。认不出来的 base 返回空串，
// resolveCachePath 会因此拒绝这一项 —— 宁可少收一档，也别把不认识的路径
// 悄悄当成通道 Profile 来删。
func cacheBaseDir(base string) string {
	switch base {
	case baseWebview:
		return config.WebviewProfileDir()
	case baseProfile:
		return config.ProfileDir()
	}
	return ""
}

// browserSessionNames 是第二道闸门：就算白名单被谁改错了，路径里只要出现会话
// 目录/文件的名字就直接拒绝。Default/Network 看着像网络缓存，其实 Cookies、
// TransportSecurity 都在里面，删它等于登出。
var browserSessionNames = map[string]bool{
	"Cookies":                true,
	"Network":                true,
	"Login Data":             true,
	"Login Data For Account": true,
	"Local Storage":          true,
	"Session Storage":        true,
	"IndexedDB":              true,
	"Preferences":            true,
	"Secure Preferences":     true,
	"Web Data":               true,
	"WebStorage":             true,
	"History":                true,
	"cookies":                true,
}

// BrowserCacheItem 是明细里的一档。
type BrowserCacheItem struct {
	Label   string `json:"label"`
	Rel     string `json:"rel"`
	Size    int64  `json:"size"`
	Files   int    `json:"files"`
	Present bool   `json:"present"`
}

// BrowserCacheReport 是一次扫描的结果。两处 Profile 合成一张明细（项名已经带
// 「通道/窗口」前缀），所以这里不再单独报某一个 Profile 的路径 —— 只报一个的话，
// 界面会显得只收了一处。
type BrowserCacheReport struct {
	Exists     bool               `json:"exists"`
	Items      []BrowserCacheItem `json:"items"`
	TotalBytes int64              `json:"total_bytes"`
	TotalFiles int                `json:"total_files"`
}

// BrowserCacheResult 是一次清理的结果。
type BrowserCacheResult struct {
	Freed   int64              `json:"freed"`
	Removed int                `json:"removed"`
	Skipped int                `json:"skipped"`
	Notes   []string           `json:"notes"`
	Before  BrowserCacheReport `json:"before"`
	After   BrowserCacheReport `json:"after"`
}

// resolveCachePath 把白名单项解析成绝对路径。rel 只来自本包的常量，这层校验是
// 给以后（或误用）兜底的：不在名单里、含 ".."、绝对路径、Profile 之外一律拒绝。
//
// 命中判断比的是 base+rel 这一对，不是整条结构体：label 只是给人看的，改一个字
// 不该让那一项突然"不在名单里"从而悄悄停止回收。
func resolveCachePath(e browserCacheEntry) (string, bool) {
	base := cacheBaseDir(e.base)
	rel := e.rel
	if base == "" || rel == "" {
		return "", false
	}
	hit := false
	for _, w := range browserCacheWhitelist {
		if w.base == e.base && w.rel == e.rel {
			hit = true
			break
		}
	}
	if !hit {
		return "", false
	}
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "\\") {
		return "", false
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == ".." || browserSessionNames[seg] {
			return "", false
		}
	}
	abs, err := filepath.Abs(filepath.Join(base, filepath.FromSlash(rel)))
	if err != nil {
		return "", false
	}
	if !Allowed(abs, []string{base}) {
		return "", false
	}
	return abs, true
}

// ScanBrowserCache 只读：按白名单统计两处 Profile 还能回收多少，明细按体量从大到小排。
// 路径全部由 config.Root 派生，接口不收外部路径，也就没有路径穿越的入口。
func ScanBrowserCache() BrowserCacheReport {
	rep := BrowserCacheReport{Items: []BrowserCacheItem{}}
	for _, e := range browserCacheWhitelist {
		rep.Exists = rep.Exists || isDir(cacheBaseDir(e.base))
		p, ok := resolveCachePath(e)
		if !ok {
			continue
		}
		it := BrowserCacheItem{Label: e.label, Rel: e.rel}
		st, err := os.Stat(p)
		switch {
		case err != nil:
			// 没长出来就是没得清，不算异常：全新的 Profile 本来就没几 MB。
		case st.IsDir():
			it.Present = true
			it.Size, it.Files = countTree(p)
		default:
			it.Present = true
			it.Size = st.Size()
			it.Files = 1
		}
		rep.Exists = rep.Exists || it.Present
		rep.TotalBytes += it.Size
		rep.TotalFiles += it.Files
		rep.Items = append(rep.Items, it)
	}
	sort.Slice(rep.Items, func(i, j int) bool { return rep.Items[i].Size > rep.Items[j].Size })
	return rep
}

// CleanCaches 按白名单逐项删，返回释放的字节数与删掉/跳过的项数。
//
// 这是**唯一**的删除实现：手动那颗按钮和退出前的自动回收都走它。
// 不追求"全删干净"：Profile 很可能正被浏览器握着（通道窗口是常驻的，WebView2
// 也才刚关），单个文件删不掉就跳过并记一笔，其余照删。报错中断会让人以为功能坏了，
// 而实际上绝大部分缓存已经回收了。
func CleanCaches() (freed int64, removed, skipped int, notes []string) {
	notes = []string{}
	for _, e := range browserCacheWhitelist {
		p, ok := resolveCachePath(e)
		if !ok {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if st.IsDir() {
			f, r, s, why := removeTreeRelaxed(p)
			freed += f
			removed += r
			skipped += s
			if s > 0 && why != "" {
				notes = append(notes, e.label+"："+why)
			}
			continue
		}
		if rmErr := os.Remove(p); rmErr != nil {
			skipped++
			notes = append(notes, e.label+"："+filepath.Base(p)+" 正被占用")
			continue
		}
		removed++
		freed += st.Size()
	}
	return freed, removed, skipped, notes
}

// CleanBrowserCache 是手动那条：包一层前后对比，界面要显示"还剩多少"。
func CleanBrowserCache() BrowserCacheResult {
	res := BrowserCacheResult{Notes: []string{}, Before: ScanBrowserCache()}
	freed, removed, skipped, notes := CleanCaches()
	res.Freed, res.Removed, res.Skipped, res.Notes = freed, removed, skipped, notes
	res.After = ScanBrowserCache()
	return res
}

// removeTreeRelaxed 逐文件删一个目录树。
//
// 不用 os.RemoveAll：Chrome 正在写这个目录时 RemoveAll 会在第一个被锁的文件上
// 直接返回，前面删掉的和后面没删的都糊在一起，用户只能看到"清理失败"。一个个
// unlink 才能让被占的那一个跳过，其余照常回收。
func removeTreeRelaxed(dir string) (freed int64, removed int, skipped int, why string) {
	dirs := []string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			skipped++
			if why == "" {
				why = filepath.Base(p) + " 读不到，已跳过"
			}
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// 缓存目录里不该有链接；有就不碰，免得删到 Profile 外面的东西。
			return nil
		}
		var size int64
		if info, ierr := d.Info(); ierr == nil {
			size = info.Size()
		}
		if rmErr := os.Remove(p); rmErr != nil {
			skipped++
			if why == "" {
				why = filepath.Base(p) + " 正被浏览器占用"
			}
			return nil
		}
		freed += size
		removed++
		return nil
	})
	if err != nil && why == "" {
		why = err.Error()
	}
	// 目录自底向上收掉：子路径一定是"父路径 + 分隔符 + 名字"，所以按字典序倒着
	// 排就能保证先删子里面。里面有文件没删干净时这一步必然失败，那是预期结果，
	// 不重复记账（文件那一轮已经记过 skipped 了）。
	sort.Slice(dirs, func(i, j int) bool { return dirs[i] > dirs[j] })
	for _, d := range dirs {
		_ = os.Remove(d)
	}
	return freed, removed, skipped, why
}

// countTree 只统计文件字节，和删除时累加的是同一套数字，两边才能对得上。
func countTree(dir string) (int64, int) {
	var total int64
	var files int
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		total += info.Size()
		files++
		return nil
	})
	return total, files
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}
