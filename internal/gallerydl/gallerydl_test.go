package gallerydl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
)

// 三份夹具都取自 11-21 真实 -j 输出（URL 换短样、字段名/形态原样）：
// instagram 条目是纯字符串、twitter 条目无扩展名（扩展名在 ?format= 里）、
// tweet_id 是 19 位 JSON 数字。
// 三份夹具都取自 11-21/22 真实 -j 输出（URL 换短样、字段名/形态原样）：
// 条目是三元组 [3, url, kwdict]（kwdict 带宽高/extension），tweet_id 是 19 位
// JSON 数字。11-22 的「应用里静默零条目」就是 fixture 当时按二元组手写、
// `len(pair) != 2` 闸把真实三元组全吞了——夹具形状必须对齐真机输出。
const fixtureInstagram = `[
 [2,{"category":"instagram","count":7,"fullname":"青木陽菜","post_id":"3773608817620919847",
     "post_shortcode":"DRejTnnk6Yn","username":"aoki_hina_official","date":"2025-11-25 11:14:07"}],
 [3,"https://scontent-nrt1-2.cdninstagram.com/v/t51.82787-15/586568434_1_n.jpg?stp=dst-jpg_e35_tt6&ig_cache_key=Mzc3.3-ccb7-5&oh=00_AQR&oe=6B078F14",
    {"category":"instagram","count":7,"extension":"jpg","filename":"586568434_1_n.jpg","num":1,"width":1440,"height":1919}],
 [3,"https://scontent-nrt6-1.cdninstagram.com/v/t51.82787-15/589778092_2_n.jpg?stp=dst-jpg_e35_tt6&oe=6B079890",
    {"extension":"jpg","num":2,"width":1440,"height":1918}],
 [3,"https://scontent-nrt1-1.cdninstagram.com/v/t51.82787-15/587767484_3_n.jpg?stp=dst-jpg_e35_tt6&oe=6B07668E",
    {"extension":"jpg","num":3,"width":1108,"height":1476}],
 [3,"https://scontent-nrt6-1.cdninstagram.com/v/t51.82787-15/629347504_v_n.mp4?stp=dst-mp4&oe=6B079000",
    {"extension":"mp4","num":4}]
]`

const fixtureTwitter = `[
 [2,{"author":{"date":"2021-01-25 03:14:10","id":1353541214709063680,"name":"aoki__hina",
      "nick":"青木陽菜","media_count":1751},
     "category":"twitter","content":"MyGO!!!!!活動4周年","conversation_id":2049313465358266402,
     "count":1,"date":"2026-04-29 21:18:16","tweet_id":2049313465358266402}],
 [3,"https://pbs.twimg.com/media/HHCfu7ja8AAyW7c?format=jpg&name=orig",
    {"category":"twitter","extension":"jpg","tweet_id":"2049313465358266402","width":1440,"height":1800}]
]`

const fixtureBilibili = `[
 [2,{"category":"bilibili","count":1,"date":"2026-07-13 14:37:19",
     "detail":{"basic":{"comment_id_str":"401641362","title":"observre的动态 - 哔哩哔哩","uid":"275336680"},
               "id_str":"1224559768153096199"},
     "id":"1224559768153096199","title":"qwq","username":"observre"}],
 [3,"http://i0.hdslb.com/bfs/new_dyn/c6caca7b4f0c165eef10b66f7dcdf1db275336680.png",
    {"category":"bilibili","extension":"png","id_str":"1224559768153096199","width":1080,"height":1440}]
]`

func mustParse(t *testing.T, out string) Result {
	t.Helper()
	sc, err := parseScan(out)
	if err != nil {
		t.Fatalf("parseScan：%v", err)
	}
	return sc
}

// 帖子级门槛：三种帖子放行，主页/时间线/仿冒域/视频页一律不放行。
func TestScannableGates(t *testing.T) {
	yes := []string{
		"https://www.instagram.com/p/DRejTnnk6Yn/",
		"https://www.instagram.com/p/DRejTnnk6Yn/?hl=en",
		"https://www.instagram.com/reel/AbCdEf1/",
		"https://www.instagram.com/tv/AbCdEf1/",
		"https://www.instagram.com/share/D-cmfxvVf",
		"https://www.instagram.com/aoki_hina_official/p/DRejTnnk6Yn/",
		"https://x.com/aoki__hina/status/2049313465358266402",
		"https://x.com/aoki__hina/status/2049313465358266402/photo/1",
		"https://x.com/aoki__hina/status/2049313465358266402/video/1",
		"https://twitter.com/user/statuses/123456",
		"https://x.com/i/web/status/2049313465358266402",
		"https://x.com/i/status/2049313465358266402",
		"https://mobile.twitter.com/aoki__hina/status/2049313465358266402/photo/1",
		"https://www.bilibili.com/opus/1224559768153096199",
		"https://www.bilibili.com/opus/1224559768153096199/",
		"https://www.bilibili.com/read/cv1234567",
		"https://m.bilibili.com/opus/1224559768153096199",
		"https://www.douyin.com/note/7721336434518725499",
		"https://www.douyin.com/video/7696107398611717403",
		"https://www.tiktok.com/@someone/photo/7423456789012345678",
	}
	no := []string{
		"instagram.com/p/DRejTnnk6Yn/",                              // 无 scheme：ValidateURL 那层就拦，这里也不认
		"https://www.instagram.com/aoki_hina_official/",             // 主页：整账号会倒进来
		"https://www.instagram.com/share/",                          // 缺短码
		"https://x.com/aoki__hina/media",                            // 时间线同理
		"https://x.com/i/spaces/1mdrEyrzjRKokb",                     // Space 走直播通道
		"https://x.com/aoki__hina/status/abc",                       // 推文号不是数字
		"https://www.bilibili.com/video/BV1fXsn69EFe/",              // 视频走 yt-dlp
		"https://www.bilibili.com/",                                 // 主页：11-22 审查抓到可选分组放行
		"https://www.bilibili.com/?spm_id_from=333.1007",            // 主页带 query 同理
		"https://www.tiktok.com/@someone/video/7423456789012345678", // TikTok 视频走 yt-dlp
		"https://www.tiktok.com/@someone",                           // 个人主页
		"https://www.douyin.com/user/self",                          // 抖音主页
		"https://www.douyin.com/music/7717695908791470882",          // 原声页走单音频
		"https://instagram.com.evil.example/p/DRejTnnk6Yn/",         // 仿冒域
		"https://www.instagram.com/p/DRejTnnk6Yn/../../repos/",      // 杂质路径
		"", "   ",
	}
	for _, u := range yes {
		if !Scannable(u) {
			t.Errorf("该放行：%s", u)
		}
	}
	for _, u := range no {
		if Scannable(u) {
			t.Errorf("该挡住：%s", u)
		}
	}
}

// B站动态页壳归一：t.bilibili.com/<id> 与 /dynamic/<id> 折成 opus（errorsx
// 承诺「已改为识别图片」的两类链接，门槛必须接得住——11-22 审查 P1）。
// 同族再收 Instagram 镜像域/用户名层/reels 与 X 镜像域/媒体序号。
func TestCanonicalBilibiliShells(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"https://m.bilibili.com/dynamic/123", "https://www.bilibili.com/opus/123"},
		{"https://t.bilibili.com/123abc", "https://t.bilibili.com/123abc"},
		{"https://t.bilibili.com/1224559768153096199", "https://www.bilibili.com/opus/1224559768153096199"},
		{"t.bilibili.com/1224559768153096199", "https://www.bilibili.com/opus/1224559768153096199"},
		{"https://www.bilibili.com/dynamic/1224559768153096199", "https://www.bilibili.com/opus/1224559768153096199"},
		{"https://www.bilibili.com/opus/1224559768153096199", "https://www.bilibili.com/opus/1224559768153096199"},
		{"https://www.bilibili.com/video/BV1fXsn69EFe/", "https://www.bilibili.com/video/BV1fXsn69EFe/"},
		{"https://m.bilibili.com/opus/1224559768153096199", "https://www.bilibili.com/opus/1224559768153096199"},
		{"https://www.instagram.com/p/DRejTnnk6Yn/", "https://www.instagram.com/p/DRejTnnk6Yn/"},
		{"https://instagr.am/p/DRejTnnk6Yn/", "https://www.instagram.com/p/DRejTnnk6Yn/"},
		{"https://m.instagram.com/p/DRejTnnk6Yn/", "https://www.instagram.com/p/DRejTnnk6Yn/"},
		{"https://www.instagram.com/aoki_hina_official/p/DRejTnnk6Yn/", "https://www.instagram.com/p/DRejTnnk6Yn/"},
		{"https://www.instagram.com/reels/AbCdEf1/", "https://www.instagram.com/reel/AbCdEf1/"},
		{"https://www.instagram.com/share/D-cmfxvVf", "https://www.instagram.com/share/D-cmfxvVf/"},
		{"https://mobile.twitter.com/user/status/123/photo/1", "https://x.com/user/status/123"},
		{"https://twitter.com/user/status/123?s=20", "https://x.com/user/status/123"},
		{"https://x.com/user/status/123/video/1", "https://x.com/user/status/123"},
		{"https://x.com/user/status/123/photo/2", "https://x.com/user/status/123"},
		{"https://x.com/user/statuses/123", "https://x.com/user/status/123"},
		{"https://www.x.com/user/status/123?from=share", "https://x.com/user/status/123"},
		{"https://x.com/i/web/status/123", "https://x.com/i/web/status/123"},
		{"https://twitter.com/i/web/status/123?v=1", "https://x.com/i/web/status/123"},
		{"https://www.instagram.com/aoki_hina_official/reel/AbCdEf1/?hl=en", "https://www.instagram.com/reel/AbCdEf1/"},
		{"https://www.bilibili.com/opus/123?from=share", "https://www.bilibili.com/opus/123?from=share"},
	} {
		if got := Canonical(c.in); got != c.want {
			t.Errorf("Canonical(%q) = %q，要 %q", c.in, got, c.want)
		}
	}
	// 归一后门槛必须放行（P1 的死路正断在这里）。
	for _, u := range []string{
		"https://t.bilibili.com/1224559768153096199",
		"https://www.bilibili.com/dynamic/1224559768153096199",
		"https://instagr.am/p/DRejTnnk6Yn/",
		"https://www.instagram.com/aoki_hina_official/p/DRejTnnk6Yn/",
		"https://www.instagram.com/share/D-cmfxvVf",
		"https://www.instagram.com/aoki_hina_official/reel/AbCdEf1/?hl=en",
		"https://mobile.twitter.com/user/status/123/photo/1",
		"https://x.com/user/statuses/123",
		"https://twitter.com/i/web/status/123?v=1",
		"https://www.bilibili.com/opus/123?from=share",
	} {
		if !Scannable(Canonical(u)) {
			t.Errorf("%s 归一后该过门槛（得 %q）", u, Canonical(u))
		}
	}
}

func TestInstagramPureImages(t *testing.T) {
	const pure = `[[2,{"category":"instagram","count":2}], [3,"https://cdn.example/a.jpg?sig=a",{"num":1,"extension":"jpg"}], [3,"https://cdn.example/b.jpg",{"num":2,"extension":"jpg"}]]`
	if !mustParse(t, pure).PureImages {
		t.Fatal("完整图片序列未命中")
	}
	for _, raw := range []string{
		fixtureInstagram, fixtureBilibili, fixtureTwitter, `[]`,
		strings.Replace(pure, `"count":2`, `"count":3`, 1),
		strings.Replace(pure, `"num":2`, `"num":1`, 1),
		strings.Replace(pure, `b.jpg`, `b.mp4`, 1),
		strings.Replace(pure, `"extension":"jpg"`, `"extension":"mp4"`, 1),
		strings.Replace(pure, `"num":1`, `"num":1,"is_video":true`, 1),
		strings.Replace(pure, `"num":1`, `"num":1,"media_type":2`, 1),
		strings.Replace(pure, `"extension":"jpg"`, `"unknown":true`, 1),
	} {
		if mustParse(t, raw).PureImages {
			t.Errorf("不能判为纯图：%s", raw)
		}
	}
	tempRoot(t)
	old := runJSON
	t.Cleanup(func() { runJSON = old })
	runJSON = func(context.Context, string, []string, []string, time.Duration) (string, string, int) {
		return pure, "[instagram][error] incomplete", 1
	}
	sc, err := Scan("https://instagram.com/p/abc/", config.Settings{})
	if err != nil || sc.PureImages || len(sc.Items) != 2 {
		t.Fatalf("不完整扫描：%+v %v", sc, err)
	}
}

// 预扫超时但 stdout 已有可用清单时，要把清单交回给上层复用，同时禁止标成
// 纯图（输出不完整，不能跳过视频探测）。
func TestScanContextKeepsItemsOnDeadline(t *testing.T) {
	tempRoot(t)
	oldRun, oldFT := runJSON, forTarget
	t.Cleanup(func() { runJSON, forTarget = oldRun, oldFT })
	forTarget = func(config.Settings, string) config.Settings { return config.Settings{} }
	const pure = `[[2,{"category":"instagram","count":2}], [3,"https://cdn.example/a.jpg?sig=a",{"num":1,"extension":"jpg"}], [3,"https://cdn.example/b.jpg",{"num":2,"extension":"jpg"}]]`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	runJSON = func(ctx context.Context, _ string, _ []string, _ []string, _ time.Duration) (string, string, int) {
		<-ctx.Done()
		return pure, "", 124
	}
	sc, err := ScanContext(ctx, "https://instagram.com/p/abc/", config.Settings{})
	if err != context.DeadlineExceeded || len(sc.Items) != 2 || sc.PureImages {
		t.Fatalf("超时该保留清单但禁止纯图判定：%+v err=%v", sc, err)
	}
}

func TestParseScanInstagram(t *testing.T) {
	sc := mustParse(t, fixtureInstagram)
	if sc.Title != "aoki_hina_official · DRejTnnk6Yn" {
		t.Errorf("标题拼错：%q", sc.Title)
	}
	if len(sc.Items) != 3 {
		t.Errorf("3 图 1 视频，图该剩 3：%d", len(sc.Items))
	}
	if !strings.HasPrefix(sc.Items[0].URL, "https://scontent-nrt1-2.cdninstagram.com/") {
		t.Errorf("首条直链不对：%s", sc.Items[0].URL)
	}
	if sc.Items[0].Width != 1440 || sc.Items[0].Height != 1919 {
		t.Errorf("kwdict 宽高该跟着条目走：%+v", sc.Items[0])
	}
}

// tweet_id 是 19 位 JSON 数字：float64 会截断成 …6400，json.Number 必须保住 …6402。
// X 条目没有 .jpg 后缀（扩展名在 ?format=），不许被当视频滤掉。
func TestParseScanTwitter(t *testing.T) {
	sc := mustParse(t, fixtureTwitter)
	if sc.Title != "青木陽菜 · 2049313465358266402" {
		t.Errorf("标题拼错（id 精度或 who 取位）：%q", sc.Title)
	}
	if len(sc.Items) != 1 || !strings.Contains(sc.Items[0].URL, "pbs.twimg.com/media/") {
		t.Errorf("X 无扩展名图片直链该保留：%v", sc.Items)
	}
	if sc.Items[0].Width != 1440 || sc.Items[0].Height != 1800 {
		t.Errorf("X 的 kwdict 宽高该取到：%+v", sc.Items[0])
	}
}

func TestParseScanBilibili(t *testing.T) {
	sc := mustParse(t, fixtureBilibili)
	if sc.Title != "observre · 1224559768153096199" {
		t.Errorf("标题拼错：%q", sc.Title)
	}
	if len(sc.Items) != 1 || !strings.HasSuffix(sc.Items[0].URL, ".png") {
		t.Errorf("opus 直链不对：%v", sc.Items)
	}
	if sc.Items[0].Width != 1080 || sc.Items[0].Height != 1440 {
		t.Errorf("B站的 kwdict 宽高该取到：%+v", sc.Items[0])
	}
}

// 格式允许 [url, 键值] 二元组：也只取 URL。
func TestParseScanTupleItems(t *testing.T) {
	out := `[[2,{"tweet_id":"42","username":"u"}],[3,["https://pbs.twimg.com/media/abc?format=jpg&name=orig",{"width":1080}]]]`
	sc := mustParse(t, out)
	if len(sc.Items) != 1 || sc.Items[0].URL != "https://pbs.twimg.com/media/abc?format=jpg&name=orig" {
		t.Errorf("二元组条目没取到 URL：%v", sc.Items)
	}
}

func TestParseScanRejectsGarbage(t *testing.T) {
	if _, err := parseScan(""); err == nil {
		t.Error("空输出不该解析成功")
	}
	if _, err := parseScan("[instagram][error] HTTP redirect to login page"); err == nil {
		t.Error("stderr 文本不该解析成功")
	}
}

func TestBuildTitleFallbacks(t *testing.T) {
	if got := buildTitle("", "", "observre的动态 - 哔哩哔哩"); got != "observre的动态 - 哔哩哔哩" {
		t.Errorf("无 who/id 该退到页面标题：%q", got)
	}
	if got := buildTitle("", "", ""); got != "未命名" {
		t.Errorf("全空该是未命名：%q", got)
	}
	if got := buildTitle("observre", "", ""); got != "observre" {
		t.Errorf("只有 who 就只给 who：%q", got)
	}
}

func TestThumbURL(t *testing.T) {
	const orig = "https://pbs.twimg.com/media/HHCfu7ja8AAyW7c?format=jpg&name=orig"
	want := "https://pbs.twimg.com/media/HHCfu7ja8AAyW7c?format=jpg&name=small"
	if got := ThumbURL(orig); got != want {
		t.Errorf("X 预览该换 small：%s", got)
	}
	if got := ThumbURL(want); got != want {
		t.Errorf("已是 small 不该再动：%s", got)
	}
	const signed = "https://scontent-nrt1-2.cdninstagram.com/v/t51.82787-15/x.jpg?stp=dst-jpg_e35_tt6&oh=00_AQR"
	if got := ThumbURL(signed); got != signed {
		t.Errorf("Instagram 签名 URL 一个字符都不能动：%s", got)
	}
}

// 临时根：config.Root 指到沙箱，bin/ 里放一个占位 exe 供 Exe() 命中。
func tempRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "bin", "gallery-dl.exe"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	return dir
}

// Scan 的接缝用桩：记下参数与环境，按需回夹具。三个场景一条测完：
// 1) 海外帖（AutoProxy）走 --proxy，环境变量保留；2) 境内帖判直连，环境里
// 六个代理变量全剥（gallery-dl 的 --proxy "" 压不住 env，只能剥）；3) 便携性
// 参数（--config-ignore + cache 指进项目）与站点 cookies 一定在。
func TestScanProxySplitAndArgs(t *testing.T) {
	tempRoot(t)
	var gotArgs []string
	var gotEnv []string
	saved := runJSON
	runJSON = func(_ context.Context, exe string, args []string, env []string, timeout time.Duration) (string, string, int) {
		gotArgs = args
		gotEnv = env
		return fixtureInstagram, "", 0
	}
	t.Cleanup(func() { runJSON = saved })

	// cookies 文件就位（SiteOf(instagram) → instagram.txt）。
	if err := os.MkdirAll(filepath.Join(config.Root, "data", "cookies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.Root, "data", "cookies", "instagram.txt"), []byte("#N\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	proxySettings := config.Settings{Proxy: "socks5://127.0.0.1:7897", AutoProxy: true}

	// forTarget 全程换桩：出口选路（Detect 真网探测）归 proxy 包测；这里只测
	// Scan 自己拥有的东西——构参、socks→http 换形、cookies、env 剥离。11-22
	// 教训：真探一走，离线/慢网环境整条测试跟着抖（20s 探测超时→空出口）。
	savedFT := forTarget
	t.Cleanup(func() { forTarget = savedFT })

	// 1) 海外帖：ForTarget 选出的出口非空 → --proxy 显式带上（换 http 形态），
	//    ALL_PROXY 注入保留（命令行优先级更高）。
	forTarget = func(sc config.Settings, target string) config.Settings {
		return config.Settings{Proxy: "socks5://127.0.0.1:7897"}
	}
	if _, err := Scan("https://www.instagram.com/p/DRejTnnk6Yn/", proxySettings); err != nil {
		t.Fatalf("海外扫描：%v", err)
	}
	joined := strings.Join(gotArgs, "\x00")
	// socks5:// 已换 http:// 形态（gallery-dl 无 PySocks，socks 形态 45s 挂死——gdlProxyScheme）
	if !strings.Contains(strings.Join(gotArgs, "\x00"), "--proxy\x00http://127.0.0.1:7897") {
		t.Errorf("海外帖该显式带 --proxy（socks 已换 http 形态）：%v", gotArgs)
	}
	if !strings.Contains(joined, "--cookies\x00"+filepath.Join(config.Root, "data", "cookies", "instagram.txt")) {
		t.Errorf("站点 cookies 该随 --cookies 传：%v", gotArgs)
	}
	assertEnvHas(t, gotEnv, "ALL_PROXY=socks5://127.0.0.1:7897")

	// 1b) auto=false + 手填代理（「就照我填的来」）：同样显式 --proxy。
	if _, err := Scan("https://x.com/aoki__hina/status/2049313465358266402",
		config.Settings{Proxy: "socks5://127.0.0.1:7897", AutoProxy: false}); err != nil {
		t.Fatalf("手填代理扫描：%v", err)
	}
	if !strings.Contains(strings.Join(gotArgs, "\x00"), "--proxy\x00http://127.0.0.1:7897") {
		t.Errorf("手填代理该显式传 --proxy（socks 已换 http 形态）：%v", gotArgs)
	}

	// 2) 直连帖（resolved.Proxy 为空）：不许有 --proxy，六个代理变量一个不许
	//    剩。ForTarget 换桩返回空出口——境内直连的判定本身归 proxy 包测（11-22
	//    审查：这条原来真打 api.bilibili.com，离线必炸）；gallerydl 只对自己
	//    拥有的「空出口 → 剥环境」负责。
	forTarget = func(sc config.Settings, target string) config.Settings {
		return config.Settings{}
	}
	if _, err := Scan("https://www.bilibili.com/opus/1224559768153096199", proxySettings); err != nil {
		t.Fatalf("直连扫描：%v", err)
	}
	joined = strings.Join(gotArgs, "\x00")
	if strings.Contains(joined, "--proxy") {
		t.Errorf("直连帖不该有 --proxy：%v", gotArgs)
	}
	for _, kv := range gotEnv {
		up := strings.ToUpper(kv)
		if strings.HasPrefix(up, "HTTP_PROXY=") || strings.HasPrefix(up, "HTTPS_PROXY=") || strings.HasPrefix(up, "ALL_PROXY=") {
			t.Errorf("直连环境残留代理变量：%s", kv)
		}
	}

	// 3) AutoProxy=false（就照我填的来）：没填代理 = 真直连，同样剥干净。
	if _, err := Scan("https://www.instagram.com/p/DRejTnnk6Yn/", config.Settings{AutoProxy: false}); err != nil {
		t.Fatalf("手填直连扫描：%v", err)
	}
	if strings.Contains(strings.Join(gotArgs, "\x00"), "--proxy") {
		t.Errorf("没填代理不该有 --proxy：%v", gotArgs)
	}

	// 4) 便携性参数永远在：不读默认配置，缓存指进 data\cache。
	for _, want := range []string{"--config-ignore", "--cache-file", "gallerydl.sqlite3"} {
		if !strings.Contains(strings.Join(gotArgs, "\x00"), want) {
			t.Errorf("缺便携性参数 %s：%v", want, gotArgs)
		}
	}
}

// 12-11 全修：--proxy 用 ForTarget 选出的 resolved，env 也必须用同一个
// resolved。原先 env 按原始 settings 注入的是全局代理，AutoProxy 给这条帖
// 选出另一条出口时，命令行走 A、环境变量走 B —— 两个出口的 IP 与登录态
// 不一致，属于 11-17 事故的同族形状。
func TestScanEnvUsesResolvedEgress(t *testing.T) {
	tempRoot(t)
	var gotArgs, gotEnv []string
	saved := runJSON
	runJSON = func(_ context.Context, exe string, args []string, env []string, timeout time.Duration) (string, string, int) {
		gotArgs, gotEnv = args, env
		return fixtureInstagram, "", 0
	}
	t.Cleanup(func() { runJSON = saved })
	savedFT := forTarget
	t.Cleanup(func() { forTarget = savedFT })
	forTarget = func(sc config.Settings, target string) config.Settings {
		return config.Settings{Proxy: "http://127.0.0.1:8080"}
	}
	global := config.Settings{Proxy: "socks5://127.0.0.1:7897", AutoProxy: true}
	if _, err := Scan("https://www.instagram.com/p/DRejTnnk6Yn/", global); err != nil {
		t.Fatalf("扫描：%v", err)
	}
	if !strings.Contains(strings.Join(gotArgs, "\x00"), "--proxy\x00http://127.0.0.1:8080") {
		t.Errorf("命令行该走 resolved 出口：%v", gotArgs)
	}
	assertEnvHas(t, gotEnv, "HTTP_PROXY=http://127.0.0.1:8080")
	for _, kv := range gotEnv {
		if strings.Contains(kv, "127.0.0.1:7897") {
			t.Errorf("环境里残留全局代理，与 --proxy 不是同一个出口：%s", kv)
		}
	}
}

// 直连的定义是「一个代理都不许沾」，NO_PROXY 也算：宿主里一条 NO_PROXY=*
// 会让注入的代理被 urllib 按域名悄悄绕开。大小写拼写由 Upper 统一。
func TestStripProxyEnvDropsNoProxy(t *testing.T) {
	in := []string{
		"PATH=x", "no_proxy=*", "HTTP_PROXY=http://a", "all_proxy=socks5://b", "PYTHONUTF8=1",
	}
	got := stripProxyEnv(in)
	if len(got) != 2 {
		t.Fatalf("只该剩下 PATH 与 PYTHONUTF8：%v", got)
	}
	for _, kv := range got {
		up := strings.ToUpper(kv)
		if strings.HasPrefix(up, "NO_PROXY=") || strings.HasPrefix(up, "ALL_PROXY=") || strings.HasPrefix(up, "HTTP_PROXY=") {
			t.Errorf("残留代理变量：%s", kv)
		}
	}
}

// 失败要带人话：stdout 没 JSON 时，错误从 stderr 的最后一条非空行取，
// [instagram][error] 这类标签剥掉；cookie 过期这条最常见的死法换能动手的话术。
func TestScanSurfacesStderr(t *testing.T) {
	tempRoot(t)
	saved := runJSON
	runJSON = func(_ context.Context, exe string, args []string, env []string, timeout time.Duration) (string, string, int) {
		return "", "[instagram][error] HTTP redirect to login page", 0
	}
	t.Cleanup(func() { runJSON = saved })
	_, err := Scan("https://www.instagram.com/p/DRejTnnk6Yn/", config.Settings{})
	if err == nil || !strings.Contains(err.Error(), "登录态失效") || !strings.Contains(err.Error(), "cookies") {
		t.Errorf("登录失效该给能动手的话术：%v", err)
	}

	// 非 cookie 死法（如链接失效）原样透传 stderr，不套模板；退出码不进 UI
	// （错误卡纪律），话头就是结论。
	runJSON = func(_ context.Context, exe string, args []string, env []string, timeout time.Duration) (string, string, int) {
		return "", "[instagram][error] NotFoundError: Requested user could not be found", 0
	}
	_, err = Scan("https://www.instagram.com/p/DRejTnnk6Yn/", config.Settings{})
	if err == nil || !strings.Contains(err.Error(), "Requested user could not be found") {
		t.Errorf("其余死法该原样透传：%v", err)
	}

	// 超时一律 124（与 proc.RunQuiet 同口径），话术给能动手的。
	runJSON = func(_ context.Context, exe string, args []string, env []string, timeout time.Duration) (string, string, int) {
		return "", "", 124
	}
	_, err = Scan("https://www.instagram.com/p/DRejTnnk6Yn/", config.Settings{})
	if err == nil || !strings.Contains(err.Error(), "45 秒没返回结果") {
		t.Errorf("超时该给 124 话术：%v", err)
	}

	// 有码没话头：码留在错误里（此刻它就是唯一线索），日志另有记录。
	runJSON = func(_ context.Context, exe string, args []string, env []string, timeout time.Duration) (string, string, int) {
		return "", "", 1
	}
	_, err = Scan("https://www.instagram.com/p/DRejTnnk6Yn/", config.Settings{})
	if err == nil || !strings.Contains(err.Error(), "退出码 1") {
		t.Errorf("无话头时该报退出码：%v", err)
	}
}

// socks 全家族换 http 形态；http 原样过（gallery-dl 无 PySocks，socks 形态挂死）。
func TestGdlProxyScheme(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"socks5://127.0.0.1:7897", "http://127.0.0.1:7897"},
		{"socks5h://127.0.0.1:7897", "http://127.0.0.1:7897"},
		{"socks4a://127.0.0.1:1080", "http://127.0.0.1:1080"},
		{"socks4://127.0.0.1:1080", "http://127.0.0.1:1080"},
		{"socks://127.0.0.1:7897", "http://127.0.0.1:7897"},
		{"http://127.0.0.1:7897", "http://127.0.0.1:7897"},
	} {
		if got := gdlProxyScheme(c.in); got != c.want {
			t.Errorf("gdlProxyScheme(%q) = %q，要 %q", c.in, got, c.want)
		}
	}
}

func assertEnvHas(t *testing.T, env []string, want string) {
	t.Helper()
	for _, kv := range env {
		if kv == want {
			return
		}
	}
	t.Errorf("环境里缺 %s", want)
}
