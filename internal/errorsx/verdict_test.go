package errorsx

import "testing"

// Verdict 是给"码已经自己判出来了、只差那句话"的调用方用的（自研取流判出的
// 未开播与地区封锁就是这一类）。有了它，同一句话就不用在 errorsx 之外再抄一份。
func TestVerdictCoversTheCodesNativePathUses(t *testing.T) {
	// 这几个码是自研取流会直接给出的。表里缺任何一个，界面上就是一张空白的
	// 错误卡片 —— 补兜底句子等于又把话术分成两份，所以宁可在这里红掉。
	for _, code := range []string{"live_idle", "geo_block"} {
		text, advice := Verdict(code)
		if text == "" {
			t.Errorf("码 %s 在表里没有结论句", code)
		}
		if advice == "" {
			t.Errorf("码 %s 在表里没有处置句", code)
		}
	}
	if text, advice := Verdict("no_such_code"); text != "" || advice != "" {
		t.Errorf("不认识的码不该有话术，否则调用方拿不到「没命中」这个信号：%q / %q", text, advice)
	}
}

// live_idle 只该有一份说法：yt-dlp 原文里命中它时，与调用方按码取到的必须是
// 同一句话（否则改了表这边不会跟着动，界面上出现两种说法）。
func TestVerdictIsTheSameSentenceClassifyGives(t *testing.T) {
	code, cText, cAdvice := Classify("ERROR: [biliapi] The current live stream is not currently live")
	if code != "live_idle" {
		t.Fatalf("这句该判成 live_idle，实得 %s", code)
	}
	text, advice := Verdict(code)
	if text != cText || advice != cAdvice {
		t.Errorf("同一个码两份说法：Verdict=%q/%q Classify=%q/%q", text, advice, cText, cAdvice)
	}
}
