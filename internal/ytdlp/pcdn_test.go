package ytdlp

import (
	"strings"
	"testing"
)

// B站 PCDN 节点过滤（参考 BililiveRecorder RecordTaskBase.cs:361-366，GPL-3.0，
// 只借思路不抄代码）。PCDN 是家宽上行、走非标端口（它源码注释里的样例是
// `xy0x0x0x0xy.mcdn.bilivideo.cn:486`），拒连与超时高发。
//
// fmp4 容器排除是 10-31 房间 6 的实战教训：这版 yt-dlp 拒绝下载 fmp4，而
// 排除只加在后面分组时 `bv*+ba` 第一组照样撞上 fmp4 的合并档（它同时满足
// bv* 和 ba）——两个过滤都必须逐子句上。

func TestLiveSelectorWrapsEveryClauseAndKeepsFallback(t *testing.T) {
	got := LiveSelector("bv*+ba/b")
	want := "bv*[url!*=.mcdn.][ext!~=fmp4]+ba[url!*=.mcdn.][ext!~=fmp4]/b[url!*=.mcdn.][ext!~=fmp4]/bv*+ba/b"
	if got != want {
		t.Fatalf("选择器包装不对：\n got %s\nwant %s", got, want)
	}
	// 回落那一段必须在：实测只筛 mcdn 会报 "Requested format is not available"，
	// 所以只给 PCDN 的房间不能因此下不了（录播姬剔完为空时也回退到全集）。
	if !strings.HasSuffix(got, "/bv*+ba/b") {
		t.Errorf("末尾必须回落原选择器，实得 %s", got)
	}
	// fmp4 排除必须连第一组都在——它就是从这儿漏掉的。
	if !strings.Contains(strings.Split(got, "/")[0], "[ext!~=fmp4]") {
		t.Errorf("第一组缺 fmp4 排除（合并档会从这儿溜过去）：%s", got)
	}
}

// 已经带画质过滤的选择器要所有过滤都留住，不能把用户选的那一档吃掉。
func TestLiveSelectorKeepsExistingFilters(t *testing.T) {
	got := LiveSelector("bv*[height<=720]+ba/b[height<=720]/bv*+ba/b")
	if !strings.Contains(got, "bv*[height<=720][url!*=.mcdn.][ext!~=fmp4]") {
		t.Errorf("原有的画质过滤被吃掉了：%s", got)
	}
	if !strings.HasSuffix(got, "/bv*[height<=720]+ba/b[height<=720]/bv*+ba/b") {
		t.Errorf("回落段必须是原样的选择器：%s", got)
	}
}

func TestLiveSelectorIsIdempotent(t *testing.T) {
	once := LiveSelector("b")
	if twice := LiveSelector(once); twice != once {
		t.Errorf("包了两次，选择器会越堆越长：\n once %s\ntwice %s", once, twice)
	}
}

// 不认识形状就不动，别造出非法选择器让 yt-dlp 直接报错。
func TestLiveSelectorLeavesOddShapesAlone(t *testing.T) {
	for _, sel := range []string{"", "   ", "b/", "/b", "bv*++ba", "b / "} {
		if got := LiveSelector(sel); got != sel {
			t.Errorf("%q 该原样返回，实得 %q", sel, got)
		}
	}
}
