package proxy

import "testing"

// 注册表 ProxyOverride 的 IP 段通配（192.168.*）剥星后带尾点，旧比法整段失灵：
// 该直连的内网目标被推去代理。IP 段是前缀语义，域名仍是后缀语义。
func TestMatchBypassIPWildcard(t *testing.T) {
	cases := []struct {
		list, host string
		want       bool
	}{
		{"192.168.*;10.*", "192.168.1.5", true},
		{"192.168.*", "192.168.0.1", true},
		{"10.*", "10.20.30.40", true},
		{"192.168.*", "192.169.1.1", false},
		{"192.168.*", "1192.168.1.1", false},
		{"*.example.com", "a.example.com", true},
		{"*.example.com", "example.com", true}, // 裸域等同后缀命中，既有口径
		{".example.com", "example.com", true},
		{"<local>", "intranet", true},
	}
	for _, c := range cases {
		if got := matchBypass(c.list, c.host); got != c.want {
			t.Errorf("matchBypass(%q, %q) = %v, want %v", c.list, c.host, got, c.want)
		}
	}
}
