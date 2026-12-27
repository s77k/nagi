package naming

import (
	"strings"
	"testing"
)

func TestSafeComponentStripsIllegalChars(t *testing.T) {
	got := SafeComponent(`a/b\c:d*e?f"g<h>i|j`, "fallback", 80)
	if strings.ContainsAny(got, `/\:*?"<>|`) {
		t.Fatalf("非法字符没清干净：%q", got)
	}
}

func TestSafeComponentKeepsCJK(t *testing.T) {
	got := SafeComponent("中島由貴 生配信", "fallback", 80)
	if !strings.Contains(got, "中島由貴") {
		t.Fatalf("日文/中文被误伤：%q", got)
	}
}

func TestSafeComponentFallsBackOnMojibake(t *testing.T) {
	// U+FFFD 是替换字符，是编码事故的典型标志。
	got := SafeComponent("title�", "sm123", 80)
	if got != "sm123" {
		t.Fatalf("乱码时应回退到 fallback，实际 %q", got)
	}
}

func TestSafeComponentFallsBackWhenEmpty(t *testing.T) {
	got := SafeComponent("...", "abc123", 80)
	if got != "abc123" {
		t.Fatalf("清洗后为空应回退，实际 %q", got)
	}
}

func TestSafeComponentTreatsReservedNames(t *testing.T) {
	got := SafeComponent("CON", "fallback", 80)
	if strings.EqualFold(strings.SplitN(got, ".", 2)[0], "CON") {
		t.Fatalf("保留设备名没处理：%q", got)
	}
}

func TestSafeComponentRespectsByteBudget(t *testing.T) {
	long := strings.Repeat("あ", 200) // 3 bytes per rune
	got := SafeComponent(long, "fallback", 30)
	if len(got) > 30 {
		t.Fatalf("超出字节预算：len=%d %q", len(got), got)
	}
}

func TestBuildFilenameLayout(t *testing.T) {
	got := BuildFilename("中島由貴 Birthday", "FHa-jM4jjws", "mp4", `D:\out`)
	if got != `中島由貴 Birthday [FHa-jM4jjws].mp4` {
		t.Fatalf("命名格式变了：%q", got)
	}
}

func TestBuildFilenameShrinksToBudget(t *testing.T) {
	got := BuildFilename(strings.Repeat("あ", 200), "abc", "mp4", `D:\out`)
	if !strings.HasSuffix(got, "[abc].mp4") {
		t.Fatalf("超长标题应保留 [id].ext 尾巴，实际 %q", got)
	}
	if len(got) > 200 {
		t.Fatalf("没压进路径预算：len=%d", len(got))
	}
}

func TestBuildFilenameWithoutExternalID(t *testing.T) {
	got := BuildFilename("only title", "", "mkv", `D:\out`)
	if got != "only title.mkv" {
		t.Fatalf("无编号时不该有方括号：%q", got)
	}
}

func TestExtractTrailingID(t *testing.T) {
	id, rest, ok := ExtractTrailingID("some title [sm123]")
	if !ok || id != "sm123" || rest != "some title " {
		t.Fatalf("解析结果不对：id=%q rest=%q ok=%v", id, rest, ok)
	}
}

func TestExtractTrailingIDAbsent(t *testing.T) {
	_, rest, ok := ExtractTrailingID("plain title")
	if ok || rest != "plain title" {
		t.Fatalf("没有方括号时应返回 false，实际 rest=%q ok=%v", rest, ok)
	}
}

func TestLooksMojibake(t *testing.T) {
	if !LooksMojibake("broken�text") {
		t.Fatal("含替换字符应判定为乱码")
	}
	if LooksMojibake("正常标题") {
		t.Fatal("正常文本不该被判为乱码")
	}
}

// 直播成品按"主播-标题"命名（用户 10-30 定的）。四种退回标题的情况都要覆盖：
// 取不到主播、yt-dlp 的占位符、标题本来就有主播名、主播名是乱码。
func TestLiveTitle(t *testing.T) {
	got := LiveTitle("戌亥とこ", "Megastore Tidy Up Together")
	if got != "戌亥とこ-Megastore Tidy Up Together" {
		t.Fatalf("该拼成 主播-标题，实得 %q", got)
	}
	for _, c := range []string{"", "  ", "—", "-", "��"} {
		if LiveTitle(c, "直播间标题") != "直播间标题" {
			t.Errorf("主播名是 %q 时不该加前缀", c)
		}
	}
	// 标题里已经带主播名字（B 站/YouTube 的直播标题很常见），别再重复一遍。
	if LiveTitle("Nekomi", "Nekomi 的直播") != "Nekomi 的直播" {
		t.Error("标题已含主播名时不该重复")
	}
	if LiveTitle("nekomi", "【NEKOMI】直播中") != "【NEKOMI】直播中" {
		t.Error("比对不分大小写")
	}
	if LiveTitle("主播", "") != "主播" {
		t.Error("没有标题时至少留下主播名，别产出一颗光秃秃的连字符")
	}
}
