// Package ytdlp builds invocations, probes metadata and judges whether a live
// replay is actually complete.
package ytdlp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"nagi/internal/bilibili"
	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/errorsx"
	"nagi/internal/gating"
	"nagi/internal/model"
	"nagi/internal/proc"
	"nagi/internal/proxy"
	"nagi/internal/textutil"
	"nagi/internal/uamap"
)

// Preset is one quality choice shown in the UI.
type Preset struct {
	Key      string
	Label    string
	Selector string
}

// Presets keeps the display order stable.
var Presets = []Preset{
	{"best", "最佳画质", "bv*+ba/b"},
	{"balanced", "720p 均衡", "bv*[height<=720]+ba/b[height<=720]/bv*+ba/b"},
	{"compact", "480p 省空间", "bv*[height<=480]+ba/b[height<=480]/bv*+ba/b"},
	{"audio", "仅音频", "ba/b"},
}

// PresetByKey resolves a preset name, falling back to balanced.
func PresetByKey(key string) Preset {
	for _, p := range Presets {
		if p.Key == key {
			return p
		}
	}
	// h1080 & friends come from PresetsFor, i.e. heights the probe actually saw.
	if strings.HasPrefix(key, "h") {
		if h, err := strconv.Atoi(key[1:]); err == nil && h > 0 {
			return HeightPreset(h)
		}
	}
	return Presets[1]
}

// compatBest 是 X / YouTube 的「最佳」档：优先 H.264 画面 + AAC 声音。
//
// 参考项目（X-video-downloader）的默认做法就是这个组合。原因不在画质，而在
// 打开率：YouTube 的 4K 往往只有 AV1 / VP9，音频常常只有 Opus，合进 mp4 后
// Windows 自带播放器和不少剪辑软件直接打不开。H.264 + AAC 是各处都认的组合，
// 1080p 也是 YouTube 上 H.264 能给到的最高一档。显式高度档（2160p 等）仍然
// 走原来的最高画质选择，想要 4K 仍然是一键之遥。
const compatBest = "bv*[vcodec^=avc][acodec=none]+ba[acodec^=mp4a]/bv*[vcodec^=avc][acodec=none]+ba/bv*+ba/b"

func compatSite(site string) bool { return site == "youtube" || site == "twitter" }

// isH264 accepts both yt-dlp's `avc1.…` and extractors that spell out h264.
func isH264(codec string) bool {
	c := strings.ToLower(codec)
	return strings.HasPrefix(c, "avc") || strings.Contains(c, "h264")
}

// compatHeight is the highest video-only H.264 height that has an audio-only
// track to pair with. Zero means this source has no compatible pair, and the
// caller must keep the plain best-quality selector.
func compatHeight(formats []model.Format) int {
	hasAudio := false
	for _, f := range formats {
		if f.Kind == "audio" {
			hasAudio = true
			break
		}
	}
	if !hasAudio {
		return 0
	}
	best := 0
	for _, f := range formats {
		if f.Kind == "video" && f.Height > best && isH264(f.VCodec) {
			best = f.Height
		}
	}
	return best
}

// PresetFor resolves a preset for one site. Only X / YouTube VOD's "best"
// changes: it means "best compatible pair" there, matching the reference
// downloader. Live streams must keep the old selector — YouTube live has
// muxed HLS formats, and forcing video-only + audio-only would drag back the
// sequential-download problem that loses the audio (the niconico lesson, §7.1).
func PresetFor(site, key string, live bool) Preset {
	if key == "best" && !live && compatSite(site) {
		return Preset{Key: "best", Label: "最佳", Selector: compatBest}
	}
	return PresetByKey(key)
}

// pcdnFilter 避开 B站 的 PCDN 节点。参考 BililiveRecorder
// （RecordTaskBase.cs:361-366，GPL-3.0，只借思路）：它把 host 含 `.mcdn.` 的
// url_info 整批剔掉再随机选一个，注释里给的样例是
// `xy0x0x0x0xy.mcdn.bilivideo.cn:486` —— **PCDN 是家宽上行、走非标端口**，
// 拒连与超时高发。yt-dlp 一般取排序后的第一个，不会主动躲开它。
//
// 实测（10-31，房间 23805029）：yt-dlp 的 BiliLive 把每个 host 各暴露成一个
// format（`ultra_high_res-0..7`，4 个 https/FLV + 4 个 m3u8），所以按 url 过滤
// 是有抓手的；`-f "b[url!*=.mcdn.]"` 与接在 `bv*+ba/b` 上都验过能用。
const pcdnFilter = "[url!*=.mcdn.]"

// fmp4Filter 排除 fmp4 容器。这版 yt-dlp 对它直接拒绝下载（"extracted
// extension is unusual"，10-31 房间 6 实测），而 B站 直播的 fmp4 档常与 flv
// 同在，能排就排；只剩 fmp4 时由回落条款与 fmp4_refused 话术接手。
const fmp4Filter = "[ext!~=fmp4]"

// LiveSelector 把 B站 直播的选择器逐子句包上两个过滤：躲 PCDN 节点、排除 fmp4
// 容器（这版 yt-dlp 拒绝下载它，10-31 房间 6 实测整场失败）。
//
// **两个过滤都必须落在每一个子句上**，教训就在这儿：fmp4 排除最初只加在后面的
// 分组，结果 `bv*+ba` 第一组就撞上 fmp4 的合并档——合并档同时带着画面和声音，
// 能同时满足 bv* 和 ba，永远轮不到后面的组。末尾回落原样那段也不能省：只筛 mcdn
// 的房间会报 Requested format is not available；只给 fmp4 的房间由回落条款接手，
// errorsx 的 fmp4_refused 把话说清。
//
// 只用于 B站 直播：点播那条路现在能跑，不动（两项在点播上都未实测）。
func LiveSelector(selector string) string {
	sel := strings.TrimSpace(selector)
	if sel == "" || strings.Contains(sel, ".mcdn.") || strings.Contains(sel, "ext!~=fmp4") {
		return selector // 空选择器与已经包过的都不再包一层
	}
	groups := strings.Split(sel, "/")
	out := make([]string, 0, len(groups)+1)
	for _, g := range groups {
		parts := strings.Split(g, "+")
		for i, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				return selector // 形状不认识就不动，别造出非法选择器
			}
			parts[i] = p + pcdnFilter + fmp4Filter
		}
		out = append(out, strings.Join(parts, "+"))
	}
	return strings.Join(out, "/") + "/" + sel
}

// HeightPreset caps the video track at h pixels so a 4K source can still be
// saved at 1080p.
func HeightPreset(h int) Preset {
	return Preset{
		Key:      "h" + strconv.Itoa(h),
		Label:    strconv.Itoa(h) + "p",
		Selector: fmt.Sprintf("bv*[height<=%d]+ba/b[height<=%d]/bv*+ba/b", h, h),
	}
}

// PresetsFor lists only the heights present in this probe, with "best" labelled
// by the height it will actually pick. On X / YouTube "best" means the best
// H.264+AAC pair, so the label can point below the top height — that is honest,
// not a bug: the 2160p row is still listed for anyone who wants AV1/VP9.
func PresetsFor(formats []model.Format, site string, live bool) model.OrderedLabels {
	seen := map[int]bool{}
	var heights []int
	for _, f := range formats {
		if f.Height > 0 && f.Kind != "audio" && !seen[f.Height] {
			seen[f.Height] = true
			heights = append(heights, f.Height)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(heights)))

	bestHeight := 0
	if len(heights) > 0 {
		bestHeight = heights[0]
	}
	compat := 0
	if !live && compatSite(site) {
		compat = compatHeight(formats)
	}
	best := "最佳"
	switch {
	case compat > 0:
		bestHeight = compat
		best = fmt.Sprintf("最佳（%dp H.264）", bestHeight)
	case bestHeight > 0:
		best = fmt.Sprintf("最佳（%dp）", bestHeight)
	}

	out := model.OrderedLabels{{Key: "best", Label: best}}
	for _, h := range heights {
		if h == bestHeight {
			continue
		}
		p := HeightPreset(h)
		out = append(out, model.Pair{Key: p.Key, Label: p.Label})
		if len(out) >= 5 {
			break
		}
	}
	return append(out, model.Pair{Key: "audio", Label: "仅音频"})
}

// Labels is the JSON-friendly ordered map used by the preview payload.
func Labels() model.OrderedLabels {
	out := make(model.OrderedLabels, 0, len(Presets))
	for _, p := range Presets {
		out = append(out, model.Pair{Key: p.Key, Label: p.Label})
	}
	return out
}

// ValidateURL rejects anything that is not plain http(s).
func ValidateURL(raw string) (bool, string) {
	if raw == "" || len(raw) > 2000 || strings.ContainsAny(raw, "\r\n\t\x00") {
		return false, "链接长度或字符不合法"
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false, "只接受 http/https 链接"
	}
	return true, ""
}

// Resolved merges a verified egress into settings; auto_proxy=false means
// "use exactly what I typed". The system/environment bypass list is honoured
// here because the caller knows what is about to be fetched: a browser that
// bypasses *.bilibili.com should not have its domestic traffic pushed through
// the proxy just because nagi found one.
func Resolved(s config.Settings, target string) config.Settings {
	if s.AutoProxy {
		return proxy.ForTarget(s, target)
	}
	return s
}

// BaseArgsWith is baseArgs on the PO-token rescue pass.
//
// ⚠ 这里只剩这一个出口了：原先的 BaseArgs（= baseArgs(..., false)）在 11-02 之后
// 就只有测试在用 —— 它唯一的生产调用方 ProbeArgs 当天就被删了 —— 所以把它删掉，
// 测试直接叫 baseArgs。删的是一层皮，参数一个字节都没动。
func BaseArgsWith(s config.Settings, target string, skipWebpage bool) []string {
	return baseArgs(s, target, skipWebpage)
}

// xUserAgent 是 X 那一支单独挂的 --user-agent。它就是 uamap 的桌面默认身份
// （Chrome/130，两个串逐字节相同），所以不再在本包抄一份。
// ⚠ 这也意味着它**跟着桌面默认值走**：谁改 uamap 的 desktopDefault，X 的这条
// 命令行就跟着变 —— 那一改必须拿真链接复验 X（它对默认 UA 敏感，见下面的分支）。
var xUserAgent = uamap.Desktop("twitter")

func baseArgs(s config.Settings, target string, skipWebpage bool) []string {
	s = Resolved(s, target)
	args := append([]string{}, config.YtdlpCmd(s)...)
	if len(args) == 0 {
		args = []string{"yt-dlp"}
	}
	args = append(args, "--ignore-config", "--config-location", config.YtdlpConf())
	// A missing scheme is what people actually type ("127.0.0.1:1080"), and
	// yt-dlp rejects a scheme-less --proxy outright. The PO-token helper gets
	// this same string through request_proxy, so normalizing here fixes both.
	//
	// ⚠ 直连也必须显式传 --proxy ""（实验复现：只注入 socks5 环境变量、命令行
	// 不给 --proxy，yt-dlp 就从 ALL_PROXY 继承了没开的 socks5://127.0.0.1:1080，
	// 报 SocksHTTPSConnection ... WinError 10061 —— 与 11-17 的日志逐字一致）。
	// 这里 s 已经过 Resolved：境内站直连 / auto_proxy=false 没填代理时 Proxy 为空，
	// 子进程环境 probeOnce / spawn 也用 Resolved 后的 scoped，宿主代理变量与
	// NO_PROXY 由 ChildEnvFor 剥干净。给空串是双保险：yt-dlp 官方的"别读环境
	// 变量代理"，以及它拉起的 ffmpeg 子进程可能仍读 http_proxy 的情形。
	// 命令行优先级高于环境变量，解析与下载都走 baseArgs，一处覆盖两条路径。
	if p := config.NormalizeProxy(strings.TrimSpace(s.Proxy)); p != "" {
		args = append(args, "--proxy", p)
	} else {
		args = append(args, "--proxy", "")
	}
	args = append(args, config.FfmpegProxyArgs(s)...)
	if loc := config.FfmpegLocation(s); loc != "" {
		args = append(args, "--ffmpeg-location", loc)
	}
	// 缓存目录**无条件**指到家里（bin\yt-dlp\cache）。原先只在 YouTube 那条分支
	// 传，于是非 YouTube 的解析与下载按 yt-dlp 的默认位置写 ~\.cache\yt-dlp ——
	// 正是"整个文件夹拷走"拷不走的那一类东西，而且默认位置还可能撞系统盘的策略
	// （禁写时表现是"解析莫名其妙失败"，报错里一个字都不提缓存）。
	args = append(args, "--cache-dir", config.YtdlpCacheDir())
	// 取网页这一步的 TLS 抖动是常态（10-30 实测：同一个节点对 nico 连咬三次
	// UNEXPECTED_EOF，第四次就过了）。--retries 管的是下载分片，取网页失败归
	// "已知提取器错误"，得由 --extractor-retries 兜 —— 否则一次握手失败就得人手动重贴。
	args = append(args, "--extractor-retries", "3")
	site := cookies.SiteOf(target)
	if site == "twitter" {
		// 参考 X-video-downloader 的 X 分支：X 的网页/接口对默认 UA 和 15 秒
		// 超时比较敏感，用桌面 Chrome UA + 20 秒，解析与下载都走同一份。
		args = append(args, "--user-agent", xUserAgent, "--socket-timeout", "20")
	}
	if site == "youtube" {
		// yt-dlp 2026 solves YouTube's nsig with an external JS runtime plus the
		// EJS solver scripts; without both, only storyboard images come back even
		// with a signed-in cookie file. Prefer a node we bundled in bin/ so it
		// works on a double-clicked launch, then fall back to one on PATH.
		if node := config.NodeExe(s); node != "" {
			// yt-dlp 用「名字:路径」表达 runtime，冒号是分隔符。直接把
			// D:\...\node.exe 递过去会被盘符那个冒号劈成 "d"，它便老老实实
			// 回一句 unsupported runtime；随后 n 挑战解不出，只剩一堆
			// storyboard 图 —— 表现就是「明明有 cookie 却取不到任何格式」。
			args = append(args, "--js-runtimes", "node:"+node,
				"--remote-components", "ejs:github")
		} else {
			// 没有可用的 node 时让 yt-dlp 自己在 PATH 上找 runtime。⚠ 绝不能
			// 因为少了 node 就把 PO token 参数一起砍掉：JS 求解与 PO token
			// 是两条独立的腿。11-29 全修前 PotArgs 被误关在这个分支里，
			// 表现为「边车装好了却一次都没挂上参数」。
			log.Printf("解析 YouTube：未找到 Node.js，交给 yt-dlp 自行查找 JS runtime；PO token 参数照常挂载")
		}
		// 只在救援回合挂 PO token：平时 IP 干净，多跑一次挑战求解只是白等。
		args = append(args, config.PotArgs(s, skipWebpage)...)
	}
	if site == "douyin" {
		// 抖音详情接口现在要 Argus 头（x-tt-argus / uifid），由随项目分发的
		// plugins/douyin-argus 插件补上；目录不在时退回原样，仍会报 403。
		if dir := config.PotPluginDir(); dir != "" {
			args = append(args, "--plugin-dirs", dir)
		}
	}
	if s.CookieMode != "none" && site != "other" && cookies.Exists(site) {
		args = append(args, "--cookies", cookies.Path(site))
	}
	return args
}

// probeArgsWith 是 -J 探测那一回合（平时的与 PO 救援的同一套参数，只差
// skipWebpage 一个旗标）。⚠ 绝不能带 --download-archive：链接已经在台账里时
// yt-dlp 会直接跳过，-J 打出来就是 null。
func probeArgsWith(s config.Settings, target string, skipWebpage bool) []string {
	return append(baseArgs(s, target, skipWebpage), "-s", "-J", target)
}

// Probe parses a link, retrying once through the PO-token rescue pass when a
// plain run was turned away by YouTube's bot check. It is a thin wrapper for
// callers that have no request context; keep its signature stable.
func Probe(rawurl string, s config.Settings, timeout time.Duration) (*model.Preview, map[string]any, *model.ProbeError) {
	return ProbeWithContext(context.Background(), rawurl, s, timeout)
}

// ProbeWithContext is Probe with the caller's lifetime attached: WebView 关闭或
// 扩展 popup 超时断开后，yt-dlp 不该再跑满 probeBudget（240s/60s）外加一轮
// rescuePass（45s），期间同 URL 重试一律 409「正在解析中」。ctx 取消会经
// context.WithTimeout → proc.RunTree → KillTree 把整棵子进程树收掉。
//
// 抖音 / TikTok 的直播先问自研通路，问到就直接返回；问不到才把同一条链接交给
// yt-dlp 老路走一次（nfail 一路向下，不回头重试）。逐条为什么见 nativelive.go。
func ProbeWithContext(ctx context.Context, rawurl string, s config.Settings, timeout time.Duration) (*model.Preview, map[string]any, *model.ProbeError) {
	np, nfail := nativeLive(rawurl, s)
	if np != nil {
		return np, nil, nil
	}
	if nfail != nil && noYtdlpFallback(nfail) {
		return nil, nil, nfail
	}
	p, info, fail := probeViaYtdlp(ctx, rawurl, s, timeout)
	if fail != nil && nfail != nil {
		// 两条路都敲过了。只说 yt-dlp 那句"Unsupported URL"会让人以为我们根本没
		// 问过抖音自己的接口，所以把自研那句一起带上。
		fail.Advice = "自研取流先试过：" + nfail.Error + "。" + fail.Advice
	}
	return p, info, fail
}

// probeViaYtdlp is the yt-dlp half of ProbeWithContext.
func probeViaYtdlp(ctx context.Context, target string, s config.Settings, timeout time.Duration) (*model.Preview, map[string]any, *model.ProbeError) {
	if ok, why := ValidateURL(target); !ok {
		return nil, nil, &model.ProbeError{Code: "bad_url", Error: why, Advice: "检查链接"}
	}
	rawEgress := strings.TrimSpace(Resolved(s, target).Proxy) // 留底：dead 命中后补测量到新 IP 时，要用原地址拼新键（rescueGate）
	// 键里带上实测到的出口 IP：他在代理客户端里换节点时手填地址一个字不变，只用地址
	// 当键就会把旧节点那句"PO token 也没用"套到新节点上 —— 而他撞墙后的真实动作就是
	// 换节点立刻重跑（§2 第 11 条）。还没实测到 IP 时照旧只用地址。
	// ⚠ 12-13 修正：取键只走 rescueKeyFor 这一个函数，本轮算出的一把键同时交给
	// needsRescue / rescuePass（rememberRescue、markRescueDead）/ rescueGate，
	// 不再各自拼或各自读快照 —— 那正是"同一出口两套账"的来源（见 pot.go）。
	egress, keyedIP := rescueKeyFor(rawEgress)

	if needsRescue(target, egress) {
		// This link only ever parses with a token, so do not pay for the plain
		// round again.
		p, info, fail := rescuePass(ctx, target, s, timeout, egress)
		if fail == nil {
			p.PotSkip = true
		} else {
			fail.PotTried = true
		}
		return p, info, fail
	}

	p, info, fail := probeOnce(ctx, target, s, timeout, false)
	if fail == nil || !rescueApplies(s, target, fail) {
		return p, info, fail
	}
	egress, dead := rescueGate(rawEgress, egress, keyedIP)
	if dead {
		// 本会话已经在这条出口上送过一次 token 了，不再重付这一轮。标记仍然
		// 要打：否则提示会退回「cookies 已在用」那一版，用户以为根本没救过。
		// （dead 命中前 rescueGate 已补测过一次出口：快照压着旧节点值时不再误拦。）
		fail.PotTried = true
		return p, info, fail
	}
	// 第一回合被人机验证挡回来了。带 PO token 再试一次。
	p2, info2, fail2 := rescuePass(ctx, target, s, timeout, egress)
	if fail2 != nil {
		// 客户端取消（或 ctx 到期）不是救援轮给出的失败证据：直接回取消，
		// 不 merge、不重分类，也不碰第一遍的诊断（12-13 复查修正）。
		if ctx.Err() != nil || fail2.Code == "canceled" {
			return nil, nil, fail2
		}
		return p, info, mergeRescueFailure(target, fail, fail2)
	}
	p2.PotSkip = true
	return p2, info2, nil
}

// mergeRescueFailure 把救援轮的真实报错并回对外返回的那个错误里。
//
// 以前这里把 fail2 整个丢掉，只回第一遍错误 + PotTried=true，于是日志和界面
// 永远看不到 "Missing required Data Sync ID" / "n challenge solving failed"，
// 排障只能靠猜；server 又把这种「测不出原因」的失败一律说成出口 IP 被拉黑
// （11-29 全修 P0）。现在做三件事：合并 Raw、用救援轮的证据重新分类、落一条日志。
//
// 重新分类有个边界：救援轮只回一句泛化的 no_format，或只带 rate_limited /
// cookies_rotated 这类**伴随证据**时，不能盖掉第一遍更具体的 need_login
// （那确实可能是出口风控，12-12 一手复测已把 429 / 轮换定性为伴随症状）；
// 反过来，救援轮出现求解器崩溃 / Data Sync ID 这类硬证据时，它比第一遍
// 更接近真相，应当顶上来。救援轮没有原文（timeout / canceled）时一律不重分类：
// Classify("") 的 unknown 只会把更具体的第一遍诊断冲成「未知错误」。
func mergeRescueFailure(target string, fail, fail2 *model.ProbeError) *model.ProbeError {
	if fail == nil {
		if fail2 != nil {
			fail2.PotTried = true
		}
		return fail2
	}
	fail.PotTried = true
	if fail2 == nil {
		return fail
	}
	// 12-13 复查修正：probeOnce 的 timeout / canceled 分支 Raw 为空，
	// Classify("") 会回 unknown「未知错误 / 查看任务日志末尾」，把第一遍更
	// 具体的 need_login 冲掉，日志还写「救援轮 timeout → 对外 unknown」；
	// 45s 救援预算到期是常见路径。没有原文就不该重分类，直接留第一遍诊断。
	if fail2.Raw == "" || fail2.Code == "canceled" || fail2.Code == "timeout" {
		return fail
	}
	firstCode := fail.Code
	code, text, advice := errorsx.Classify(fail2.Raw)
	switch {
	// raw / no_format 是泛化症状，rate_limited / cookies_rotated 是伴随证据：
	// 这四类都不许把第一遍更具体的诊断盖掉（12-13 修正，见上方注释）。
	case code != "raw" && code != "no_format" && code != "rate_limited" && code != "cookies_rotated":
		fail.Code, fail.Error, fail.Advice = code, text, advice
	case fail.Code == "no_format" && code == "no_format":
		// 两边都泛化：至少换成表里那句更正过的 no_format 话术。
		fail.Error, fail.Advice = text, advice
	}
	if fail2.Raw != "" {
		if fail.Raw != "" {
			fail.Raw += "\n--- PO token 救援轮 ---\n" + fail2.Raw
		} else {
			fail.Raw = fail2.Raw
		}
	}
	brief := textutil.Clip(strings.Join(strings.Fields(fail2.Raw), " "), 320, "…")
	log.Printf("PO token 救援轮失败 %s [救援轮 %s → 对外 %s；第一遍 %s] %s",
		target, fail2.Code, fail.Code, firstCode, brief)
	return fail
}

// freshEgressIP 是测试缝：dead 命中后的那次"补测"，单测里不许联网。
var freshEgressIP = proxy.FirstEgressIPFresh

// rescueGate 判"这一轮出口还要不要再送一次 PO token"，返回救援该用的键与是否拦下。
//
// 为什么拦下之前还要补测一次：dead 判决按实测 IP 分节点记账，可平时的快照
// （FirstEgressIP → EgressSnapshot）讲"绝不等网"，他换节点后立刻重跑时键里往往还
// 压着旧节点的 IP —— 直接拦，就是把旧节点的"token 也没用"扣到新节点头上，而那
// 恰恰是他唯一需要的时刻。所以 dead 命中时同步补测一次（墙钟 ≤4s，只此一处，§2.11
// 的节流死线不涉及）：量到另一个出口就换新键放行，rememberRescue/markRescueDead
// 从此按新节点记账；量到同一个或量不到，维持现行判决。
func rescueGate(rawEgress, egress, keyedIP string) (string, bool) {
	if !rescueDead(egress) {
		return egress, false
	}
	fresh := freshEgressIP(rawEgress)
	if fresh == "" || fresh == keyedIP {
		return egress, true
	}
	// 与 rescueKeyFor 共用同一个拼键函数：补测到新节点后交给记账侧的键，
	// 格式和 needsRescue / rememberRescue 用的那把完全一致。
	return keyedEgress(rawEgress, fresh), false
}

// rescuePass is the PO-token round, on a clock of its own. The caller's ctx is
// passed through as well: a client disconnect must kill this round too.
func rescuePass(ctx context.Context, target string, s config.Settings, timeout time.Duration, egress string) (*model.Preview, map[string]any, *model.ProbeError) {
	budget := rescueBudget
	if timeout < budget {
		budget = timeout
	}
	p, info, fail := probeOnce(ctx, target, s, budget, true)
	if fail == nil {
		rememberRescue(target, egress)
		return p, info, nil
	}
	// 12-13 复查修正：ctx 取消 / 到期不是「这条出口连 token 都救不回来」的
	// 证据。此时 probeOnce 回的是 canceled 且 Raw 为空，若照旧 markRescueDead
	// + forgetRescue，就会把该出口判成 dead、还落盘删掉 needsRescue 条目，
	// 直到 ResetRescueMemory 为止后续解析全被 rescueGate 拦掉 token 救援。
	if ctx.Err() != nil || fail.Code == "canceled" {
		return p, info, fail
	}
	// 这条出口上连 token 都救不回来，记一笔：否则每个链接、每次重试都要再
	// 白等一轮。换出口或改设置时由 ResetRescueMemory 清掉。
	markRescueDead(egress)
	forgetRescue(target, egress)
	return p, info, fail
}

// rescueApplies is the guard in front of the second pass. Without it every
// deleted video or typo would pay for a pointless challenge solve. Whether this
// egress already proved the token useless is a separate question, checked by the
// caller, because skipping for that reason still has to be reported.
//
// 11-29 全修：删掉 conf 的 --no-warnings 后，errorsx 能把 YouTube 的求解器
// 崩溃 / 缺 Data Sync ID / 只剩图片认成独立的码。这些码和旧的两张脸一样，
// 值得再跑一次带 PO token 的回合；但**触发救援不再等于「判定为出口 IP 风控」**
// —— 那正是把用户带去反复换 IP 的错误推论，现在话术由 server 按证据分流。
// 私密视频、死链、限流、地区锁这些明确不是 token 能救的，一律不白等 45 秒。
func rescueApplies(s config.Settings, target string, fail *model.ProbeError) bool {
	if fail == nil || cookies.SiteOf(target) != "youtube" || !config.PotAvailable(s) {
		return false
	}
	// 12-12 修正：上一版用 errorsx.ShouldHoldRetry 一票否决救援（12-11「限流」
	// 结论）。一手复测推翻：当前无 429 仍 LOGIN_REQUIRED，429 只是 IP 信誉风控
	// 的伴随回法；拦掉救援反而让边车那条 BotGuard WARNING 永远进不了 Raw，
	// 真正的故障在界面上完全不可见。所以限流/cookies 证据不再禁止救援，
	// 只由 server 的话术层提示「别连打」。
	// 唯一还该拦的是边车自己已确诊挂掉：再跑一轮必然撞同一次超时，白等。
	// ⚠ 只拦程序自己发起的救援，不拦用户手动重贴链接重试。
	if errorsx.PotProviderFailed(fail.Raw) {
		log.Printf("跳过 PO token 救援（边车 BotGuard 已确诊失败）：%s [%s]", target, fail.Code)
		return false
	}
	switch fail.Code {
	case "need_login", "no_format", "need_js_runtime",
		"js_solver_outdated", "pot_data_sync", "no_media_formats", "sabr_only":
		return true
	}
	return false
}

// probeOnce is one yt-dlp -s -J run. ctx 来自调用方（/api/parse 的请求 context），
// timeout 只是这一回合自己的预算：两者取更早到期的那个。
func probeOnce(ctx context.Context, target string, s config.Settings, timeout time.Duration, skipWebpage bool) (*model.Preview, map[string]any, *model.ProbeError) {
	scoped := Resolved(s, target)
	args := probeArgsWith(s, target, skipWebpage)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// B 站直播的主播名和 yt-dlp 探测并行取：以前等 yt-dlp 返回后才串行问一次
	// 房间接口，最多白等 5 秒。预取只对 B 站直播 URL 发起，用不着时（非直播/
	// 已有名字）立刻取消；结果经缓冲 channel 交回，不会泄漏 goroutine。
	creatorCh, stopCreator := prefetchBiliCreator(runCtx, target, s)
	if stopCreator != nil {
		defer stopCreator()
	}
	cmd := exec.Command(args[0], args[1:]...)
	proc.Hide(cmd)
	cmd.Dir = config.Root
	// 用选路后的 scoped：境内直连时 ChildEnvFor(原始 settings) 会把配置代理注入
	// 环境，yt-dlp 本体被 --proxy "" 压住，但它拉起的 ffmpeg 子进程照读 http_proxy。
	cmd.Env = config.ChildEnvFor(scoped)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := proc.RunTree(runCtx, cmd)
	// 只有**自己的预算到期**才是超时；请求 ctx 被客户端取消是另一回事，
	// 不能用「解析超时 / 重试或换节点」那套话术去解释（12-13 修正）。
	if runCtx.Err() == context.DeadlineExceeded && ctx.Err() != context.Canceled {
		return nil, nil, &model.ProbeError{Code: "timeout", Error: "解析超时", Advice: "重试或换节点"}
	}
	if ctx.Err() == context.Canceled || runCtx.Err() == context.Canceled {
		return nil, nil, &model.ProbeError{
			Code: "canceled", Error: "解析已取消", Advice: "连接已断开，解析已停止；重新粘贴链接即可再试",
		}
	}
	if err != nil || strings.TrimSpace(stdout.String()) == "" {
		// stderr 是系统 ANSI 码页（见 proc.DecodeText），stdout 才是 UTF-8。
		raw := strings.TrimSpace(proc.DecodeText(stderr.String()))
		if raw == "" {
			raw = strings.TrimSpace(proc.DecodeText(stdout.String()))
		}
		code, text, advice := errorsx.Classify(raw)
		if text == "" {
			text = "解析失败"
		}
		// 失败也可能带着可用的 JSON：Instagram /share/<码> 会被 generic 提取器
		// 跟随跳转展开成 /p/<短码>/，随后因图片帖没有视频格式而退出非零，但
		// stdout 里仍有 webpage_url。留给上层把规范帖子地址交给 gallery-dl。
		resolved := resolvedURLFromStdout(stdout.String())
		// 4000 字（按 rune 计）而不是旧的 1200 字节：删掉 --no-warnings 后，
		// 一次失败可能带 5 条 WARNING + 一段 node 堆栈，裁太狠会把最前面的
		// "Missing required Data Sync ID" 丢掉，界面又只剩那句泛化 ERROR。
		return nil, nil, &model.ProbeError{Code: code, Error: text, Advice: advice, Raw: tail(raw, 4000), ResolvedURL: resolved}
	}

	line := lastLine(stdout.String())
	var decoded any
	if err := json.Unmarshal([]byte(line), &decoded); err != nil {
		return nil, nil, &model.ProbeError{Code: "raw", Error: "元数据不是合法 JSON", Advice: "重试或升级 yt-dlp"}
	}
	info, ok := decoded.(map[string]any)
	if !ok {
		return nil, nil, &model.ProbeError{
			Code: "empty_result", Error: "站点没有返回内容（可能已删除、地区限制或需要登录）",
			Advice: "换节点，或在设置页导入该站的 cookies.txt", Raw: tail(strings.TrimSpace(proc.DecodeText(stderr.String())), 4000),
		}
	}

	preview := BuildPreview(info, target)
	// B 站直播的 yt-dlp 探测不给 uploader/channel，Meta.Creator 只会是占位「—」，
	// 直播文件名就带不上主播名。只在"B 站 + 直播 + 名字缺失"时采用房间接口的
	// 结果（探测期间已并行发出）；失败静默 —— 一个名字不值得挡住一次解析（#138）。
	if needsBiliCreator(preview, target) {
		if creatorCh != nil {
			select {
			case name := <-creatorCh:
				if name != "" {
					preview.Creator = name
				}
			case <-runCtx.Done():
			}
		} else {
			fillLiveCreator(preview, target, s)
		}
	}
	preview.Window = CheckWindow(info, scoped, preview, target)
	fillDurationFromWindow(preview)
	// master 清单先填，再判分流 —— "两轨同录"那条通路要的就是这份清单，
	// 没有它就没有分流可标（B 站直播的档位只列"视频"，声音其实在同一条流里，
	// 10-30 实测它被误标成分流、卡片承诺同录两轨，实际走老路交付了 .flv）。
	preview.Manifest = masterManifest(info)
	preview.SplitTracks = liveSplitTracks(preview)
	preview.Presets = PresetsFor(preview.Formats, cookies.SiteOf(target), preview.IsLive)
	preview.Cookie = cookies.Stats(cookies.SiteOf(target))
	preview.Gating = gating.Hints(preview, preview.Cookie)
	return preview, info, nil
}

// needsBiliCreator 是"要不要去问主播名"的唯一判据：B 站 + 直播 + 名字缺失
// 三条同时成立才发那一次请求。单独拆出来是为了能用测试钉住。
func needsBiliCreator(p *model.Preview, target string) bool {
	if p == nil || !p.IsLive {
		return false
	}
	if cookies.SiteOf(target) != "bilibili" {
		return false
	}
	c := strings.TrimSpace(p.Creator)
	return c == "" || c == "—"
}

// fillLiveCreator 问一次 B 站房间接口补主播名：yt-dlp 的 BiliLive 不给
// uploader/channel，不补的话直播文件名永远带不上主播名字（#138）。
// 5 秒超时、失败静默 —— 名字只是锦上添花，不该挡住解析。
func fillLiveCreator(p *model.Preview, target string, s config.Settings) {
	if !needsBiliCreator(p, target) {
		return
	}
	if name := fetchBiliCreator(context.Background(), target, s); name != "" {
		p.Creator = name
	}
}

// biliCreatorPrefetchable 判断这条链接是否值得在 yt-dlp 探测期间预取主播名：
// 只对 B 站直播房间发起（与 needsBiliCreator 的站点判据一致，提前到探测之前）。
func biliCreatorPrefetchable(target string) bool {
	return cookies.SiteOf(target) == "bilibili" &&
		errorsx.IsLiveURL(strings.TrimRight(strings.TrimSpace(target), "/"))
}

// prefetchBiliCreator 在后台取主播名，返回只收一次的结果 channel 与取消函数。
// channel 带缓冲，调用方不取也不会阻塞 goroutine。
func prefetchBiliCreator(ctx context.Context, target string, s config.Settings) (<-chan string, context.CancelFunc) {
	if !biliCreatorPrefetchable(target) {
		return nil, nil
	}
	actx, cancel := context.WithCancel(ctx)
	ch := make(chan string, 1)
	go func() {
		ch <- fetchBiliCreator(actx, target, s)
	}()
	return ch, cancel
}

// fetchBiliCreator 真正发请求取主播名；失败静默回空串。
func fetchBiliCreator(ctx context.Context, target string, s config.Settings) string {
	hc, err := proxy.ClientFor(proxy.ForSettings(s).Proxy, 5*time.Second)
	if err != nil {
		return ""
	}
	actx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	name, err := bilibili.AnchorName(actx, target, hc, cookies.Header("bilibili", target))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(name)
}

// BuildPreview maps yt-dlp's info dict onto the UI shape.
func BuildPreview(info map[string]any, sourceURL string) *model.Preview {
	p := &model.Preview{SourceURL: sourceURL}
	p.ID = textutil.AnyString(info["id"])
	p.Title = textutil.FirstNonEmpty(textutil.AnyString(info["title"]), textutil.AnyString(info["fulltitle"]), "(无标题)")
	p.Creator = textutil.FirstNonEmpty(textutil.AnyString(info["channel"]), textutil.AnyString(info["uploader"]), textutil.AnyString(info["uploader_id"]), "—")
	p.Platform = platformLabel(sourceURL, info)
	p.WebpageURL = textutil.FirstNonEmpty(textutil.AnyString(info["webpage_url"]), sourceURL)
	duration := num(info["duration"])
	if duration > 0 {
		p.DurationSec = duration
		p.Duration = Clock(duration)
	}
	p.Published = Published(info)
	// 大部分提取器只给 thumbnails 数组，由 yt-dlp 自己挑一张填进 thumbnail；
	// niconico 生放送这类只填数组的，万一兜底没生效就会整张卡片没封面。
	// 这里自己再挑一次最大的，省得封面凭空消失。
	p.Thumbnail = textutil.FirstNonEmpty(textutil.AnyString(info["thumbnail"]), bestThumbnail(info["thumbnails"]))
	if deadPlaceholderThumb(p.Thumbnail) {
		// 站点给的是"这里没有图"的占位图本身，取它必然失败 —— 卡片就该画 ◇ 并说明
		// 没拿到封面，而不是挂一张永远出不来的图、日志里多一行「封面取不到」
		// （10-30 实测 nico 生放送的封面字段就是 …/community-icon/64x64/404.jpg，直接 404）。
		p.Thumbnail = ""
	}
	// view_count 曾在这里解析成 Preview.ViewCount，但界面不展示、后端也没有
	// 任何一处读它 —— 纯空转字段（还多一次指针逃逸），连同字段一并删掉。
	p.IsLive = truthy(info["is_live"])
	p.LiveStatus = textutil.AnyString(info["live_status"])
	// gating 靠它判断"这条是不是真被挡了"。实测普通视频这里是 null，
	// 只有被限制时才有值，所以空值一律按"没被挡"处理，不能反过来推断。
	p.Availability = textutil.AnyString(info["availability"])
	p.LiveCap = cookies.LiveOf(sourceURL)
	p.Formats = BuildFormats(info["formats"])
	if len(p.Formats) == 0 && textutil.AnyString(info["url"]) != "" {
		// 单格式 info（如抖音原声页只给一条 mp3）没有 formats 数组；用 info
		// 自身补一条，预览卡才有可看的档位行，Kind 也会按 vcodec/acodec 判成 audio。
		p.Formats = BuildFormats([]any{info})
	}
	if n, ok := toInt64(info["playlist_count"]); ok {
		p.PlaylistCount = int(n)
	} else if entries, ok := info["entries"].([]any); ok {
		p.PlaylistCount = len(entries)
	}
	return p
}

// platformLabel 给预览/队列/素材库统一的平台显示名：认识的站点用 cookies 表里
// 的中文名（TwitchStream → Twitch、BiliLive → 哔哩哔哩），与自研直播预览同一口径；
// 不认识的站点才退回 yt-dlp 的提取器键。
func platformLabel(sourceURL string, info map[string]any) string {
	if site := cookies.SiteOf(sourceURL); cookies.SiteByKey(site) != nil {
		return siteLabel(site)
	}
	return textutil.FirstNonEmpty(
		textutil.AnyString(info["extractor_key"]),
		textutil.AnyString(info["extractor"]), "—")
}

// deadPlaceholderThumb 认站点的"没有头像/没有封面"占位图：文件名本身就叫 404.*，
// 这条地址在服务器上并不存在（实测回 404）。
func deadPlaceholderThumb(u string) bool {
	p := strings.ToLower(u)
	return strings.HasSuffix(p, "/404.jpg") || strings.HasSuffix(p, "/404.png")
}

// fillDurationFromWindow 只有**整场都在盘上**时（清单已 ENDLIST，也就是回看）才把
// 清单算出的长度当片长。直播还在播的时候那份清单是滑动窗口 —— 10-30 实测
// lv351698550 给的是 5 片 × 3 秒 = 15 秒，填进片长以后卡片写「0 分 15 秒」，
// 更要命的是录制进度拿它当分母，录到 15 秒就 100%。直播没有分母这件事在 §5.5
// 已经定过一次，这里不许再从窗口长度造一个出来。
func fillDurationFromWindow(p *model.Preview) {
	if p.DurationSec != 0 || p.Window.DurationSec <= 0 {
		return
	}
	if p.Window.Complete == nil || !*p.Window.Complete {
		return
	}
	p.DurationSec = p.Window.DurationSec
	p.Duration = Clock(p.DurationSec)
}

// liveSplitTracks 判断这条直播要不要走"两轨同录"那条通路：档位里没有任何一档
// 画面+声音都在，**而且真的抓到了 master 清单**。判据来自 yt-dlp 实际列出的档位
// 与 manifest_url，不是按站点猜的（§12 #71 同一课）。少了后半截就会虚报：B 站直播
// 的档位只写"视频"（声音其实在同一条流里），标成分流后卡片承诺"两轨同录"，而那条
// 通路根本没清单可吃 —— 10-30 实测它交付了 .flv。
func liveSplitTracks(p *model.Preview) bool {
	if !p.IsLive || len(p.Formats) == 0 || p.Manifest == "" {
		return false
	}
	hasVideo := false
	for _, f := range p.Formats {
		if f.Kind == "combined" {
			return false
		}
		if f.Kind == "video" || (f.VCodec != "" && f.VCodec != "none") {
			hasVideo = true
		}
	}
	// 必须有画面档才算"分轨"。11-03 实测 radiko 的时间平移：三档全是 audio，
	// 它们是**镜像站**（tf-c / tf-f / dr-wowza），不是画面与声音两条轨。判成
	// 分轨会走 ffmpeg 直吃清单那条路，卡片上还会摆出一个并不存在的画面轨。
	return hasVideo
}

// masterManifest 从原始档位里抓 master（multivariant）m3u8 地址。yt-dlp 对 HLS
// 档位统一设 manifest_url 指向 multivariant 清单，各档共享同一份，取第一条就够；
// 限定 .m3u8 是为了不把 DASH 的 .mpd 误当 HLS 清单。
func masterManifest(info map[string]any) string {
	list, _ := info["formats"].([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if u := textutil.AnyString(m["manifest_url"]); strings.Contains(u, ".m3u8") {
			return u
		}
	}
	return ""
}

// bestThumbnail picks the widest entry from yt-dlp's thumbnails list. The list
// is unordered in practice — niconico 生放送 hands back several sizes keyed by
// name — so "the last one" is not reliably the biggest.
func bestThumbnail(raw any) string {
	list, _ := raw.([]any)
	best, bestArea := "", 0.0
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		u := textutil.AnyString(m["url"])
		if u == "" {
			continue
		}
		area := num(m["width"]) * num(m["height"])
		if area >= bestArea { // >= 让后来的同级尺寸也能顶上，但空值不会覆盖已有结果
			best, bestArea = u, area
		}
	}
	return best
}

// BuildFormats converts the raw format list.
func BuildFormats(raw any) []model.Format {
	list, _ := raw.([]any)
	out := make([]model.Format, 0, len(list))
	for _, item := range list {
		f, ok := item.(map[string]any)
		if !ok || textutil.AnyString(f["url"]) == "" {
			continue
		}
		height := int(num(f["height"]))
		width := int(num(f["width"]))
		bitrate := firstNum(f["tbr"], f["vbr"], f["abr"])
		var kinds []string
		if v := textutil.AnyString(f["vcodec"]); v != "" && v != "none" {
			kinds = append(kinds, "视频")
		}
		if a := textutil.AnyString(f["acodec"]); a != "" && a != "none" {
			kinds = append(kinds, "音频")
		}
		sizeText := "—"
		if width > 0 && height > 0 {
			sizeText = strconv.Itoa(width) + "×" + strconv.Itoa(height)
		} else if height > 0 {
			sizeText = strconv.Itoa(height) + "p"
		}
		kindText := strings.Join(kinds, "+")
		if kindText == "" {
			kindText = "流"
		}
		detail := sizeText + " · " + textutil.AnyString(f["ext"]) + " · " + kindText
		if bitrate > 0 {
			detail += fmt.Sprintf(" · %.0fkbps", bitrate)
		}
		kind := "video"
		switch {
		case len(kinds) == 0 || (len(kinds) == 1 && kinds[0] == "音频"):
			kind = "audio"
		case len(kinds) == 2:
			kind = "combined"
		}
		label := textutil.AnyString(f["format"])
		if label == "" {
			label = textutil.AnyString(f["format_id"])
		}
		out = append(out, model.Format{
			FormatID: textutil.AnyString(f["format_id"]),
			Label:    label,
			Detail:   detail,
			Height:   height,
			Kind:     kind,
			VCodec:   textutil.AnyString(f["vcodec"]),
			Size:     Human(firstNum(f["filesize"], f["filesize_approx"])),
			HasDRM:   truthy(f["has_drm"]),
		})
	}
	return out
}

var (
	extinfRE = regexp.MustCompile(`#EXTINF:([0-9.]+)`)
	seqRE    = regexp.MustCompile(`#EXT-X-MEDIA-SEQUENCE:(\d+)`)
	dateRE   = regexp.MustCompile(`^\d{8}$`)
)

// resolvedURLFromStdout 从 yt-dlp 失败时仍打印出来的 JSON 里取规范页面地址。
//
// Instagram /share/<码> 会被 generic 提取器跟随跳转展开成 /p/<短码>/，随后因
// 图片帖没有视频格式退出非零；但 stdout 的 JSON 里带着 webpage_url —— 那是
// gallery-dl 唯一认得的帖子级地址（/share/ 不在它的门槛里）。
func resolvedURLFromStdout(stdout string) string {
	raw := strings.TrimSpace(stdout)
	if raw == "" {
		return ""
	}
	// -J 正常只打一行 JSON；万一前面混了日志，从最后一个 { 开始试一次。
	if i := strings.LastIndex(raw, "\n{"); i >= 0 {
		raw = raw[i+1:]
	}
	var info map[string]any
	if json.Unmarshal([]byte(raw), &info) != nil {
		return ""
	}
	u := strings.TrimSpace(textutil.AnyString(info["webpage_url"]))
	if ok, _ := ValidateURL(u); !ok {
		return ""
	}
	return u
}

// fetchPlaylistBody 是取清单的接缝：单测替换它，不连真站点。
var fetchPlaylistBody = fetchPlaylist

// CheckWindow pulls the media playlist itself: yt-dlp reports is_live=true even
// for finished archives, so only #EXT-X-ENDLIST proves "whole replay available".
func CheckWindow(info map[string]any, s config.Settings, preview *model.Preview, target string) model.Window {
	extractor := textutil.AnyString(info["extractor"])
	key := textutil.AnyString(info["extractor_key"])
	// X Space（twitter:spaces）也走这份清单检查：它的回放是 VOD + ENDLIST 的 HLS，
	// 但 yt-dlp 不给 duration —— 清单里的 EXTINF 总和就是总时长。不读它，预览的
	// 片长是「未知」，下载进度也永远没有分母（12-27 用户报「扫不出全量，看不到百分比」）。
	isSpaces := key == "TwitterSpaces" || extractor == "twitter:spaces"
	// Twitch 直播的提取器键是 TwitchStream（不是 *:live），单独认。
	isTwitch := key == "TwitchStream" || extractor == "twitch:stream"
	if !strings.HasSuffix(extractor, ":live") && !strings.HasSuffix(key, "Live") && !isSpaces && !isTwitch {
		if preview.LiveStatus == "is_live" || preview.LiveStatus == "is_upcoming" {
			return model.Window{Checked: false, Note: "正在直播或尚未开始，此时没有可整期下载的成品"}
		}
		yes := true
		return model.Window{Checked: false, Complete: &yes, Note: "普通视频，无回看窗口限制"}
	}
	if isTwitch {
		// Twitch 的「从开头」不由 HLS 分片序号决定：yt-dlp 是找本场回放（VOD）
		// 来补，回放还没生成时会自己退回实时录制。序号在 Twitch 上从开播累计
		// （实测直播 2 小时时已 4198），拿它判会把能补录的流误判成「开头滚出窗口」。
		if preview.LiveStatus == "is_live" || preview.IsLive {
			no := false
			return model.Window{Checked: true, Complete: &no, Rewind: "yes",
				Note: "直播仍在进行：可直接录制，录到多少存多少"}
		}
	}

	formats, _ := info["formats"].([]any)
	pick := func(requireVideo bool) string {
		for i := len(formats) - 1; i >= 0; i-- {
			f, ok := formats[i].(map[string]any)
			if !ok {
				continue
			}
			if requireVideo {
				if v := textutil.AnyString(f["vcodec"]); v == "" || v == "none" {
					continue
				}
			}
			for _, k := range []string{"url", "manifest_url"} {
				v := textutil.AnyString(f[k])
				if strings.HasPrefix(v, "http") && strings.Contains(v, ".m3u8") {
					return v
				}
			}
		}
		return ""
	}
	playlist := pick(true)
	if playlist == "" && isSpaces {
		// Space 只有音频，vcodec 一律是 none —— 按画面筛的规则一条都挑不到。
		playlist = pick(false)
	}
	if playlist == "" {
		return model.Window{Checked: false, Note: "没取到清单地址，无法判定窗口状态"}
	}

	body, err := fetchPlaylistBody(s, target, playlist)
	if err != nil {
		return model.Window{Checked: false, Note: "清单读取失败：" + err.Error()}
	}
	var total float64
	matches := extinfRE.FindAllStringSubmatch(body, -1)
	for _, m := range matches {
		v, _ := strconv.ParseFloat(m[1], 64)
		total += v
	}

	// #EXT-X-MEDIA-SEQUENCE 是这份清单里**第一个分片**的序号。Google 的 HLS 接入
	// 规范硬性要求编码器"第一个媒体播放列表必须从序列号 0 开始，序号单调递增"，
	// 所以这个数就是"已经滚出回放窗口的分片数"：它还接近 0，说明窗口够得到开播那
	// 一刻；它已经很大，开头那段就再也取不回来了。判据本身交给 judgePlaylist，
	// 这样喂一段清单原文就能验，不必真去联网取。
	// judgePlaylist 一并算出 seqSeen 与 dvr：它们是"这三个结论怎么来的"的证据，
	// 但界面上没有第二个读者，所以不再往 model 里塞一份（§14"只写不读"那一类）。
	seq, _, _, complete, rewind := judgePlaylist(body, playlist)

	w := model.Window{Checked: true, Complete: &complete, DurationSec: math.Round(total),
		Seq: seq, Rewind: rewind}
	if complete {
		label := "回看完整"
		if isSpaces {
			label = "回放完整"
		}
		w.Note = fmt.Sprintf("%s：%d 片 / %.1f 分钟，可整期下载", label, len(matches), total/60)
	} else if w.Rewind == "no" && !isSpaces {
		w.Note = fmt.Sprintf("清单仍在增长（窗口 %d 片 / %.1f 分钟），开头已滚出约 %d 段",
			len(matches), total/60, seq)
	} else {
		// 直播分支（rewind=no）：这张卡同时提供「边播边录」，"稍后再试"是误导
		// （用户 11-22：直播卡片的提示要与「直接录」这个正确动作一致）。
		w.Note = fmt.Sprintf("直播仍在进行：已 %d 片 / %.1f 分钟——可直接录制，录到多少存多少",
			len(matches), total/60)
	}
	return w
}

// judgePlaylist 从一份 HLS 清单原文 + 它的地址里得出"能不能回到开播"。
//
// 三档结论，**没证据就回空串**：其它站点（niconico / B站 / Twitch）的分片序号
// 是不是从开播起算，本机从没采到过样本，不能把 YouTube 的规范往它们身上套 ——
// 套错了的后果是"以为能从头录，实际重下一整场"或者反过来白白不给这颗按钮。
//
//	yes   已经 ENDLIST（整期都在清单里），或序号还接近 0（窗口够得到开播）
//	no    序号已经很大：开头那段滚出回放窗口了
//	""    清单里没有 MEDIA-SEQUENCE 这一行 —— 没有证据，交给调用方按站点能力兜底
func judgePlaylist(body, playlistURL string) (seq int, seqSeen, dvr, complete bool, rewind string) {
	if m := seqRE.FindStringSubmatch(body); m != nil {
		seq, _ = strconv.Atoi(m[1])
		seqSeen = true
	}
	dvr = strings.Contains(strings.ToUpper(playlistURL), "PLAYLIST_TYPE/DVR")
	complete = strings.Contains(body, "#EXT-X-ENDLIST")
	switch {
	case complete:
		rewind = "yes"
	case !seqSeen:
		rewind = ""
	case seq <= 1:
		rewind = "yes"
	default:
		rewind = "no"
	}
	return seq, seqSeen, dvr, complete, rewind
}

func fetchPlaylist(s config.Settings, target, playlist string) (string, error) {
	client, err := proxy.ClientFor(strings.TrimSpace(s.Proxy), 20*time.Second)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodGet, playlist, nil)
	if err != nil {
		return "", err
	}
	if h := cookies.Header(cookies.SiteOf(target), playlist); h != "" {
		req.Header.Set("Cookie", h)
	}
	// 按站点自报浏览器身份（见 internal/uamap）。⚠ 以前这里写的是
	// "… nagi/0.1"，等于主动告诉对方"我是爬虫"，风控一眼认出来。
	req.Header.Set("User-Agent", uamap.Desktop(cookies.SiteOf(target)))
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// Human renders bytes in decimal units (1000-based), matching what yt-dlp and
// most file managers print — 1.5 G 才是 1500000000 字节，别按 1024 换算出另一个数。
func Human(v float64) string {
	if v <= 0 {
		return "—"
	}
	units := []string{"B", "KB", "MB", "G"}
	for _, u := range units {
		if v < 1000 || u == "G" {
			if u == "B" {
				return fmt.Sprintf("%.0f B", v)
			}
			return fmt.Sprintf("%.1f %s", v, u)
		}
		v /= 1000
	}
	return "—"
}

// Clock renders a duration as "1:02:03" or "3 分 05 秒".
func Clock(sec float64) string {
	if sec <= 0 {
		return "—"
	}
	s := int(sec)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s%3600/60, s%60)
	}
	return fmt.Sprintf("%d 分 %02d 秒", s/60, s%60)
}

// Date normalises an 8-digit upload_date.
func Date(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "—"
	}
	if dateRE.MatchString(v) {
		return v[:4] + "-" + v[4:6] + "-" + v[6:]
	}
	return v
}

// Published prefers upload_date, then a unix timestamp.
func Published(info map[string]any) string {
	if d := textutil.AnyString(info["upload_date"]); strings.TrimSpace(d) != "" {
		return Date(d)
	}
	if ts, ok := toInt64(info["timestamp"]); ok && ts > 1_000_000_000 {
		return time.Unix(ts, 0).Format("2006-01-02")
	}
	return "—"
}

func num(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return 0
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case int64:
		return x, true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	}
	return 0, false
}

func firstNum(vals ...any) float64 {
	for _, v := range vals {
		if n := num(v); n > 0 {
			return n
		}
	}
	return 0
}

func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true" || x == "1"
	case float64:
		return x != 0
	}
	return false
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// tail keeps the last n runes. It used to slice bytes, which can cut a
// multi-byte character in half and put an invalid UTF-8 fragment into the UI —
// the same bug errorsx.Classify already fixed on its own fallback path.
func tail(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[len(rs)-n:])
}
