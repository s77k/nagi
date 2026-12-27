package ytdlp

import (
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
)

// 缓存目录以前只在 YouTube 那一支传（因为 EJS 求解脚本要落在那儿），于是
// B 站 / niconico 的解析与下载按 yt-dlp 的默认位置写 ~\.cache\yt-dlp ——
// 那是"整个文件夹拷走"拷不走的东西，而且默认位置撞上"系统盘策略禁写"时
// 表现是"解析莫名其妙失败"，报错里一个字都不提缓存。
func TestCacheDirIsSetForEverySite(t *testing.T) {
	root := fakeSidecar(t)
	want := "--cache-dir " + filepath.Join(root, "bin", "yt-dlp", "cache")

	for _, u := range []string{
		"https://www.bilibili.com/video/BV1GJ411x7h7",
		"https://www.nicovideo.jp/watch/sm9",
		"https://x.com/i/broadcasts/1abc",
		"https://www.youtube.com/watch?v=jNQXAC9IVRw",
	} {
		for _, args := range [][]string{
			baseArgs(config.Settings{}, u, false),      // 平时那一回合
			BaseArgsWith(config.Settings{}, u, true),   // PO 救援那一回合
			probeArgsWith(config.Settings{}, u, false), // -J 探测
		} {
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, want) {
				t.Errorf("%s 的调用没带 %q：%s", u, want, joined)
			}
			if n := strings.Count(joined, "--cache-dir"); n != 1 {
				t.Errorf("--cache-dir 出现了 %d 次（只该一次），%s：%s", n, u, joined)
			}
		}
	}
}
