package config

import "testing"

// 字符集闸放过 50kk / 1.2.3M / "." 这类「只含合法字符但不是速率」的串，
// 每条下载都会死在 --limit-rate 解析上；形状闸才是注释承诺的那道防线。
func TestSanitizeRateShape(t *testing.T) {
	for _, bad := range []string{"50kk", "1.2.3M", ".", "M", "5M2", "1e3M", "-5M"} {
		if got := SanitizeRate(bad); got != "" {
			t.Errorf("SanitizeRate(%q) = %q，应丢弃", bad, got)
		}
	}
	for in, want := range map[string]string{
		"5M": "5M", "4.2m": "4.2M", "500k": "500K", ".5M": ".5M", "0": "0", "": "",
	} {
		if got := SanitizeRate(in); got != want {
			t.Errorf("SanitizeRate(%q) = %q， want %q", in, got, want)
		}
	}
}

// 盘符相对路径（C:foo）在 Windows 上 IsAbs=false，漏判就让 -o 逃逸输出目录。
func TestSanitizeTemplateDropsDriveRelative(t *testing.T) {
	for _, bad := range []string{"C:foo", "D:bar\\x", `E:..\up`} {
		if got := SanitizeTemplate(bad); got != DefaultNameTemplate {
			t.Errorf("SanitizeTemplate(%q) = %q，应回默认", bad, got)
		}
	}
	if got := SanitizeTemplate("%(title).80s.%(ext)s"); got != "%(title).80s.%(ext)s" {
		t.Errorf("正常模板被误杀：%q", got)
	}
}
