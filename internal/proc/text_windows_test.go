//go:build windows

package proc

import (
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"
	"unsafe"
)

// 10-30 本机实测的原样字节：YouTube 那句报错里的 U+2019 被写成 GBK 的 a1 af，
// 而 PYTHONUTF8 / PYTHONIOENCODING 四种组合都改不了它。这条测试钉的是
// "读取端认得这台机器的码页"，不是"yt-dlp 该输出 UTF-8"。
const measuredANSIBotMessage = "ERROR: [youtube] UskHvLfcQMI: Sign in to confirm you\xa1\xaFre not a bot"

func TestDecodeTextTurnsMeasuredAnsiBytesIntoValidUTF8(t *testing.T) {
	if utf8.ValidString(measuredANSIBotMessage) {
		t.Skip("这串字节在本机已是合法 UTF-8，测不出转换")
	}
	got := DecodeText(measuredANSIBotMessage)
	if !utf8.ValidString(got) {
		t.Fatalf("转完还是非法 UTF-8：%q", got)
	}
	if strings.ContainsRune(got, utf8.RuneError) {
		t.Errorf("结果里还有替换符（说明只是把坏字节盖掉，没真转）：%q", got)
	}
	if !strings.HasPrefix(got, "ERROR: [youtube] UskHvLfcQMI: Sign in to confirm you") ||
		!strings.HasSuffix(got, "re not a bot") {
		t.Errorf("ASCII 部分被弄坏了：%q", got)
	}
	t.Logf("本机解出来的整句：%q", got)
}

// 往返不变式：转完之后按同一个码页再编回去，必须得到原来那串字节。
// 这条比"解出来是某个具体字符"更稳 —— 换一台码页不同的机器它照样成立，
// 而撤掉转换（或改用 CP_UTF8 硬转）它一定红。
func TestDecodeTextRoundTripsThroughTheSystemCodepage(t *testing.T) {
	k32 := syscall.NewLazyDLL("kernel32.dll")
	w2m := k32.NewProc("WideCharToMultiByte")
	for _, in := range []string{
		measuredANSIBotMessage,
		"Deleting original file D:\\work\\Nagi\\media\\\x83{\x83X\x83g\x83\x8c.mp4.part",
	} {
		got := DecodeText(in)
		if got == in {
			t.Fatalf("没发生转换，往返测试没有意义：%q", in)
		}
		u16, err := syscall.UTF16FromString(got)
		if err != nil {
			t.Fatalf("UTF16FromString: %v", err)
		}
		n, _, _ := w2m.Call(0, 0, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), 0, 0, 0, 0)
		buf := make([]byte, n)
		n2, _, _ := w2m.Call(0, 0, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
		if n2 == 0 {
			t.Fatalf("编回去失败：%q", got)
		}
		if string(buf[:n2]) != in {
			t.Errorf("往返对不上\n 原字节 %q\n 转出去再编回来 %q", in, string(buf[:n2]))
		}
	}
}

// 一坨混合内容里只该转动不了的那几行：合法的 JSON 行必须逐字节不动，
// 否则探测结果会被解码器自己弄坏。
func TestDecodeTextOnlyTouchesModuleInvalidLine(t *testing.T) {
	jsonLine := `{"title":"【生配信】ひなりんオンライン","id":"8ah8lWXiL_c"}`
	in := jsonLine + "\n" + measuredANSIBotMessage + "\n[download] 100% of 1 bytes"
	got := DecodeText(in)
	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("行数不对：%q", got)
	}
	if lines[0] != jsonLine {
		t.Errorf("合法的 JSON 行被改写了：\n 想 %q\n 得 %q", jsonLine, lines[0])
	}
	if lines[2] != "[download] 100% of 1 bytes" {
		t.Errorf("纯 ASCII 行被改写了：%q", lines[2])
	}
	if !utf8.ValidString(lines[1]) {
		t.Errorf("坏行没被修好：%q", lines[1])
	}
}

// \r 也要拆开处理：进度行是一行里塞十几帧刷新，只按 \n 切会让一整段
// 被当成"坏字节"，把里面好的那几帧一起换掉。
func TestDecodeTextSplitsCarriageReturnsToo(t *testing.T) {
	good := "[download] Destination: D:\\work\\a.mp4\r"
	in := good + measuredANSIBotMessage
	got := DecodeText(in)
	if !strings.HasPrefix(got, good) {
		t.Errorf("\\r 前面那帧好的被动了：%q", got)
	}
	if utf8.ValidString(got) == utf8.ValidString(in) {
		t.Errorf("该转的没转：%q", got)
	}
	if strings.Count(got, "\r") != 1 {
		t.Errorf("回车数量变了（结构被改）：%q", got)
	}
}
