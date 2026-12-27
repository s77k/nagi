package tiktok

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// livePage 是一份结构完整的直播间页面（含 <script id="SIGI_STATE">）。
//
// 里面的 emphasis：
//   - origin 档的地址不带 query（以 .m3u8 / .flv 结尾），用来验 "?codec=" 那条分支；
//   - hd 与 sd 故意给同一个码率，用来验排序的次要关键字是分辨率；
//   - ld 只给 flv，验"退回 flv"；
//   - ao 的 sdk_params 是坏 JSON，验它不会连累整张表；
//   - empty 两个地址都空，验它被跳过；
//   - hd 的地址里 & 是 \u0026 转义写法（TikTok 的习惯），验它被正确还原。
const wantOrder = "origin,uhd,hd,sd,ld,ao"

// readFixture 读 testdata 里的直播间页面。
func readFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/live_page.html")
	if err != nil {
		t.Fatalf("读 fixture 失败：%v", err)
	}
	return string(raw)
}

func mustParse(t *testing.T, page string) *LiveInfo {
	t.Helper()
	state, ok := extractState(page)
	if !ok {
		t.Fatal("fixture 里抠不出 SIGI_STATE")
	}
	info, err := parseRoom(state)
	if err != nil {
		t.Fatalf("parseRoom: %v", err)
	}
	return info
}

func TestParseRoomFixture(t *testing.T) {
	info := mustParse(t, readFixture(t))

	if got, want := info.Anchor, "Pearl-pearlgaga88"; got != want {
		t.Errorf("主播名 = %q，期望 %q", got, want)
	}
	if !info.IsLive {
		t.Fatal("status=2 应当判为正在播")
	}
	if got, want := info.Title, "晚间闲聊 Night Chat"; got != want {
		t.Errorf("标题 = %q，期望 %q", got, want)
	}

	var names []string
	for _, s := range info.Streams {
		names = append(names, s.Quality)
	}
	if got := strings.Join(names, ","); got != wantOrder {
		t.Fatalf("画质顺序 = %q，期望 %q", got, wantOrder)
	}

	by := map[string]Stream{}
	for _, s := range info.Streams {
		by[s.Quality] = s
	}

	// 以 .m3u8 结尾、没有 query 的地址要用 ?codec=。
	if got := by["origin"].URL; !strings.HasSuffix(got, "/index.m3u8?codec=h264") {
		t.Errorf("origin 地址 = %q，期望以 ?codec=h264 结尾", got)
	}
	if got := by["origin"].Protocol; got != "hls" {
		t.Errorf("origin 协议 = %q，期望 hls", got)
	}
	if got := by["origin"].Bitrate; got != 4000 {
		t.Errorf("origin 码率 = %d，期望 4000", got)
	}
	if got := by["origin"].Resolution; got != "1920x1080" {
		t.Errorf("origin 分辨率 = %q，期望 1920x1080", got)
	}

	// 已经有 query 的地址要用 &codec=，并且 \u0026 要还原成 &。
	want := "https://pull-hls-l11.bytepluscdn.com/stage/stream-1234567890abcdef/hd/index.m3u8?expire=1730000000&sign=bbb222&codec=h264"
	if got := by["hd"].URL; got != want {
		t.Errorf("hd 地址 =\n  %q\n期望\n  %q", got, want)
	}

	// 只给了 flv 的档位要退回 flv，同样按 "有 query 用 &" 拼参数。
	if got := by["ld"].Protocol; got != "flv" {
		t.Errorf("ld 协议 = %q，期望 flv", got)
	}
	if got := by["ld"].URL; !strings.Contains(got, "/index.flv?expire=1730000000&sign=ddd444&codec=h264") {
		t.Errorf("ld 地址 = %q，缺 &codec=h264", got)
	}

	// 码率相同的两档，宽的排前面。
	if got := by["hd"].Resolution + " > " + by["sd"].Resolution; got != "960x540 > 640x360" {
		t.Errorf("同码率排序用例变形了：%s", got)
	}

	// 每一档都要真的带上 codec 参数，两种拼法都算。
	// ⚠ 排除 ao：它的 sdk_params 在 fixture 里是坏的（下面专门断言"地址仍在、
	// 只是没有码率/分辨率"），坏档解析不出 VCodec，不该有 codec 参数。
	for _, s := range info.Streams {
		if s.Quality == "ao" {
			continue
		}
		if !strings.Contains(s.URL, "?codec=") && !strings.Contains(s.URL, "&codec=") {
			t.Errorf("%s 档的地址没有 codec 参数：%s", s.Quality, s.URL)
		}
	}

	// sdk_params 坏掉那一档：地址仍在，只是没有码率/分辨率信息。
	if got := by["ao"].URL; got == "" {
		t.Error("ao 档的 sdk_params 坏 JSON 害得这一档被丢掉了")
	}
	if got := by["ao"].Resolution; got != "" {
		t.Errorf("ao 档分辨率 = %q，期望空", got)
	}
	if _, bad := by["empty"]; bad {
		t.Error("两个地址都空的 empty 档不该出现在结果里")
	}
}

func TestParseRoomNotLive(t *testing.T) {
	// status 从 2 改成 4 = 房间存在、没在播。
	page := strings.ReplaceAll(readFixture(t), `"status":2`, `"status":4`)
	info := mustParse(t, page)
	if info.IsLive {
		t.Fatal("status=4 不该判为在播")
	}
	if len(info.Streams) != 0 {
		t.Errorf("没在播时不该有流：%v", info.Streams)
	}
	if info.Anchor != "Pearl-pearlgaga88" {
		t.Errorf("没在播时主播名也该带上，实际 %q", info.Anchor)
	}
}

func TestParseRoomNoRoom(t *testing.T) {
	page := `<html><body><script id="SIGI_STATE" type="application/json">{"ItemModule":{}}</script></body></html>`
	state, ok := extractState(page)
	if !ok {
		t.Fatal("抠不出 SIGI_STATE")
	}
	if _, err := parseRoom(state); err == nil {
		t.Fatal("页面里没有直播间信息时应当报错，而不是当成没在播")
	}
}

func TestGeoBlockNotice(t *testing.T) {
	page := `<!DOCTYPE html><html><body><div class="container"><p>
	We regret to inform you that we have discontinued operating TikTok in this region.
	</p></div></body></html>`
	sentence, blocked := geoNotice(page)
	if !blocked {
		t.Fatal("地区封锁页没被认出来")
	}
	if want := "We regret to inform you that we have discontinued operating TikTok in this region."; sentence != want {
		t.Errorf("抠出的句子 = %q，期望 %q", sentence, want)
	}
	err := geoBlockErr(sentence)
	if !errors.Is(err, ErrGeoBlock) {
		t.Errorf("错误没有包 ErrGeoBlock：%v", err)
	}
	if !strings.Contains(err.Error(), "换一个地区的节点") {
		t.Errorf("错误里没有给该怎么办：%v", err)
	}
	if !strings.Contains(err.Error(), "discontinued operating TikTok") {
		t.Errorf("错误里没有带上页面原话：%v", err)
	}
}

func TestGeoBlockNoticeOnlyMarker(t *testing.T) {
	// 文案被包在不是 <p> 的标签里时照样要认出来（判据是那句话本身）。
	page := `<div>We regret to inform you that we have discontinued operating TikTok here.</div>`
	if _, blocked := geoNotice(page); !blocked {
		t.Fatal("换了外层标签就不认了")
	}
	if _, blocked := geoNotice(readFixture(t)); blocked {
		t.Fatal("正常的直播页面被误判成地区封锁")
	}
}

func TestRoomURLOf(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://www.tiktok.com/@pearlgaga88/live", "https://www.tiktok.com/@pearlgaga88/live"},
		{"https://www.tiktok.com/@pearlgaga88", "https://www.tiktok.com/@pearlgaga88/live"},
		{"https://www.tiktok.com/@pearlgaga88/live?is_copy_url=0", "https://www.tiktok.com/@pearlgaga88/live"},
		{"www.tiktok.com/@pearlgaga88/live", "https://www.tiktok.com/@pearlgaga88/live"},
		{"https://vm.tiktok.com/ZS6xxxxx/", "https://vm.tiktok.com/ZS6xxxxx/"}, // 短链原样发出去
	}
	for _, c := range cases {
		got, err := roomURLOf(c.in)
		if err != nil {
			t.Errorf("%s：%v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("roomURLOf(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
	if _, err := roomURLOf("https://www.youtube.com/@x/live"); err == nil {
		t.Fatal("非 TikTok 链接应当被挡住")
	}
}

func TestAppendCodec(t *testing.T) {
	cases := []struct{ url, codec, want string }{
		{"https://a/index.m3u8", "h264", "https://a/index.m3u8?codec=h264"},
		{"https://a/index.flv", "h265", "https://a/index.flv?codec=h265"},
		{"https://a/index.m3u8?x=1", "h264", "https://a/index.m3u8?x=1&codec=h264"},
		{"https://a/live/720/stream-1", "h264", "https://a/live/720/stream-1&codec=h264"},
		{"https://a/index.m3u8", "", "https://a/index.m3u8"},
	}
	for _, c := range cases {
		if got := appendCodec(c.url, c.codec); got != c.want {
			t.Errorf("appendCodec(%q,%q) = %q，期望 %q", c.url, c.codec, got, c.want)
		}
	}
}

func TestUnreachableErr(t *testing.T) {
	if err := unreachableErr(200, "boom"); !errors.Is(err, ErrUnreachable) {
		t.Errorf("取不到 SIGI_STATE 应当归类为 ErrUnreachable，实际 %v", err)
	}
	if err := unreachableErr(403, ""); !strings.Contains(err.Error(), "cookies.txt") {
		t.Errorf("403 应当提示换 cookie，实际 %v", err)
	}
	if err := unreachableErr(200, "UNEXPECTED_EOF_WHILE_READING"); !strings.Contains(err.Error(), "TLS") {
		t.Errorf("EOF 标记应当指向代理节点，实际 %v", err)
	}
}

// TestClientDisablesHTTP2 钉住"对 TikTok 只走 HTTP/1.1"这一条：参考项目显式关掉
// http2（部分代理节点在 h2 下会被掐），本包靠 TLSNextProto 空 map 实现。这个测试
// 里顺手跑一个对照组 —— 只断言看起来不nt不准的祈祷式测试会把人也骗过去。
func TestClientDisablesHTTP2(t *testing.T) {
	var got atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Proto)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	// httptest 暴露的是 *tls.Config 字段，不是方法。让服务端同时支持 h2 与
	// http/1.1，才能真正验证我们的客户端「即使对面肯给 h2 也不走 h2」。
	srv.TLS.NextProtos = []string{"h2", "http/1.1"}

	negotiate := func(c *http.Client) string {
		got.Store("")
		resp, err := c.Get(srv.URL)
		if err != nil {
			t.Fatalf("请求失败：%v", err)
		}
		resp.Body.Close()
		v, _ := got.Load().(string)
		return v
	}

	client, err := newClient("")
	if err != nil {
		t.Fatalf("newClient：%v", err)
	}
	tr := client.Transport.(*http.Transport)
	// httptest 用的是自签证书，这里只能临时放宽验证 —— 放宽的是"信不信这张证书"，
	// 不影响 nextProto 的选择，所以这条断言依然有效。
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	if p := negotiate(client); p != "HTTP/1.1" {
		t.Errorf("本包的客户端用了 %s，期望 HTTP/1.1", p)
	}

	// 对照组：默认的 https transport 在同一台服务器上应当协商出 h2 —— 证明这台测试
	// 服务器确实支持 http/2，上面那条断言不是白拿的。
	// ⚠ 必须显式 ForceAttemptHTTP2：手工 new 出来的 http.Transport 默认**不开**
	// HTTP/2（这个字段是 false），所以它会走 1.1，对照就白做了 —— 那样上面那条
	// "本包客户端走 1.1" 的断言等于没验证任何东西（对面本来就没给 h2）。
	plain := &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2: true,
	}}
	if p := negotiate(plain); p != "HTTP/2.0" {
		t.Errorf("对照组拿到 %s，期望 HTTP/2.0 —— 这条测试的前提不成立，上面的断言不可信", p)
	}
}

func TestNewClientProxy(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:7890", "https://127.0.0.1:7890",
		"socks5://127.0.0.1:7897", "socks5h://127.0.0.1:7897", "127.0.0.1:7890"} {
		if _, err := newClient(raw); err != nil {
			t.Errorf("newClient(%q)：%v", raw, err)
		}
	}
	for _, raw := range []string{"socks4://127.0.0.1:1080", "ftp://127.0.0.1:21"} {
		if _, err := newClient(raw); err == nil {
			t.Errorf("newClient(%q) 应当报错", raw)
		}
	}
}

// TestGetSendsUamapIdentity 钉住 get() 真的发到电线上的那两个身份头。
//
// 为什么要单独有这一条：本包以前自己硬编码这两串，这一轮改成从 internal/uamap 取
// （Desktop("tiktok") / AcceptLanguage("tiktok")）。"只是搬个家、值逐字节不变"这句
// 话，只有对着真请求才成立 —— 所以期望值写回**字面量**，而不是写
// uamap.Desktop("tiktok")：拿 A 去验 B，两处一起改就什么都发现不了。uamap 那边
// 有它自己钉住同一串字面量的测试（internal/uamap/uamap_test.go），两头都动不了。
//
// ⚠ 换 UA 的后果不是报错，是换一种版面：TikTok 认 Firefox/124，移动端 UA 会被人
// 打到 App 引导页，SIGI_STATE 抠不出来，用户看到的是一句"取不到直播间信息"。
//
// 打到的是 httptest 起在 127.0.0.1 上的本地服务器（与上面 TestClientDisablesHTTP2
// 同一个路子），不碰真实网络、不碰 tiktok.com，所以这条**不是**靠网络运气跑的测试。
// 这里也没有用假 RoundTripper 造一个"看起来发过了"的 transport：那样验的是我们的
// 桩，而不是 get() 里那两行 Header.Set。
func TestGetSendsUamapIdentity(t *testing.T) {
	const wantUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:124.0) Gecko/20100101 Firefox/124.0"
	const wantLang = "en-US,en;q=0.9"

	var mu sync.Mutex
	var seen http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.Header.Clone()
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client, err := newClient("")
	if err != nil {
		t.Fatalf("newClient：%v", err)
	}
	body, code, err := get(context.Background(), client, srv.URL+"/@pearlgaga88/live", "")
	if err != nil {
		t.Fatalf("get：HTTP %d，%v（体 %q）", code, err, body)
	}

	mu.Lock()
	gotUA, gotLang := seen.Get("User-Agent"), seen.Get("Accept-Language")
	mu.Unlock()

	if gotUA != wantUA {
		t.Errorf("发出去的 User-Agent =\n  %q\n期望（TikTok 原来那串）\n  %q", gotUA, wantUA)
	}
	if gotLang != wantLang {
		t.Errorf("发出去的 Accept-Language = %q，期望 %q", gotLang, wantLang)
	}
}
