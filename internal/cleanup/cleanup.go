// Package cleanup finds and deletes the leftovers a cancelled, failed or
// crashed download leaves behind: unfinished .part files, per-format
// fragments, the internal scratch directory and the thumbnail cache.
//
// Only patterns yt-dlp itself produces are matched, and every delete target
// must sit inside a root the caller hands in — so a stray path can never reach
// outside the project folder.
package cleanup

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"nagi/internal/naming"

	"nagi/internal/config"
)

// Kind labels the three buckets the UI lists separately.
const (
	KindFragment = "fragment"
	KindScratch  = "scratch"
	KindThumb    = "thumbnail"
)

// Item is one deletable leftover.
type Item struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Kind    string `json:"kind"`
	ModTime string `json:"mod_time"`
}

// fragPatterns matches exactly what yt-dlp writes before a file is finalised:
//   - <name>.part            the file while it is still downloading
//   - <name>.part-Frag3      DASH/HLS fragment part
//   - <name>.ytdl            pre-merge temp container
//   - <name>.f137.mp4        one format of a multi-format download
var fragPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\.part$`),
	regexp.MustCompile(`(?i)\.part-frag\d+$`),
	regexp.MustCompile(`(?i)\.ytdl$`),
	regexp.MustCompile(`(?i)\.f\d+(-part\d+)?(\.[a-z0-9]+)?$`),
}

func isFragment(name string) bool {
	low := strings.ToLower(name)
	for _, re := range fragPatterns {
		if re.MatchString(low) {
			return true
		}
	}
	return false
}

// Report is the outcome of a scan: everything found, bucketed and totalled.
type Report struct {
	Items      []Item `json:"items"`
	Total      int    `json:"total"`
	TotalBytes int64  `json:"total_bytes"`
}

// Scan walks the output directory (one level), the internal scratch dir and the
// thumbnail cache. Running downloads are never considered: the caller cancels
// them first so their .part files are no longer being written.
func Scan(outDir string) Report {
	rep := Report{Items: []Item{}}
	rep.Items = append(rep.Items, scanFrags(outDir)...)
	rep.Items = append(rep.Items, scanTree(config.TmpDir(), KindScratch)...)
	rep.Items = append(rep.Items, scanFlat(config.ThumbDir())...)
	sort.Slice(rep.Items, func(i, j int) bool { return rep.Items[i].Path < rep.Items[j].Path })
	rep.Total = len(rep.Items)
	for _, it := range rep.Items {
		rep.TotalBytes += it.Size
	}
	return rep
}

// scanFlat lists one directory without descending: downloads land flat unless
// the user wrote a subdirectory into the name template.
func scanFlat(dir string) []Item {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := []Item{}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		out = append(out, Item{
			Path:    filepath.Join(dir, ent.Name()),
			Name:    ent.Name(),
			Size:    info.Size(),
			Kind:    KindThumb,
			ModTime: info.ModTime().Format("2006-01-02 15:04:05"),
		})
	}
	return out
}

// scanTree reports a scratch directory as a single deletable entry instead of
// every file inside it.
// scanFrags 递归找残留片段（.part / .ytdl / 分段临时件）。
//
// 为什么要递归：一条目一文件夹之后，半成品躺在 <分类>/<站点>/<标题> [id]/ 里面。
// 只扫输出根一层的话，清理界面会说"没有残留"，而盘上正压着几百 MB 没人认领 ——
// 这个误会比不清理更贵。条目目录本身永远不当作可清理项，里面装的是成品。
func scanFrags(dir string) []Item {
	out := []Item{}
	if dir == "" {
		return out
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !isFragment(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		out = append(out, Item{
			Path:    p,
			Name:    d.Name(),
			Size:    info.Size(),
			Kind:    KindFragment,
			ModTime: info.ModTime().Format("2006-01-02 15:04:05"),
		})
		return nil
	})
	return out
}

func scanTree(dir, kind string) []Item {
	if dir == "" {
		return nil
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return nil
	}
	return []Item{{
		Path:    dir,
		Name:    filepath.Base(dir),
		Size:    dirSize(dir),
		Kind:    kind,
		ModTime: st.ModTime().Format("2006-01-02 15:04:05"),
	}}
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// Remove deletes the listed paths. Directories go through RemoveAll; files are
// unlinked one by one so a locked file does not abort the whole sweep.
func Remove(paths []string, roots []string) (removed int, freed int64, errs []string) {
	for _, p := range paths {
		p = filepath.Clean(p)
		if !Allowed(p, roots) {
			errs = append(errs, "不在可清理范围内："+p)
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		// 受保护资产（data/tmp/updates、data/tmp/bgutil-pot）自身及其下**任意**
		// 子路径都拒绝，目录与文件一视同仁：只在目录分支拦，传精确文件路径
		// （如 data/tmp/updates/yt-dlp/yt-dlp.exe）就能绕过保护。
		if ProtectedScratchPath(p) {
			errs = append(errs, "受保护的临时资产，不清理："+p)
			continue
		}
		var rmErr error
		size := st.Size()
		if st.IsDir() {
			// 12-12 一手复测：Scan 把整个 data/tmp 报成一项，Remove 原先对它
			// 直接 RemoveAll，于是 bgutil PO 边车放在 data/tmp/bgutil-pot/ 下的
			// BotGuard 快照（约 8 MB）被连锅端；重铸要打 jnn/Create（实测约
			// 10 秒超时三次），救援轮从此必挂且界面看不出原因。改成逐子项删，
			// 跳过受保护目录；其它目录仍走原来的 RemoveAll。
			if strings.EqualFold(filepath.Clean(p), filepath.Clean(config.TmpDir())) {
				children, why := scratchChildren(p)
				if why != "" {
					errs = append(errs, why)
					continue
				}
				n, freedBytes, subErrs := Remove(children, roots)
				removed += n
				freed += freedBytes
				errs = append(errs, subErrs...)
				continue
			}
			// 目录项的 Size 只是元数据长度（Windows 上常为 0），直接累加会让
			// 「回收了多少」显示成 0；真实占用要在删之前按内容走一遍。
			size = dirSize(p)
			rmErr = os.RemoveAll(p)
		} else {
			rmErr = os.Remove(p)
		}
		if rmErr != nil {
			errs = append(errs, filepath.Base(p)+"："+rmErr.Error())
			continue
		}
		removed++
		freed += size
	}
	return removed, freed, errs
}

// PotSnapshotDir 是 bgutil PO 边车放 BotGuard / V8 快照的目录。
// ChildEnvFor 把 TMP/TEMP/TMPDIR 指到 data/tmp，边车就在那里建自己的子目录。
// 快照删掉要重铸，而重铸打的是 YouTube 的 jnn/Create（12-12 实测三次约 10
// 秒超时全失败，进而 "Cannot get BotGuard expiry info"），所以它是运行时资产，
// 不是可清理的缓存。
func PotSnapshotDir() string { return filepath.Join(config.TmpDir(), "bgutil-pot") }

// protectedScratchNames 是 data/tmp 下不许随整目录清理一起删的子目录名。
// 只列实测到、删了会直接让解析链路挂掉（或正在被写）的资产；保持白名单式的显式列举。
//
// `updates` 是升级暂存目录（data/tmp/updates/<组件>）：下载到一半被整目录清理删掉，
// 这次升级就白下一遍，而且是在用户明确点了「清理临时文件」之后悄悄失败。它由
// server 侧自己判断"谁在用"再清（见 updates.go 的 sweepStaleStages），清理扫描器
// 一律不碰。
var protectedScratchNames = map[string]bool{"bgutil-pot": true, "updates": true}

// InTmpDir 判 p 是否落在 data/tmp 子树内（含本身）。
func InTmpDir(p string) bool {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return false
	}
	root, err := filepath.Abs(filepath.Clean(config.TmpDir()))
	if err != nil {
		return false
	}
	return underRoot(abs, root)
}

// ProtectedScratchPath 判 p 是否落在受保护临时资产的任意层级下（含自身）。
// Cleanable 与 Remove 共用这道闸，避免传精确子路径绕开整目录清理的保护。
func ProtectedScratchPath(p string) bool {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return false
	}
	tmp, err := filepath.Abs(filepath.Clean(config.TmpDir()))
	if err != nil {
		return false
	}
	for name := range protectedScratchNames {
		if underRoot(abs, filepath.Join(tmp, name)) {
			return true
		}
	}
	return false
}

// scratchChildren 展开 data/tmp 的直接子项，跳过受保护目录。
func scratchChildren(dir string) ([]string, string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, "读不了临时目录：" + err.Error()
	}
	out := []string{}
	for _, ent := range entries {
		child := filepath.Join(dir, ent.Name())
		if ent.IsDir() && ProtectedScratchPath(child) {
			continue
		}
		out = append(out, child)
	}
	return out, ""
}

// Roots returns every directory a delete is allowed to touch, derived from the
// live settings so the gate follows a changed output directory.
func Roots(s config.Settings) []string {
	out := []string{}
	if dir, err := config.OutputDir(s); err == nil && dir != "" {
		out = append(out, dir)
	}
	out = append(out, config.DataDir(), config.TmpDir())
	return out
}

// underRoot 判 abs 是否落在 root 里（含 root 本身）。
//
// Windows 的路径不区分大小写：同一个目录一会儿写成 D:\Work\Nagi、一会儿写成
// D:\work\Nagi 是常态（搬家之前的出处记录里正是大写 W）。按字节比会把自己项目
// 里的目录判成"项目外"，用户点了「打开所在文件夹」只得到一句"只能打开项目内的
// 目录"（10-30 实测）。只在 Windows 上折叠大小写；末尾仍要求是分隔符，
// 免得 D:\work\NagiX 这种同前缀的邻居混进来。
func underRoot(abs, root string) bool {
	if len(abs) < len(root) {
		return false
	}
	head, tail := abs[:len(root)], abs[len(root):]
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(head, root) {
			return false
		}
	} else if head != root {
		return false
	}
	return tail == "" || tail[0] == os.PathSeparator
}

// Cleanable 判一条路径是不是「扫描器会列出的那种残留」。
//
// /api/cleanup/temp 收的 paths 是外部可控的，而 Allowed 只比前缀 —— Roots()
// 里含整个 DataDir，登录态 / 设置 / 台账 / 出处记录都在那个前缀底下，
// 一个 {"paths":["<root>/data"]} 就能把整个 data/ 连锅端（§7.9：会话
// 只有「清空登录态（全部）」能动）。所以接口层再加一道形状闸：只认 Scan
// 真会产出的三类东西。engine 的两处内部调用不经这里 —— 它们删的是自己
// 拼出来的碎片，不来自请求体。
func Cleanable(p string, s config.Settings) bool {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return false
	}
	inside := func(root string) bool {
		return root != "" && underRoot(abs, filepath.Clean(root))
	}
	// ① 内部 scratch：Scan 把整个 TmpDir 当成一项报出来（含目录本身）；
	// 受保护资产的任意子路径一律不认，防止精确路径绕过整目录清理时的保护。
	if inside(config.TmpDir()) && !ProtectedScratchPath(abs) {
		return true
	}
	// ② 缩略图缓存里的普通文件：scanFlat 不认后缀、不下钻，也不列目录本身。
	td := filepath.Clean(config.ThumbDir())
	if !strings.EqualFold(abs, td) && inside(td) {
		if st, e := os.Stat(abs); e == nil && !st.IsDir() {
			return true
		}
	}
	// ③ 输出目录树里的 yt-dlp 碎片文件。用 OutputPath（不建目录）而不是
	// OutputDir —— 只为了判一个能不能删，不该顺手把空目录造出来。
	out := filepath.Clean(config.OutputPath(s))
	if !inside(out) || !isFragment(filepath.Base(abs)) {
		return false
	}
	st, e := os.Stat(abs)
	return e == nil && !st.IsDir()
}

// Allowed is the safety gate: a delete target must sit inside one of the given
// roots. Anything else is refused even if a caller somehow produced the path.
func Allowed(p string, roots []string) bool {
	if p == "" || len(roots) == 0 {
		return false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	for _, r := range roots {
		if r == "" {
			continue
		}
		root := r
		if !filepath.IsAbs(root) {
			if a, err := filepath.Abs(root); err == nil {
				root = a
			}
		}
		root = filepath.Clean(root)
		if underRoot(abs, root) {
			return true
		}
	}
	return false
}

// TaskLeftovers returns the fragment paths belonging to one task. The "[<id>]"
// marker now lives in the item folder's name (一条目一文件夹), so the test runs
// against the whole path rather than the file name — both layouts match.
func TaskLeftovers(outDir, externalID string) []string {
	if outDir == "" || externalID == "" {
		return nil
	}
	marker := naming.Marker(externalID)
	out := []string{}
	for _, it := range scanFrags(outDir) {
		if strings.Contains(it.Path, marker) {
			out = append(out, it.Path)
		}
	}
	return out
}
