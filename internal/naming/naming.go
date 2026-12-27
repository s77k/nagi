// Package naming makes titles safe on Windows without losing Japanese/Chinese
// text. Byte budget keeps the full path under the legacy 260-char limit.
package naming

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	illegal  = regexp.MustCompile(`[\x00-\x1f<>:"/\\|?*\x{202e}\x{200e}]`)
	trail    = regexp.MustCompile(`[. ]+$`)
	dupSpace = regexp.MustCompile(`\s{2,}`)
	// mojibake 判定分两档：U+FFFD（替换字符）单发即乱码——它本身就是"这段字节
	// 解码失败"的标记；形似字符（’ € Ã …）要 2+ 连发才算——单个 ’ 在正常标题里
	// 极常见（"Don't Stop"），一击就当乱码会把好标题整条丢掉换身份兜底。
	mojibake = regexp.MustCompile(`\x{fffd}|(?:[\x{00c2}\x{00e3}\x{00e5}\x{00e6}\x{00ed}\x{00c3}\x{00e2}\x{20ac}\x{2019}\x{25a1}]){2,}`)
	stemID   = regexp.MustCompile(`\[([^\[\]]+)\]$`)
)

var reserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

const (
	MaxComponent   = 80
	safePathBudget = 200
)

// LooksMojibake flags text that seems to be an encoding accident.
func LooksMojibake(text string) bool { return mojibake.MatchString(text) }

// SafeComponent cleans one path component.
func SafeComponent(text, fallback string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = MaxComponent
	}
	cleaned := illegal.ReplaceAllString(text, "")
	cleaned = trail.ReplaceAllString(strings.TrimSpace(cleaned), "")
	cleaned = dupSpace.ReplaceAllString(cleaned, " ")
	if cleaned == "" || LooksMojibake(cleaned) {
		cleaned = illegal.ReplaceAllString(fallback, "")
		cleaned = trail.ReplaceAllString(strings.TrimSpace(cleaned), "")
	}
	if cleaned == "" {
		cleaned = "untitled"
	}
	// 保留名匹配前把第一个点前面的段也去掉尾部的空格/点：Windows 的设备名
	// 匹配无视它们，"COM1 .txt" 在资源管理器里就是打不开。
	first := strings.SplitN(cleaned, ".", 2)[0]
	if reserved[strings.ToUpper(strings.TrimRight(first, ". "))] {
		cleaned = "_" + cleaned
	}
	for len(cleaned) > 0 && len([]byte(cleaned)) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(cleaned)
		cleaned = cleaned[:len(cleaned)-size]
		for len(cleaned) > 0 {
			r, size := utf8.DecodeLastRuneInString(cleaned)
			if !unicode.Is(unicode.Mn, r) {
				break
			}
			cleaned = cleaned[:len(cleaned)-size]
		}
	}
	// 截断可能停在点上：Windows 会把结尾的点静默剥掉，stat/改名就对不上。
	cleaned = strings.TrimSpace(strings.TrimRight(cleaned, "."))
	if cleaned == "" {
		return "untitled"
	}
	return cleaned
}

// LiveTitle 拼直播成品的显示名：`主播名字-直播间标题`（用户 10-30 定的口径）。
// 三种情况退回标题本身：主播名空、yt-dlp 一个都没给（填的是占位 `—`）、
// 或者标题里本来就带着主播名字（B 站与 YouTube 的直播标题很常见）—— 那种
// 再加前缀就是 `Nekomi-Nekomi 的直播` 这种重复。
func LiveTitle(creator, title string) string {
	c := strings.TrimSpace(creator)
	t := strings.TrimSpace(title)
	if c == "" || c == "—" || c == "-" || LooksMojibake(c) {
		return title
	}
	if t == "" {
		return creator
	}
	if strings.Contains(strings.ToLower(t), strings.ToLower(c)) {
		return title
	}
	return c + "-" + t
}

// Marker 是"这个文件/条目属于哪一场"的唯一记法。盘上有 6 处靠它认半成品、碎片和
// 出处（partialFiles / taskTokens / TaskLeftovers / 收尾改名 …），以前每处各写一遍
// 字符串字面量 —— 散落着写，迟早有人写出另一种括号来。
func Marker(id string) string { return "[" + id + "]" }

// BuildFilename returns "<safe title> [<id>].<ext>" bounded by the path budget.
func BuildFilename(title, externalID, ext, outDir string) string {
	ext = strings.ToLower(strings.TrimPrefix(ext, "."))
	if ext == "" {
		ext = "mp4"
	}
	stem := SafeComponent(title, externalID, MaxComponent)
	tail := ""
	if externalID != "" {
		tail = " " + Marker(externalID)
	}
	name := stem + tail + "." + ext
	budget := safePathBudget - len([]byte(outDir)) - len([]byte(tail)) - len(ext) - 6
	if budget < 40 {
		budget = 40
	}
	for len([]byte(name)) > budget && utf8.RuneCountInString(stem) > 8 {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
		name = stem + tail + "." + ext
	}
	return name
}

// ExtractTrailingID recovers the "[id]" suffix of a yt-dlp template name.
func ExtractTrailingID(stem string) (id, rest string, ok bool) {
	m := stemID.FindStringSubmatch(stem)
	if m == nil {
		return "", stem, false
	}
	return m[1], stem[:len(stem)-len(m[0])], true
}
