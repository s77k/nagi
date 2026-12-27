package proc

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// 合法文本必须一个字都不碰：这条是整个解码器的边界，也是"改了反而把好的弄坏"
// 最容易发生的地方。
func TestDecodeTextPassesValidTextThroughUntouched(t *testing.T) {
	for _, s := range []string{
		"",
		"ERROR: [youtube] abc: Sign in to confirm",
		"标题：青木陽菜・立石凛のひなりんオンライン", // 合法 UTF-8 的日文
		`{"title":"生配信【2026年10月29日】","id":"8ah8lWXiL_c"}`,
		"已录 14 分 08 秒 · 62.0 MB\n[download] 100% of 215447783",
	} {
		if got := DecodeText(s); got != s {
			t.Errorf("合法文本被改写了\n 输入 %q\n 输出 %q", s, got)
		}
	}
}

// 拆行是为了"只转坏的那几行"，所以行列结构必须原样保留 —— 这条钉的是我自己
// 在写第一版时犯的错：Split 掉了 \n 又 Join 回 ""，整段被压成一行。
func TestDecodeTextKeepsLineStructure(t *testing.T) {
	in := "好的第一行\n\x81\x60 坏的第二行\n好的第三行"
	wantLines := strings.Count(in, "\n") + 1
	got := DecodeText(in)
	if n := strings.Count(got, "\n") + 1; n != wantLines {
		t.Errorf("行数变了：想 %d，得 %d\n%q", wantLines, n, got)
	}
	if !strings.HasPrefix(got, "好的第一行\n") || !strings.HasSuffix(got, "\n好的第三行") {
		t.Errorf("好端端的行被动了：%q", got)
	}
	if utf8.ValidString(got) && got == in {
		t.Skip("这台机器的码页恰好把这串字节认成合法 UTF-8，无法判断转换有没有发生")
	}
}
