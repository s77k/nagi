package errorsx

import "testing"

// 一个码只能有一句话。界面上的提示既可能来自判据这一行，也可能来自
// Verdict(码)（按码取话术）—— 两边不一致时，同一个失败会在不同地方出现
// 两种说法，用户会以为是两回事。
func TestEachCodeUsesOneWording(t *testing.T) {
	type pair struct{ text, advice string }
	seen := map[string]pair{}
	for _, p := range patterns {
		cur := pair{p.text, p.advice}
		if prev, ok := seen[p.code]; ok {
			if prev != cur {
				t.Errorf("码 %q 有两种说法：\n  %q / %q\n  %q / %q", p.code, prev.text, prev.advice, cur.text, cur.advice)
			}
			continue
		}
		seen[p.code] = cur
	}
}
