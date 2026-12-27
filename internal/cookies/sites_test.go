package cookies

import (
	"os"
	"strings"
	"testing"

	"nagi/internal/config"
)

// nicochannel 的 cookies 要和普通 niconico 共用一份，但频道视频不能继承
// niconico 的「直播」能力；界面上也不该为此多一颗站点 chip。
func TestNicochannelSharesNiconicoWithoutLiveClaim(t *testing.T) {
	for _, u := range []string{
		"https://nicochannel.jp/hinarin_2525/video/sm5gM2omXWzvjiX82nMiefvm",
		"https://www.nicochannel.jp/hinarin_2525/video/sm5gM2omXWzvjiX82nMiefvm",
	} {
		if got := SiteOf(u); got != "niconico" {
			t.Fatalf("%s 应归 niconico，实际 %s", u, got)
		}
		if got := LiveOf(u); got != "" {
			t.Fatalf("%s 不该继承直播能力，实际 %q", u, got)
		}
	}
	if got := LiveOf("https://live.nicovideo.jp/watch/lv1"); got != "live" {
		t.Fatalf("普通 niconico 直播能力被改坏：%q", got)
	}
}

// Stats 的条数口径要与 ParseReader 对齐：浏览器扩展（如 Get cookies.txt
// LOCALLY）给 httpOnly 行写的 "#HttpOnly_" 前缀行是合法 cookie 行，该计入；
// 要排除的只有文件头的 "# " 注释行。以前 Stats 把前缀行也当注释跳过，设置
// 面板报的条数比实际少，看着像 cookie 丢了。
func TestStatsCountsHttpOnlyPrefixedLines(t *testing.T) {
	// 沿用 cleanup 包的模式：临时根目录 + 还原，绝不碰真实 data/cookies。
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	config.EnsureDirs()

	// 2 行头注释 + 2 条普通行 + 3 条 #HttpOnly_ 前缀行，全部 7 列制表符完整。
	fixture := strings.Join([]string{
		"# Netscape HTTP Cookie File",
		"# This is a generated file! Do not edit.",
		".twitter.com\tTRUE\t/\tTRUE\t1893456000\tauth_token\ttok-normal-1",
		".x.com\tTRUE\t/\tFALSE\t1893456000\tct0\ttok-normal-2",
		"#HttpOnly_.twitter.com\tTRUE\t/\tTRUE\t1893456000\thid1\tval-httponly-1",
		"#HttpOnly_.twitter.com\tTRUE\t/\tTRUE\t1893456000\thid2\tval-httponly-2",
		"#HttpOnly_.x.com\tTRUE\t/\tTRUE\t1893456000\thid3\tval-httponly-3",
		"",
	}, "\n")
	if err := os.WriteFile(Path("twitter"), []byte(fixture), 0o644); err != nil {
		t.Fatalf("写 fixture 失败：%v", err)
	}

	f, err := os.Open(Path("twitter"))
	if err != nil {
		t.Fatalf("打开 fixture 失败：%v", err)
	}
	defer f.Close()
	parsed, err := ParseReader(f)
	if err != nil {
		t.Fatalf("ParseReader 失败：%v", err)
	}
	if len(parsed) != 5 {
		t.Fatalf("ParseReader 应认出 5 条（2 普通 + 3 前缀，头注释排除），实际 %d", len(parsed))
	}
	got := Stats("twitter")
	if !got.Exists {
		t.Fatal("Stats 应报告文件存在")
	}
	if got.Entries != len(parsed) {
		t.Fatalf("Stats.Entries=%d 应与 ParseReader 条数 %d 一致", got.Entries, len(parsed))
	}
}
