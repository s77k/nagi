package envcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
)

// 总缓存（25s）只该罩住起子进程的慢三项；cookie/磁盘/空间按 §17 口径永不缓存。
// 旧实现 agg 命中整表原样回，导入 cookie 后 25 秒内回设置页还是旧数字。
func TestAggCacheDoesNotStaleCookies(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	config.EnsureDirs()
	ResetCache()

	cookieFile := filepath.Join(config.DataDir(), "cookies", "youtube.txt")
	if err := os.MkdirAll(filepath.Dir(cookieFile), 0o755); err != nil {
		t.Fatal(err)
	}
	line := ".youtube.com\tTRUE\t/\tFALSE\t0\tn\tv\n"
	if err := os.WriteFile(cookieFile, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	detailOf := func(items []Item) string {
		for _, it := range items {
			if it.ID == "cookie_youtube" {
				return it.Detail
			}
		}
		t.Fatal("清单里没有 cookie_youtube 行")
		return ""
	}

	first := detailOf(All(config.Defaults(), false))
	if !strings.Contains(first, "1 条") {
		t.Fatalf("首读应见 1 条，实际 %q", first)
	}
	// 立刻再导入一条（模拟扩展发送），不等任何 TTL：第二读必须见 2 条。
	if err := os.WriteFile(cookieFile, []byte(line+line), 0o644); err != nil {
		t.Fatal(err)
	}
	second := detailOf(All(config.Defaults(), false))
	if !strings.Contains(second, "2 条") {
		t.Fatalf("总缓存命中时 cookie 行被喂旧数字：%q", second)
	}
}
