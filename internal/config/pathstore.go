package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// 成品路径在盘上（data\provenance\*.json、data\tasks.json）怎么存，决定了"整个
// 文件夹改名 / 换盘搬走"以后素材库还认不认得自己的东西。绝对路径做不到这件事：
// 文件明明跟着文件夹一起搬走了，记录却指着老位置，素材库把它报成"已不在原位置"，
// 「打开所在文件夹」和「删除记录」也一起指错。
//
// 所以：**项目内的存成相对项目根的路径，项目外的原样存绝对路径**（用户把输出目录
// 设到 D:\素材 那种，本来就不归这个文件夹管，猜它搬去哪了反而是错的）。

// StorePath 把要落盘的路径收成相对项目根的形式。不在根下面的原样返回绝对路径。
func StorePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	rel, ok := relToRoot(abs)
	if !ok {
		return abs
	}
	return rel
}

// ProductPath 是反方向，并且管老数据：
//   - 相对形式 → 按**当前**根拼回去；
//   - 绝对形式（早期写的记录）→ 还在就原样用；
//   - 已经不在了 → 从前往后削掉前缀，把剩下的尾巴接到当前根下试，
//     **第一个真存在的**才算它跟着文件夹搬过来了。找不到就原样返回，
//     让界面照实说"已不在原位置" —— 猜一个可能错的位置比不猜更坏。
func ProductPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		return filepath.Join(Root, filepath.Clean(p))
	}
	p = filepath.Clean(p)
	if _, err := os.Stat(p); err == nil {
		return p
	}
	for _, tail := range tailsUnderRoot(p) {
		cand := filepath.Join(Root, tail)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return p
}

// relToRoot 把根下面的绝对路径切成相对形式。Windows 的比较不分大小写：
// 注册表里的项目根是 D:\Work\Nagi，而 yt-dlp 报回来的 Destination 是 D:\work\Nagi，
// 分大小写就会把项目内的文件当成"在根外面"，相对化白做。
func relToRoot(abs string) (string, bool) {
	root := filepath.Clean(Root)
	if len(abs) <= len(root) {
		return "", false
	}
	head, rest := abs[:len(root)], abs[len(root):]
	same := head == root
	if !same && runtime.GOOS == "windows" {
		same = strings.EqualFold(head, root)
	}
	if !same || (rest[0] != filepath.Separator && rest[0] != '/') {
		return "", false
	}
	rel := strings.TrimLeft(filepath.ToSlash(rest), "/")
	if rel == "" {
		return "", false
	}
	return filepath.Clean(rel), true
}

// tailsUnderRoot 依次给出"削掉前 i 段之后剩下的尾巴"，最短留到文件名的上一段
// 为止（整条路径当尾巴没意义：那等于什么都没削）。
func tailsUnderRoot(abs string) []string {
	sep := string(filepath.Separator)
	vol := filepath.VolumeName(abs)
	segs := strings.Split(strings.TrimPrefix(abs[len(vol):], sep), sep)
	out := []string{}
	for i := 1; i < len(segs)-1; i++ {
		tail := strings.Join(segs[i:], sep)
		if tail == "" {
			continue
		}
		out = append(out, tail)
	}
	return out
}
