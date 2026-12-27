package proc

import (
	"strings"
	"unicode/utf8"
)

// DecodeText 把子进程输出变成合法 UTF-8，好让界面与日志不再出现 “。
//
// 为什么要它：yt-dlp 的**报错走的是系统 ANSI 码页，而且完全不吃
// PYTHONIOENCODING / PYTHONUTF8**（10-30 本机实测：both / none / 只设一个，
// 四种组合的 stderr 字节逐字节相同，`you’re` 里的 `’` 稳定是 `a1 af`）。
// 同一个进程的 `-J` 标准输出却是 UTF-8，而这两路在我们这儿合成了一条管道
// —— 所以整块判 utf8.Valid 会误伤，必须按行（再按 \r）挑出坏的那几条去转。
//
// 纯 ASCII 与已经正确的 UTF-8 一律原样返回，一个字节都不碰。
func DecodeText(s string) string {
	if s == "" || utf8.ValidString(s) {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if utf8.ValidString(ln) {
			continue
		}
		// ffmpeg/yt-dlp 用 \r 刷行，一段里可能只有一小截是坏的。
		parts := strings.SplitAfter(ln, "\r")
		if len(parts) == 1 {
			parts[0] = decodeANSIPart(ln)
		} else {
			for j, p := range parts {
				if p == "" || utf8.ValidString(p) {
					continue
				}
				parts[j] = decodeANSIPart(p)
			}
		}
		lines[i] = strings.Join(parts, "")
	}
	return strings.Join(lines, "\n")
}

// decodeANSIPart 转一段，转不动（非 Windows、码页认不出来、结果反而更坏）
// 就原样留着 —— 宁可留一串 “，也不能把一行好文字换成另一行错的。
func decodeANSIPart(s string) string {
	out, ok := decodeNative(s)
	if !ok || out == s || out == "" {
		return s
	}
	return out
}
