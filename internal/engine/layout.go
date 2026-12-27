package engine

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"nagi/internal/naming"
)

// 一条目一文件夹：<输出根>/<分类>/<站点>/<标题> [<id>]/<标题>[-pN].<ext>
//
// 为什么 [id] 放在目录名而不是文件名上：盘上有 6 处逻辑靠 "[id]" 这个标记认
// 半成品、碎片和出处（partialFiles / taskTokens / TaskLeftovers / finalizeName
// 等），把它从文件名上摘掉等于把那套识别全部弄瞎；而放进目录名，既保住了标记，
// 又能让文件叫 标题-p1.mp4 这种看得懂的样子。匹配一律按**整条路径**做子串判断，
// 所以目录里带、文件名里带，两种都认。
//
// 分类只有三种，在入队时就定死：图片通道 → 图；点播（含浏览器通道抓回来的
// 单条视频）→ 纯视频；直播 → 直播录制。电台类成品也进 直播录制 —— 分的是
// **来源**，不是"有没有画面"。
const (
	DirImages = "图"
	DirVideo  = "纯视频"
	DirLive   = "直播录制"

	// partToken 是分片号前面那截字面量。外部媒体服务器（Jellyfin/Kodi）认的是
	// cd/part/pt/disc，裸 p 不认 —— 按他指定的字面 -p1 走，别再改第二次。
	partToken = "-p"

	itemTitleBytes = 64 // 条目目录名里的标题预算，比叶子名短一点，整条路径才不会顶到 260
)

// itemDir 返回相对输出根的条目目录，例如 直播录制/niconico/西尾夕香… [lv351628819]。
//
// 没有 external id 的任务（批量直入队、取流任务）不带尾巴 —— 注意不能拿
// "SafeComponent 的结果非空"当判据：它对空串回 "untitled"，那样每个无 id 的条目
// 都会长出一个 [untitled] 目录后缀。
func itemDir(category, site, title, extID string) string {
	site = naming.SafeComponent(site, "site", 32)
	stem := naming.SafeComponent(title, extID, itemTitleBytes)
	if id := naming.SafeComponent(extID, "", 48); extID != "" && id != "untitled" {
		stem = stem + " " + naming.Marker(id)
	}
	return filepath.Join(category, site, stem)
}

// categoryOf 按来源分类。live 由 Meta.Live 决定（它已经在 preview 的 is_live
// 和 URL 形态两条路上校准过）。
func categoryOf(live bool) string {
	if live {
		return DirLive
	}
	return DirVideo
}

// insertPart 把片号插在扩展名之前：`%(title).80s.%(ext)s` + `-p2` →
// `%(title).80s-p2.%(ext)s`。找不到 .%(ext)s 就接在末尾并补上扩展名 —— 用户的
// 模板可能压根没写扩展名，那种情况也不能让片号跑到扩展名后面去。
func insertPart(tpl, tok string) string {
	if i := strings.LastIndex(tpl, ".%(ext)s"); i >= 0 {
		return tpl[:i] + tok + tpl[i:]
	}
	if strings.HasSuffix(tpl, "%(ext)s") {
		return strings.TrimSuffix(tpl, "%(ext)s") + tok + ".%(ext)s"
	}
	return tpl + tok + ".%(ext)s"
}

// liveDisplayName 是直播成品的显示名：**主播名字-直播间标题**（用户 10-30 定的）。
// 非直播原样返回标题；取不到主播名（空、或 yt-dlp 的占位 `—`）时也不加那颗光秃秃
// 的连字符。条目目录名不受影响，仍是「标题 [id]」—— 素材库分组与 `[id]` 认全场都靠它。
func liveDisplayName(live bool, creator, title string) string {
	if !live {
		return title
	}
	return naming.LiveTitle(creator, title)
}

// nextPart 枚举条目目录里已有的成品，返回下一个片号。
//
// 只在直播上调用，所以扫一层就够（分片全都平铺在同一个条目目录里）。只看成品
// 后缀，不看 .part —— 否则正在录的这一路会把自己的半成品数进去，下一次续录
// 就莫名跳到 p3。用 ReadDir+子串判断而不是 filepath.Glob：方括号在 Windows 的
// filepath.Match 里是字符集且**禁用反斜杠转义**，转义也匹配不到（缺陷#9/#78）。
func nextPart(itemAbsDir string) int {
	entries, err := os.ReadDir(itemAbsDir)
	if err != nil {
		return 1
	}
	top := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !mediaExt[strings.ToLower(filepath.Ext(name))] {
			continue
		}
		i := strings.LastIndex(name, partToken)
		if i < 0 {
			continue
		}
		digits := name[i+len(partToken):]
		if dot := strings.IndexAny(digits, "."); dot >= 0 {
			digits = digits[:dot]
		}
		if n, err := strconv.Atoi(digits); err == nil && n > top {
			top = n
		}
	}
	return top + 1
}

// partTailRe 认出成品名尾的片号：`标题-p2` → 2。
var partTailRe = regexp.MustCompile(`-p(\d+)$`)

// partOf 从一个**已确定**的文件主干里读片号，读不到返回 0。
func partOf(stem string) int {
	m := partTailRe.FindStringSubmatch(stem)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

// withPart 把片号拼回一个已确定的文件名（不是模板）：标题.mp4 → 标题-p2.mp4。
func withPart(name string, part int) string {
	if part <= 0 {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	return stem + partToken + strconv.Itoa(part) + ext
}

// containsMarker 是"这条路径属于这场直播"的统一判据：目录名里带 [id] 也算。
func containsMarker(path, marker string) bool {
	return marker != "" && strings.Contains(path, marker)
}
