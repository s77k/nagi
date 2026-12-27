package proxy

import (
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
)

// socks4 used to be handed to the SOCKS5 handshake, which failed with a message
// that pointed at the proxy software instead of at the unsupported protocol.
func TestClientForRejectsSocks4(t *testing.T) {
	for _, raw := range []string{"socks4://127.0.0.1:1080", "socks4a://127.0.0.1:1080", "socks://127.0.0.1:1080"} {
		_, err := ClientFor(raw, 0)
		if err == nil {
			t.Fatalf("%s: expected rejection, got nil", raw)
		}
		if !strings.Contains(err.Error(), "暂不支持") {
			t.Errorf("%s: error %q does not say what is unsupported", raw, err.Error())
		}
	}
	for _, raw := range []string{"", "socks5://127.0.0.1:7897", "http://127.0.0.1:7897", "127.0.0.1:7897"} {
		if _, err := ClientFor(raw, 0); err != nil {
			t.Errorf("%s: unexpected error %v", raw, err)
		}
	}
}

// 同一个代理串必须拿到同一个 Transport（图片/缩略图靠它复用 keep-alive
// 连接）；不同代理或直连不能串用；每个 client 自己的 timeout 仍独立生效。
func TestClientForReusesTransport(t *testing.T) {
	c1, err := ClientFor("http://127.0.0.1:7897", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := ClientFor("  http://127.0.0.1:7897 ", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if c1.Transport != c2.Transport {
		t.Error("同一代理的两次 ClientFor 应共用 Transport")
	}
	if c1.Timeout != time.Second || c2.Timeout != 2*time.Second {
		t.Errorf("每个 client 的 timeout 应各自生效：%v / %v", c1.Timeout, c2.Timeout)
	}
	tr, ok := c1.Transport.(*http.Transport)
	if !ok || !tr.ForceAttemptHTTP2 {
		t.Error("共享 Transport 应开启 ForceAttemptHTTP2")
	}
	direct, err := ClientFor("", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if direct.Transport == c1.Transport {
		t.Error("直连与代理不应共用 Transport")
	}
	other, err := ClientFor("socks5://127.0.0.1:1080", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if other.Transport == c1.Transport || other.Transport == direct.Transport {
		t.Error("不同代理串不应共用 Transport")
	}
}

func TestMatchBypass(t *testing.T) {
	cases := []struct {
		list, host string
		want       bool
	}{
		{"", "www.bilibili.com", false},
		{"*.bilibili.com", "www.bilibili.com", true},
		{"*.bilibili.com", "bilibili.com", true},
		{"*.bilibili.com", "evil-bilibili.com", false},
		{".bilibili.com", "api.bilibili.com", true},
		{"bilibili.com", "api.bilibili.com", true},
		{"192.168.*,localhost", "localhost", true},
		{"<local>", "nas", true},
		{"<local>", "example.com", false},
		{"*", "anything", true},
		{"NO_PROXY_A,*.youtube.com", "www.youtube.com", true},
	}
	for _, c := range cases {
		if got := matchBypass(c.list, c.host); got != c.want {
			t.Errorf("matchBypass(%q, %q) = %v, want %v", c.list, c.host, got, c.want)
		}
	}
}

func TestRegistryProtocolPicksGeneralEgress(t *testing.T) {
	blob := "http=127.0.0.1:7890;https=127.0.0.1:7890;socks=127.0.0.1:7891"
	if got := registryProtocol(blob, "https"); got != "127.0.0.1:7890" {
		t.Errorf("https entry = %q", got)
	}
	if got := registryProtocol(blob, "nope"); got != "" {
		t.Errorf("missing key = %q", got)
	}
}

func TestCandidatesOrderAndFlags(t *testing.T) {
	s := config.Settings{Proxy: "127.0.0.1:7897", AutoProxy: false}
	got := candidates(s, "", systemProxy{Proxy: "http://127.0.0.1:7890"})
	if len(got) != 1 || got[0].source != "设置" || got[0].value != "http://127.0.0.1:7897" {
		t.Fatalf("auto off must yield only the hand-typed egress, got %+v", got)
	}

	s = config.Settings{Proxy: "socks5://127.0.0.1:7897", AutoProxy: true}
	got = candidates(s, "tun0", systemProxy{Proxy: "http://127.0.0.1:7890"})
	if got[0].source != "设置" {
		t.Errorf("hand-typed must rank first, got %q", got[0].source)
	}
	if got[1].source != "系统代理" || !got[1].bypassable {
		t.Errorf("system proxy should come second and carry the bypass list, got %+v", got[1])
	}
	vpnAt, sweepAt, directAt := -1, -1, -1
	for i, c := range got {
		switch c.source {
		case "VPN/TUN 直连":
			if vpnAt < 0 {
				vpnAt = i
			}
			if c.value != "" {
				t.Errorf("the VPN candidate must mean a direct route, got %q", c.value)
			}
		case "本机直连":
			directAt = i
		case "端口扫描":
			if sweepAt < 0 {
				sweepAt = i
			}
		}
	}
	if sweepAt < 0 {
		t.Errorf("auto on must still sweep the local ports")
	}
	if vpnAt < 0 {
		t.Errorf("a detected VPN adapter must offer its direct route")
	} else if directAt >= 0 {
		t.Errorf("plain direct must not appear alongside a VPN adapter")
	}
	// The tunnel must outrank the port sweep, or a TUN client gets handed its
	// own mixed port and proxies itself.
	if vpnAt >= 0 && sweepAt >= 0 && vpnAt > sweepAt {
		t.Errorf("VPN direct (%d) must be offered before the port sweep (%d)", vpnAt, sweepAt)
	}
	// The hand-typed address and a swept port must not collapse into one entry,
	// but the same URL appearing twice must.
	if n := countValue(got, "socks5://127.0.0.1:7897"); n != 1 {
		t.Errorf("duplicate candidates not collapsed: %d", n)
	}
	if n := countEmpty(got); n != 1 {
		t.Errorf("expected exactly one direct candidate, got %d", n)
	}
}

func countValue(cs []candidate, v string) int {
	n := 0
	for _, c := range cs {
		if c.value == v {
			n++
		}
	}
	return n
}

func countEmpty(cs []candidate) int {
	n := 0
	for _, c := range cs {
		if c.value == "" {
			n++
		}
	}
	return n
}

func TestDetectionKeyTracksEgressInputs(t *testing.T) {
	a := detectionKey(config.Settings{Proxy: "x", AutoProxy: true})
	b := detectionKey(config.Settings{Proxy: "y", AutoProxy: true})
	c := detectionKey(config.Settings{Proxy: "x", AutoProxy: false})
	if a == b || a == c {
		t.Fatalf("key must change with proxy and auto flag: %q %q %q", a, b, c)
	}
}

// #34: a round in which no target answered used to be read as "the hand-typed
// proxy is broken", so auto-follow blanked it and every site went out direct.
// The probe reaching abroad is not a judgement of the address the user typed,
// so an unverified round must leave settings alone — with auto_proxy on as well
// as off.
func TestUnverifiedRoundKeepsHandTypedProxy(t *testing.T) {
	started := time.Now()
	for _, auto := range []bool{true, false} {
		s := config.Settings{Proxy: "socks5://127.0.0.1:7897", AutoProxy: auto}
		info := failureInfo(s, explicit(s), "", "", 3, started, true)
		if info.Checked {
			t.Fatalf("auto=%v: a round that passed nothing must not claim to be verified", auto)
		}
		if got := apply(s, info); got.Proxy != "socks5://127.0.0.1:7897" {
			t.Errorf("auto=%v: hand-typed egress became %q", auto, got.Proxy)
		}
	}

	// A verified verdict still wins, direct included: this is not "ignore the
	// probe".
	s := config.Settings{Proxy: "socks5://127.0.0.1:7897", AutoProxy: true}
	swept := verifiedInfo(candidate{source: "端口扫描", value: "socks5://127.0.0.1:1080"}, "Google", "", "", 6, 0)
	if got := apply(s, swept); got.Proxy != "socks5://127.0.0.1:1080" {
		t.Errorf("verified sweep ignored, got %q", got.Proxy)
	}
	direct := verifiedInfo(candidate{source: "本机直连"}, "Google", "", "", 6, 0)
	if got := apply(s, direct); got.Proxy != "" {
		t.Errorf("verified direct must drop the proxy, got %q", got.Proxy)
	}

	// Nothing typed and nothing found leaves nothing to hand over.
	empty := config.Settings{AutoProxy: true}
	if got := apply(empty, failureInfo(empty, "", "", "", 3, started, false)); got.Proxy != "" {
		t.Errorf("an empty setting grew a proxy: %q", got.Proxy)
	}
}

// #2: a bypass list is part of the browser/environment settings blob it came
// from. Candidates the program invented — the hand-typed address and the port
// sweep — have no such list, so a leftover NO_PROXY must not route them away.
func TestBypassTravelsOnlyWithItsOwnEgress(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:8118")
	// A table the machine really reports: the old ForTarget consulted this
	// global list for every egress, which is what dropped the hand-typed proxy.
	t.Setenv("NO_PROXY", ".bilibili.com")

	s := config.Settings{Proxy: "socks5://127.0.0.1:7897", AutoProxy: true}
	cands := candidates(s, "", systemProxy{Proxy: "http://127.0.0.1:7890"})
	wantBypassable := map[string]bool{
		"设置": false, "端口扫描": false, "本机直连": false,
		"系统代理": true, "环境变量": true,
	}
	bySource := map[string]candidate{}
	for _, c := range cands {
		w, ok := wantBypassable[c.source]
		if !ok {
			t.Fatalf("unexpected candidate source %q", c.source)
		}
		if c.bypassable != w {
			t.Errorf("%s: bypassable = %v, want %v", c.source, c.bypassable, w)
		}
		bySource[c.source] = c
	}
	hand, env := bySource["设置"], bySource["环境变量"]
	if env.value == "" {
		t.Fatalf("no environment candidate built the list, cannot test #2")
	}

	// The two gates, first against the table this machine actually reports and
	// then against a fixed one, so the routing assertions below do not depend on
	// what the registry happens to hold.
	if got := egressBypass(hand, bypassList); got != "" {
		t.Errorf("the machine's table leaked onto the hand-typed egress: %q", got)
	}
	if got := egressBypass(env, bypassList); got == "" {
		t.Errorf("the environment egress lost the table it came with")
	}

	const list = ".bilibili.com"
	stub := func() string { return list }
	const bili = "https://api.bilibili.com/x/web-interface/view?bvid=BV1"
	const abroad = "https://www.nicovideo.jp/watch/sm00000000"

	handInfo := verifiedInfo(hand, "Google", egressBypass(hand, stub), "", 6, 0)
	if handInfo.Bypass != "" {
		t.Errorf("hand-typed egress picked up a bypass table: %q", handInfo.Bypass)
	}
	if got := scoped(s, handInfo, bili); got.Proxy != hand.value {
		t.Errorf("#2: hand-typed proxy bypassed away for %s, became %q", bili, got.Proxy)
	}

	envInfo := verifiedInfo(env, "Google", egressBypass(env, stub), "", 6, 0)
	if envInfo.Bypass != list {
		t.Errorf("environment egress lost its table, got %q", envInfo.Bypass)
	}
	if got := scoped(s, envInfo, bili); got.Proxy != "" {
		t.Errorf("the environment egress must honour its own table for %s, kept %q", bili, got.Proxy)
	}
	if got := scoped(s, envInfo, abroad); got.Proxy != env.value {
		t.Errorf("a bypassed host must not drop the proxy for %s, got %q", abroad, got.Proxy)
	}
}

// #41: hasRoutableAddress ignored the index it was given and scanned
// net.InterfaceAddrs(), so any global address on the machine certified the
// first keyword-matching adapter — a TUN with no address of its own read as a
// working route. net.Interfaces() and ifc.Addrs() answer from the OS and
// cannot be faked, which is why the selection sits behind a seam.
func TestVPNAdapterMustOwnItsAddress(t *testing.T) {
	ifs := []net.Interface{
		{Index: 1, Name: "Wi-Fi", Flags: net.FlagUp},
		{Index: 2, Name: "tun0", Flags: net.FlagUp},
		{Index: 3, Name: "WireGuard", Flags: net.FlagUp},
		{Index: 4, Name: "tailscale0", Flags: net.FlagUp},
		{Index: 5, Name: "wintun", Flags: 0},
	}
	addrs := map[int][]net.Addr{
		1: {cidr(t, "192.168.1.20/24")},
		2: {cidr(t, "169.254.12.9/16")},
		3: {},
		4: {cidr(t, "100.64.0.5/32")},
		5: {cidr(t, "10.7.0.2/24")},
	}
	if got := chooseVPNInterface(ifs, func(ifc net.Interface) []net.Addr {
		return addrs[ifc.Index]
	}); got != "tailscale0" {
		t.Errorf("chooseVPNInterface() = %q, want the one keyword adapter holding a real address"+
			" (Wi-Fi's address must not certify tun0, and a downed wintun must not count)", got)
	}

	// The shape of the old bug: the answer depended on the machine, not on the
	// interface asked about.
	if hasRoutableAddress(nil) || hasRoutableAddress(addrs[2]) {
		t.Errorf("an interface owning no routable address was called routable")
	}
}

func TestHasRoutableAddress(t *testing.T) {
	cases := []struct {
		name  string
		addrs []net.Addr
		want  bool
	}{
		{"private ipv4", []net.Addr{cidr(t, "10.89.0.2/24")}, true},
		{"cgnat ipv4", []net.Addr{cidr(t, "100.64.0.5/32")}, true},
		{"global ipv6", []net.Addr{cidr(t, "2001:db8::5/64")}, true},
		{"loopback", []net.Addr{cidr(t, "127.0.0.1/8")}, false},
		{"ipv6 loopback", []net.Addr{cidr(t, "::1/128")}, false},
		{"apiPA", []net.Addr{cidr(t, "169.254.8.8/16")}, false},
		{"ipv6 link-local", []net.Addr{cidr(t, "fe80::1/64")}, false},
		{"mixed", []net.Addr{cidr(t, "fe80::1/64"), cidr(t, "10.7.0.2/24")}, true},
		{"none", nil, false},
		{"not an ipnet", []net.Addr{&net.IPAddr{IP: net.ParseIP("8.8.8.8")}}, false},
	}
	for _, c := range cases {
		if got := hasRoutableAddress(c.addrs); got != c.want {
			t.Errorf("%s: hasRoutableAddress(%v) = %v, want %v", c.name, c.addrs, got, c.want)
		}
	}
}

// cidr is a *net.IPNet as ifc.Addrs() reports one, keeping the interface
// address rather than the network address ParseCIDR returns.
func cidr(t *testing.T, s string) *net.IPNet {
	t.Helper()
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		t.Fatalf("bad test address %q: %v", s, err)
	}
	n.IP = ip
	return n
}

// ResetCache 同步放掉缓存的 Transport 与空闲连接：换过多次代理后缓存表不能
// 只增不减；CloseIdleConnections 不打断活跃请求。
func TestResetCacheClearsCachedTransports(t *testing.T) {
	raw := "http://127.0.0.1:18080"
	norm := config.NormalizeProxy(raw)
	first, err := transportFor(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := clientTransports.Load(norm); !ok {
		t.Fatal("transport 应已进入缓存")
	}
	ResetCache()
	if _, ok := clientTransports.Load(norm); ok {
		t.Fatal("ResetCache 后旧 transport 仍在缓存表里")
	}
	next, err := transportFor(raw)
	if err != nil || next == first {
		t.Fatalf("ResetCache 后应新建 transport：err=%v same=%v", err, next == first)
	}
	ResetCache()
}
