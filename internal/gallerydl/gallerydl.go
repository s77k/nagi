// Package gallerydl drives the bundled bin\gallery-dl.exe for 图文帖子扫描。
// 图片通道的扫描从「浏览器渲染页面、在 DOM 里扒 <img>」换成这里：gallery-dl
// 按帖子短代码走站点 API，回答里只有这一条帖子的媒体——旧通道"抓到帖子外
// 的东西"（推荐流头像、相关帖的图）就是 DOM 扫描的结构性缺陷，API 抽取把它
// 根治了。选择与命名沿用原套（勾选器 + Go 侧 NNN-哈希下载），gallery-dl 只
// 负责"哪些图"这一步。
package gallerydl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/proc"
	"nagi/internal/proxy"
	"nagi/internal/textutil"
	"nagi/internal/ytdlp"
)

// Exe 定位随包携带的 gallery-dl.exe（bin\ 里）。空串表示没有：调用方自己决定
// 怎么向用户说明（扫描端给安装指引），不在这里猜。路径解析收在 config 一份，
// 供更新下载安装与自检共用。
func Exe() string { return config.GalleryDLExe() }

// 帖子级 URL 才扫。**帖子级是这条通道的命根子**：gallery-dl 对个人主页/时间线
// 也能抽，但那会把整个账号的图全倒进勾选器，一次粘贴就是几千张卡片——必须挡
// 在门外。尾巴收在 `/?($|\?)`：短代码后面只许有收尾斜杠或 query，`/../` 这类
// 杂质路径进不来；X 的照片/视频永久链（/status/ID/photo/N、/video/N）与旧网页
// 形（/i/web/status/ID）、镜像域（mobile./m.）显式放行。锚 ^ 保证仿冒域
// （instagram.com.evil.example）进不来。
//
// Instagram 也收 <用户名>/p|reel|tv/<短码> 与 /share/<码>（官方分享链接，
// gallery-dl 会自己跟随到帖子；12-27 只读实测 share 链接能抽出同一帖图片）。
var (
	igPostRe   = regexp.MustCompile(`^https?://(?:www\.)?instagram\.com/(?:[A-Za-z0-9_.]+/)?(p|reel|tv|share)/[A-Za-z0-9_-]+/?($|\?)`)
	xPostRe    = regexp.MustCompile(`^https?://(?:(?:www|mobile|m)\.)?(?:x|twitter)\.com/(?:(?:[A-Za-z0-9_]{1,20}|i)/status(?:es)?|i/web/status(?:es)?)/[0-9]+(?:/(?:photo|video)/[0-9]+)?/?($|\?)`)
	biliPostRe = regexp.MustCompile(`^https?://(?:(?:www|m)\.)?bilibili\.com/(opus/[0-9]+|read/cv[0-9]+)/?($|\?)`)
	// TikTok 的图集帖是 /@user/photo/<id>（yt-dlp 2026.11.23 只认 /video/，
	// gallery-dl 有 TiktokPostExtractor 专门处理 photo 帖）；视频帖不能走这里。
	ttPhotoRe = regexp.MustCompile(`^https?://(?:www\.|m\.)?tiktok\.com/@[A-Za-z0-9_.-]+/photo/[0-9]+/?($|\?)`)
)

// Canonical 折平页面壳与镜像域（纯改写不联网）：与 /api/parse、/api/tasks 共用
// ytdlp.CanonicalURL 这一份规则，避免图文门槛与视频解析对同一条链接给出两种
// 规范地址（B站动态 opus、Instagram 镜像域/用户名层/分享码、X 媒体序号等）。
// Scannable 仍只放行帖子级地址，其余站点不会因此进入图片通道。
func Canonical(raw string) string { return ytdlp.CanonicalURL(raw) }

// Scannable 报告这条链接是不是本包能精确抽取的图文帖子。instagram 把 reel/tv
// 也放行：它们进抽取器后是 .mp4，parseScan 会按扩展名滤掉，落得一张图都没有时
// 上层回复"可能是视频帖"，比一口回绝更说得清。
func Scannable(raw string) bool {
	u := strings.TrimSpace(raw)
	return igPostRe.MatchString(u) || xPostRe.MatchString(u) || biliPostRe.MatchString(u) || douyinPostRe.MatchString(u) || ttPhotoRe.MatchString(u)
}

// Result 是一次 -j 抽取的结果：标题喂给勾选器与存图文件夹，Items 是原样 CDN
// 直链（下载端带站点 cookie 去取）+ kwdict 白送的原始宽高（喂勾选器尺寸栏）。
type Item struct {
	URL    string
	Width  int
	Height int
}

type Result struct {
	Title      string
	Items      []Item
	PureImages bool
}

func Scan(targetURL string, s config.Settings) (Result, error) {
	return ScanContext(context.Background(), targetURL, s)
}

// InstagramPost 报告这条链接是不是 Instagram 帖子级地址（含 /share/ 分享短链
// 与 /<用户名>/p/… 页壳）。reel/tv 是视频，不参与纯图预扫；/share/ 指向哪一
// 种要扫过才知道——纯图会直接命中，视频帖会被 parseScan 滤空后继续视频探测。
func InstagramPost(raw string) bool {
	m := igPostRe.FindStringSubmatch(raw)
	return m != nil && (m[1] == "p" || m[1] == "share")
}

// Scan 跑 gallery-dl -j 拿帖子里的图片直链。
//
// 代理按目标分域（用户 11-21 定的口径：YouTube 这类只能走代理，代理和直连要
// 分开）：境外帖 ForTarget 选出的出口非空就显式 --proxy；境内帖判直连时，把
// 子进程环境里的代理变量整个剥掉 —— gallery-dl 和 yt-dlp 一样读环境变量代理，
// 但 **--proxy "" 压不住它**（空串在 Python 侧是 falsy，照样回落 env；死代理
// 实测复现了 11-17 的 WinError 10061），所以直连只能剥环境，不能抄 yt-dlp 的
// 空串招。
func ScanContext(ctx context.Context, targetURL string, s config.Settings) (Result, error) {
	// 抖音图文由 Go 侧详情接口直取，不依赖 gallery-dl.exe（它没有抖音提取器）。
	if douyinPostRe.MatchString(targetURL) {
		return scanDouyin(ctx, targetURL, s)
	}
	exe := Exe()
	if exe == "" {
		return Result{}, errors.New("bin 里没有 gallery-dl.exe")
	}
	resolved := s
	if s.AutoProxy {
		resolved = forTarget(s, targetURL)
	}

	args := []string{"-j", "--config-ignore"}
	// 缓存指进 data\cache：gallery-dl 默认往 %APPDATA%\gallery-dl 写 cache.sqlite3
	// （登录会话/限频元数据），那是"整个文件夹拷走"带不走的东西，也违背自包含
	// 口径。建不出目录就不传 —— 子进程退回默认位置，总比直接起不来强。
	if err := os.MkdirAll(config.CacheDir(), 0o755); err == nil {
		args = append(args, "--cache-file", filepath.Join(config.CacheDir(), "gallerydl.sqlite3"))
	}
	if site := cookies.SiteOf(targetURL); site != "" && cookies.Exists(site) {
		args = append(args, "--cookies", cookies.Path(site))
	}

	// 12-11 全修：环境必须跟 **--proxy 同一个 resolved**。原先传的是原始 s，
	// AutoProxy 下 ForTarget 可能给这条帖选出另一条出口，于是命令行走 A、
	// 环境变量走 B：gallery-dl 的请求本身听命令行的，它拉起的子请求 /
	// 底层 urllib 仍可能读 env，两个出口的登录态与 IP 不一致。
	env := config.ChildEnvFor(resolved)
	if p := config.NormalizeProxy(strings.TrimSpace(resolved.Proxy)); p != "" {
		args = append(args, "--proxy", gdlProxyScheme(p))
	} else {
		env = stripProxyEnv(env)
	}
	args = append(args, targetURL)

	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	stdout, stderr, code := runJSON(ctx, exe, args, env, 45*time.Second)
	var sc Result
	var parseErr error
	hasOut := strings.TrimSpace(stdout) != ""
	if hasOut {
		sc, parseErr = parseScan(stdout)
	}
	// 预扫超时前若已拿到可用条目，把清单连同超时错误一起交回：调用方可以
	// 在视频探测确认「没有视频」时直接复用，避免再扫一遍；但这份输出不完整，
	// 绝不能标成 PureImages 跳过视频探测。
	if ctxErr := ctx.Err(); ctxErr != nil {
		if ctxErr == context.DeadlineExceeded && parseErr == nil && len(sc.Items) > 0 {
			sc.PureImages = false
			return sc, ctxErr
		}
		return Result{}, ctxErr
	}
	gist := stderrGist(stderr)

	// 话术按可区分的状态分流（11-22 审查：别把两种失败折成一句话）：
	// ① stdout 有货解析成功：条目>0 直接成功；0 条目时 stderr 有话头（限频/
	//    风控）按失败透传，否则是"干净的空"——纯视频帖就这个形状（只有元
	//    数据、exit 0），成功返回让上层给「可能是视频帖」话术。
	// ② stdout 有货但解析挂了：与"什么都没返回"分开说。
	// ③ stdout 空：超时 / 登录失效 / stderr 话头 / 退出码，最后才是兜底。
	if hasOut && parseErr != nil {
		log.Printf("gallery-dl 诊断：exit=%d stdout=%dB 解析失败=%v", code, len(stdout), parseErr)
		return Result{}, fmt.Errorf("返回内容解析失败：%v", parseErr)
	}
	if hasOut && len(sc.Items) > 0 {
		// 有图仍可供常规选择器使用，但不完整的扫描不能排除视频。
		sc.PureImages = sc.PureImages && code == 0 && strings.TrimSpace(stderr) == ""
		return sc, nil
	}
	if code == 124 {
		return Result{}, errors.New("45 秒没返回结果（网络抖动或站点拖沓），稍后再试")
	}
	// cookie 过期是这条通道最常见的死法，给一句能动手的话术。
	if strings.Contains(gist, "redirect to login") {
		return Result{}, errors.New("登录态失效（站点把请求踢回登录页）——重新导一份这个站的 cookies.txt 再试")
	}
	if gist != "" {
		// 退出码是内部判据不是人话（错误卡纪律：结论行不挂码前缀）：码只进日志，
		// 界面看到的是 stderr 话头本身。
		if code != 0 {
			log.Printf("gallery-dl 退出码 %d（stderr：%s）", code, gist)
		}
		return Result{}, errors.New(gist)
	}
	if hasOut {
		return sc, nil
	}
	if code != 0 {
		return Result{}, fmt.Errorf("gallery-dl 没返回结果（退出码 %d）", code)
	}
	return Result{}, errors.New("gallery-dl 没有返回任何图片")
}

// gdlProxyScheme 把代理地址换成 gallery-dl 能用的形态。它没捆绑 PySocks，
// `--proxy socks5://…` 会让 urllib 对着 SOCKS 端口说 HTTP——实测（11-22）45 秒
// 零输出挂死，同一端口换 http:// 形态 2.4 秒完整返回；Clash 类混合端口两种
// 协议都收，换 scheme 即可。socks 全家族一律换写。
func gdlProxyScheme(p string) string {
	low := strings.ToLower(p)
	for _, pre := range []string{"socks5h://", "socks5://", "socks4a://", "socks4://", "socks://"} {
		if strings.HasPrefix(low, pre) {
			return "http://" + p[len(pre):]
		}
	}
	return p
}

// stripProxyEnv 删掉子进程环境里全部代理变量（大小写两套由 Upper 统一）。直连的
// 定义是"一个代理都不许沾"——宿主残留已被 ChildEnvFor 剥过一次，这里剥的是它按
// resolved 注入的那份（防御性：resolved.Proxy 为空时 proxyEnvVars 本就返回 nil）。
// ⚠ NO_PROXY 也要一起剥：宿主里一条 NO_PROXY=* 或 NO_PROXY=.youtube.com 会让
// 已经注入好的代理被 Python/urllib 悄悄绕开，表现和"代理没生效"一模一样。
func stripProxyEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		up := strings.ToUpper(kv)
		if strings.HasPrefix(up, "HTTP_PROXY=") || strings.HasPrefix(up, "HTTPS_PROXY=") ||
			strings.HasPrefix(up, "ALL_PROXY=") || strings.HasPrefix(up, "NO_PROXY=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// runJSON 是子进程接缝：测试换桩注入夹具，不连真站点。
var runJSON = runGalleryJSON

// forTarget 是出口选路接缝：ForTarget 的境内判定含真网探测，单测换桩——
// gallerydl 只管「resolved.Proxy 为空就剥环境」这后半段。
var forTarget = proxy.ForTarget

func runGalleryJSON(parent context.Context, exe string, args []string, env []string, timeout time.Duration) (stdout, stderr string, code int) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.Command(exe, args...)
	if env != nil {
		cmd.Env = env
	}
	proc.Hide(cmd)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := proc.RunTree(ctx, cmd)
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 127
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		code = 124 // 与 proc.RunQuiet 同口径：超时一律 124，调用方看码说话
	}
	return proc.DecodeText(outBuf.String()), proc.DecodeText(errBuf.String()), code
}

// stderrGist 取 stderr 最后一条非空行当报错话头：cookie 过期是
// "HTTP redirect to login page"，链接失效是 NotFoundError…… gallery-dl 的
// 退出码在 -g/-j 下不可靠（有货没货都可能是 0），错误判定以 stdout 无 JSON
// 为准，人话从 stderr 拿。
func stderrGist(stderr string) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		// [instagram][error] xxx → xxx：类别标签对用户是噪声。
		if m := reGdlLog.FindStringSubmatch(line); m != nil {
			line = m[1]
		}
		return strings.TrimSpace(textutil.Clip(line, 200, "…"))
	}
	return ""
}

var reGdlLog = regexp.MustCompile(`^\[[a-z0-9_-]+\]\[[a-z]+\]\s*(.*)$`)

// parseScan 解析 -j 输出：[[2, 元数据], [3, 条目]…]。条目实测三个站都是纯
// URL 字符串，但格式允许 [url, 键值] 二元组——两种都收，只取 URL。元数据用
// UseNumber 解：tweet_id 这类 19 位整数走 float64 会丢精度（…6402 变 …6400，
// 实测 node/float64 双双截断），json.Number 原样保住。
func parseScan(out string) (Result, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		return Result{}, fmt.Errorf("输出不是 JSON：%v", err)
	}
	var sc Result
	var who, id, pageTitle string
	// 只接受一条帖元数据加完整、连续的图片序列。不能用过滤后的图片数推断纯图。
	for pos, e := range entries {
		var pair []json.RawMessage
		// 条目 arity：元数据是 [2, {...}]，文件是 [3, url, kwdict]（kwdict 带
		// width/height/extension 等，白送的尺寸元数据）。实测 11-22：写成
		// `!= 2` 会把三元组文件条目**全部吞掉**（parseErr 还是 nil）——应用里
		// 「静默零条目」的真凶，fixture 当时按错的形状手写才没拦住。
		if json.Unmarshal(e, &pair) != nil || len(pair) < 2 {
			continue
		}
		var t int
		if json.Unmarshal(pair[0], &t) != nil {
			continue
		}
		switch t {
		case 2:
			var m map[string]any
			md := json.NewDecoder(bytes.NewReader(pair[1]))
			md.UseNumber()
			if md.Decode(&m) == nil {
				who, id, pageTitle = metaWhoID(m)
				sc.PureImages = pos == 0 && m["category"] == "instagram" && kwInt(m, "count") == len(entries)-1 && !videoMarked(m)
			}
		case 3:
			u := itemURL(pair[1])
			var kw map[string]any
			if len(pair) > 2 {
				kd := json.NewDecoder(bytes.NewReader(pair[2]))
				kd.UseNumber()
				if kd.Decode(&kw) != nil {
					kw = nil
				}
			}
			ext := strings.ToLower(mapStr(kw, "extension"))
			if u == "" || isVideoURL(u) || isVideoURL("."+ext) || videoMarked(kw) {
				continue
			}
			if sc.PureImages {
				link, err := url.Parse(u)
				sc.PureImages = err == nil && link.Scheme == "https" && link.Hostname() != "" &&
					kwInt(kw, "num") == pos && (ext == "jpg" || ext == "jpeg" || ext == "png" || ext == "webp") &&
					strings.HasSuffix(strings.ToLower(link.Path), "."+ext)
			}
			sc.Items = append(sc.Items, Item{URL: u, Width: kwInt(kw, "width"), Height: kwInt(kw, "height")})
		}
	}
	sc.PureImages = sc.PureImages && len(sc.Items) > 0 && len(sc.Items) == len(entries)-1
	sc.Title = buildTitle(who, id, pageTitle)
	return sc, nil
}

// itemURL 兼容两种条目形态："https://…" 与 ["https://…", {…}]。
func itemURL(data json.RawMessage) string {
	var s string
	if json.Unmarshal(data, &s) == nil {
		return s
	}
	var tup []json.RawMessage
	if json.Unmarshal(data, &tup) == nil && len(tup) > 0 {
		var u string
		if json.Unmarshal(tup[0], &u) == nil {
			return u
		}
	}
	return ""
}

// isVideoURL 按扩展名把视频条目滤掉（reel/混合帖里的 .mp4 等）。X 的图片直链
// 没有 .jpg 后缀（扩展名在 ?format= 里），所以**反着滤**——只删认识的视频后缀，
// 其余全当图放行。
var videoExtRe = regexp.MustCompile(`(?i)\.(mp4|webm|m4v|mov|mkv|m3u8|mpd)(\?|$)`)

func isVideoURL(u string) bool { return videoExtRe.MatchString(u) }

func videoMarked(m map[string]any) bool {
	return m["is_video"] == true || kwInt(m, "media_type") == 2 || mapStr(m, "video_url") != ""
}

// metaWhoID 从帖子元数据里挑「谁 · 哪条」：三个站的键名各说各话
// （instagram: username+post_shortcode；twitter: author 字典+tweet_id；
// bilibili: username+id），各取所长再统一。
func metaWhoID(m map[string]any) (who, id, pageTitle string) {
	who = mapStr(m, "username", "fullname")
	if who == "" {
		who = dictStr(m, "author", "nick", "name")
	}
	if who == "" {
		who = dictStr(m, "user", "nick", "name")
	}
	if who == "" {
		who = mapStr(m, "nick", "name")
	}
	id = mapStr(m, "tweet_id", "post_shortcode", "post_id", "id_str", "conversation_id", "id")
	if id == "" {
		// 数字形态（twitter 的 tweet_id 是 JSON 数字，19 位，json.Number 保精度）。
		id = mapNum(m, "tweet_id", "id_str", "conversation_id", "post_id", "id")
	}
	pageTitle = mapStr(m, "title")
	return who, id, pageTitle
}

func mapStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// kwInt 从文件条目的 kwdict 里取整型尺寸（width/height），json.Number 保精度。
func kwInt(m map[string]any, key string) int {
	if v, ok := m[key].(json.Number); ok {
		n, err := strconv.Atoi(string(v))
		if err == nil {
			return n
		}
	}
	return 0
}

func mapNum(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(json.Number); ok && string(v) != "" && string(v) != "0" {
			return string(v)
		}
	}
	return ""
}

func dictStr(m map[string]any, key string, keys ...string) string {
	if d, ok := m[key].(map[string]any); ok {
		return mapStr(d, keys...)
	}
	return ""
}

// buildTitle 拼「who · id」，谁和号都没有才退到页面标题。分隔符用 " · "：
// 存图时 sanitizeFolder 会把它收掉，剩下的空格是天然分隔。
func buildTitle(who, id, pageTitle string) string {
	parts := make([]string, 0, 2)
	if who != "" {
		parts = append(parts, who)
	}
	if id != "" {
		parts = append(parts, id)
	}
	if t := strings.Join(parts, " · "); t != "" {
		return t
	}
	if pageTitle != "" {
		return pageTitle
	}
	return "未命名"
}

// ThumbURL 供勾选器预览。X 的 name=orig 是原图级体积，预览换成 name=small
// （官方便携档位，无签名参数）；Instagram 的签名 URL 一个字符都不能动
// （动了就 404），原样返回。
func ThumbURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (!strings.HasSuffix(u.Host, ".twimg.com") && u.Host != "twimg.com") {
		return raw
	}
	q := u.Query()
	if q.Get("name") != "" && q.Get("name") != "small" {
		q.Set("name", "small")
		u.RawQuery = q.Encode()
		return u.String()
	}
	return raw
}
