package server

import (
	"context"
	"log"
	"nagi/internal/textutil"
	"net/http"
	"strings"
	"time"

	"nagi/internal/cookies"
	"nagi/internal/errorsx"
	"nagi/internal/gallerydl"
	"nagi/internal/model"
	"nagi/internal/ytdlp"
)

// ---------- parse ----------

type parseIn struct {
	URL          string `json:"url"`
	Playlist     bool   `json:"playlist"`
	AcceptImages bool   `json:"accept_images"`
}

// probeBudget is how long one parse may take.
//
// 默认 4 分钟是给 niconico 生放送那种要先走一次 wss 握手的直播留的。但图文
// 站点不该享受这个额度：Instagram 的多图帖会被 yt-dlp 当成一个播放列表，
// 逐条去试、每条都回一句「No video formats found」，试完十几张图就两三分钟
// 过去了，而它最后本来就要落到图片通道。这类站点 60 秒足够——真有视频
// （Reels 之类）也早该出结果，超时只是提前交棒给图片识别。
func probeBudget(rawurl string) time.Duration {
	if errorsx.ImageCapable(rawurl) {
		return 60 * time.Second
	}
	return 240 * time.Second
}

// presetOf/selectorOf —— 单发与批量两条入队路共用的档位兜底与勾选裁剪（11-29 审查 D3）。
func presetOf(p string) string {
	if p == "" {
		return "balanced"
	}
	return p
}

func selectorOf(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

// normalizeURL 折回规范形态（页面壳地址→台账唯一键，ytdlp.CanonicalURL）并验证；
// 验证失败时已写好 400，返回 false——与 decodeBody 同约定。/api/parse 与
// /api/tasks 两条入队路序幕逐字同（11-29 审查 D4），收成一处。
func normalizeURL(w http.ResponseWriter, raw string) (string, bool) {
	u := ytdlp.CanonicalURL(raw)
	if ok, why := ytdlp.ValidateURL(u); !ok {
		writeErr(w, http.StatusBadRequest, why)
		return "", false
	}
	return u, true
}

// diagnosticTail 保留原始报错的尾部（yt-dlp 的结论在最后几行），并额外把
// 会被裁掉的关键诊断行挑到前面。12-11 实报：两轮 Raw 合并后共约 2900 字，
// 救援轮开头的 "HTTP Error 429" 正好落在末 2000 字之外，界面与日志 brief
// 只剩 cookies 轮换那半句 —— 于是「被限流」被读成了「登录态问题」。
// 只挑限流/cookies 轮换/求解链路这几类硬证据行，其余一律不上提，免得把
// 一大段堆栈又塞回界面。
func diagnosticTail(raw string, n int) string {
	rs := []rune(raw)
	if len(rs) <= n {
		return raw
	}
	tail := string(rs[len(rs)-n:])
	var keep []string
	for _, ln := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(ln)
		if line == "" || (!errorsx.ShouldHoldRetry(line) && !hasSolverEvidence(line) &&
			!errorsx.PotProviderFailed(line)) {
			continue
		}
		if strings.Contains(tail, line) {
			continue // 已经在尾部里，别重复一遍
		}
		keep = append(keep, line)
		if len(keep) >= 8 {
			break
		}
	}
	if len(keep) == 0 {
		return tail
	}
	return strings.Join(keep, "\n") + "\n--- 原始报错尾部 ---\n" + tail
}

// beginParse/endParse 是解析单飞闸的两端。键用 normalizeURL 之后的规范形态，
// 免得同一条链接的不同写法各占一个槽。返回 false 表示已有一次解析在跑。
func (s *Server) beginParse(u string) bool {
	s.parseMu.Lock()
	defer s.parseMu.Unlock()
	if s.parseInFlight == nil {
		s.parseInFlight = map[string]bool{}
	}
	if s.parseInFlight[u] {
		return false
	}
	s.parseInFlight[u] = true
	return true
}

func (s *Server) endParse(u string) {
	s.parseMu.Lock()
	defer s.parseMu.Unlock()
	delete(s.parseInFlight, u)
}

var (
	scanPost  = gallerydl.ScanContext
	probeLink = ytdlp.ProbeWithContext
)

func (s *Server) handleParse(w http.ResponseWriter, r *http.Request) {
	extensionOrigin(w, r) // 扩展的「交给 nagi 录制」走这里；同源 UI 无 Origin 或本机，不加头
	var body parseIn
	if !decodeBody(w, r, &body) {
		return
	}
	rawInput := strings.TrimSpace(body.URL)
	u, ok := normalizeURL(w, body.URL)
	if !ok {
		return
	}
	settings := s.Settings()
	// 分享短链（t.co / b23.tv / v.douyin.com / vm.tiktok.com…）先跟随跳转拿到真实
	// 页面地址，再折规范形态；展开失败就原样往下走，不让识别卡在短链这一层。
	if isShortLink(u) {
		if target := resolveShortLink(r.Context(), u, settings); target != u {
			if ok, _ := ytdlp.ValidateURL(target); ok {
				u = ytdlp.CanonicalURL(target)
			}
		}
	}
	body.URL = u
	if !s.beginParse(body.URL) {
		writeErr(w, http.StatusConflict, "这条链接正在解析中；等上一次结束再试")
		return
	}
	defer s.endParse(body.URL)

	// adviceImageScan 是 no_video 转图片流程的唯一 advice（11-22 审查：两处各写
	// 一份正是 run.go 警示过的漂移形状）。
	const adviceImageScan = "这条链接是图文内容，下面直接勾选页面里的图片即可"

	// 图文动态这类链接 yt-dlp 压根没有适配器，跑一次只会白白等上几十秒
	// 再回一句「不支持该站点」。与其消耗耐心，不如直说原因并交给取图通道。
	if errorsx.KnownImageOnly(body.URL) {
		log.Printf("解析跳过 %s [no_video] 图文内容，yt-dlp 无对应适配器", body.URL)
		out := map[string]any{
			"ok": false, "code": "no_video", "kind": "notice",
			"error":  "未找到视频 · 已改为识别图片",
			"advice": adviceImageScan,
		}
		if u != rawInput {
			out["resolved_url"] = u
		}
		writeJSON(w, http.StatusOK, out)
		return
	}

	// 抖音图文帖在 /video/<id> 形态下也常见（网页地址栏与 modal_id 折规范后
	// 都是 /video/）。yt-dlp 会把它的背景音乐 mp3 当视频解析「成功」，于是永远
	// 进不了图片通道。先问一次详情接口：images 非空就是图文，直接给勾选器或
	// no_video 提示；详情接口失败（cookies/网络）不阻断正常视频探测。
	if gallerydl.DouyinPost(u) && !gallerydl.DouyinNote(u) {
		started := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		sc, err := scanPost(ctx, u, settings)
		cancel()
		if r.Context().Err() != nil {
			return
		}
		if err == nil && sc.PureImages && len(sc.Items) > 0 {
			if body.AcceptImages && !body.Playlist {
				writeImagePicker(w, u, sc, time.Since(started))
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "code": "no_video", "kind": "notice",
				"error": "未找到视频 · 已改为识别图片", "advice": adviceImageScan,
			})
			return
		}
		if err != nil {
			log.Printf("抖音图文预判失败 %s：%v", redactURL(u), err)
		}
	}

	// 仅取材页接收图片；预扫和视频探测都跟随请求取消。
	var images gallerydl.Result
	var scanTime time.Duration
	if body.AcceptImages && !body.Playlist && gallerydl.InstagramPost(u) {
		started := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		sc, err := scanPost(ctx, u, settings)
		cancel()
		if r.Context().Err() != nil {
			return
		}
		scanTime = time.Since(started)
		if err == nil && sc.PureImages {
			writeImagePicker(w, u, sc, scanTime)
			return
		}
		// 预扫超时但已解析出部分清单时留着，视频探测确认 no_video 后直接复用。
		if len(sc.Items) > 0 {
			images = sc
		}
		log.Printf("Instagram 预扫转视频探测：%v", scanTime.Round(time.Millisecond))
	}
	started := time.Now()
	preview, _, fail := probeLink(r.Context(), body.URL, settings, probeBudget(body.URL))
	log.Printf("视频探测 %s：%v", cookies.SiteOf(u), time.Since(started).Round(time.Millisecond))
	if fail != nil {
		// ⚠ 这一处是**保留尾部**（yt-dlp 的结论几乎总在最后几行），与
		// textutil.Clip（取头部）行为相反，别顺手换成 Clip。2000 字而不是
		// 旧的 600：删掉 --no-warnings 后，求解器堆栈 + 5 条 WARNING 一起进来，
		// 裁到 600 会把最关键的 "Missing required Data Sync ID" 切掉（11-29）。
		// 12-11 又发现纯尾部裁剪不够：两轮 Raw 合并后，救援轮开头的 429
		// WARNING 被末 2000 字切掉，界面只剩 cookies 轮换那半句，日志 brief
		// 也跟着丢证据。diagnosticTail 会把分散的诊断行先挑出来再补尾部。
		raw := diagnosticTail(fail.Raw, 2000)
		brief := strings.Join(strings.Fields(raw), " ")
		brief = textutil.Clip(brief, 400, "")
		// 「不支持 / 取不到」不等于这条链接没东西可拿：Instagram 图帖、
		// B 站图文动态都属于这一类。换成 no_video，前端才会接着去扫图片。
		code := errorsx.Reclassify(fail.Code, body.URL)
		// yt-dlp 失败时 stdout 里仍可能带着规范页面地址：Instagram /share/<码>
		// 被跟随跳转展开成 /p/<短码>/ 后因图片帖无视频格式而退出非零，但 JSON 的
		// webpage_url 就是 gallery-dl 认得的帖子地址（/share/ 过不了它的门槛）。
		resolved := strings.TrimSpace(fail.ResolvedURL)
		if resolved != "" {
			resolved = gallerydl.Canonical(resolved)
		}
		if resolved == "" {
			resolved = body.URL
		}
		if code == "no_video" && len(images.Items) > 0 {
			// 预扫阶段用的是原始链接（可能是 /share/ 短链），探测已带回规范帖子
			// 地址时优先用它做来源：后续预览/出处/保存都以帖子地址为准。
			source := u
			if resolved != body.URL && gallerydl.Scannable(resolved) {
				source = resolved
			}
			writeImagePicker(w, source, images, scanTime)
			return
		}
		if code == "no_video" && resolved != body.URL && body.AcceptImages && !body.Playlist &&
			gallerydl.InstagramPost(resolved) {
			// 预扫阶段还认不出 /share/ 这种短链，现在拿规范地址补扫一次；命中就
			// 直接进图片选择器，不再让前端拿原链接去撞一道必然被拒的门槛。
			started := time.Now()
			ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
			sc, err := scanPost(ctx, resolved, settings)
			cancel()
			if r.Context().Err() != nil {
				return
			}
			if err == nil && len(sc.Items) > 0 {
				writeImagePicker(w, resolved, sc, time.Since(started))
				return
			}
			log.Printf("Instagram 分享链接补扫未命中 %s：%v", redactURL(resolved), err)
		}
		log.Printf("解析失败 %s [%s] %s", redactURL(body.URL), code, brief)
		// 取不到视频本身不是故障：图文链接去扫图片，没在播的直播间直说原因。
		// 这两类都不该亮红字，交给提示卡；别的一字不改，照旧报错。
		msg, advice, kind := fail.Error, fail.Advice, ""
		switch code {
		case "no_video":
			kind, msg = "notice", "未找到视频 · 已改为识别图片"
			if advice == "" {
				// 话术只有一份（与上面 KnownImageOnly 短路那处共用），别再各写一份。
				advice = adviceImageScan
			}
		case "live_idle":
			// 话术只有一份：errorsx 表里那句。以前这里另写了一遍，改了表这边
			// 不会跟着动，同一个码在界面上就出现两种说法（自研取流也读同一份）。
			kind = "notice"
			msg, advice = errorsx.Verdict(code)
		}
		// 11-29 全修 P0：以前 need_login / no_format 一律覆盖成「出口 IP 被
		// 拉黑，换住宅 IP」，而实际的失败是 PO token / JS 求解链路。分流逻辑
		// 收进 helper，便于回归测试钉住「没有证据时不许提 IP」这条底线。
		advice = parseAdviceByEvidence(code, body.URL, fail, advice)
		out := map[string]any{
			"ok": false, "error": msg, "code": code, "advice": advice, "raw": raw,
		}
		if kind != "" {
			out["kind"] = kind
		}
		// 没在服务端补扫（扩展请求 / 非 Instagram）时把规范地址交回前端：
		// 后面的图片扫描得用 /p/… 这类帖子地址，原始 /share/ 或短链过不了门槛。
		if resolved != rawInput && gallerydl.Scannable(resolved) {
			out["resolved_url"] = resolved
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	preview.Playlist = body.Playlist || preview.PlaylistCount > 1
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "preview": preview})
}

// ---------- parse advice（11-29 全修 P0） ----------

// solverEvidence 是「这次失败已在解析链路里确诊」的硬证据。命中任一条，
// 就绝不把处置指向出口 IP：换节点对求解器崩溃、缺 Data Sync ID、只剩
// storyboard 图这些故障没有任何作用，只会让人反复重试、加重风控判定。
var solverEvidence = []string{
	"data sync id",
	"challenge solving failed",
	"solving failed",
	"only images are available",
	"sabr",
	"addondisposecallback",
	"challenge requests using",
}

func hasSolverEvidence(raw string) bool {
	low := strings.ToLower(raw)
	for _, frag := range solverEvidence {
		if strings.Contains(low, frag) {
			return true
		}
	}
	return false
}

// parseAdviceByEvidence 决定解析失败时界面该说什么。
//
// 12-12 一手复测后的分层（推翻 12-11「这次是限流」的结论）：该出口稳定回
// LOGIN_REQUIRED，watch 页 HTTP 200 且无 429；429 只是 12-11 两轮夹带的伴随
// 症状，另一个独立故障是 PO token 边车 BotGuard 初始化失败。所以：
//  1. 求解器 / token 专用码 → 原样用 errorsx 的处置，不提 IP；
//  2. 原始报错带边车失败证据 → 说清 BotGuard（优先级高于求解器证据与
//     "Sign in to confirm"），别让人去换节点；
//  3. 原始报错带求解链路证据 → 同样不提 IP（哪怕分类落回 no_format）；
//  4. cookies 轮换 / 限流证据 → 只作为伴随信息（重导凭证、别连打），
//     绝不把整段混合报错定性成「被限流，歇几十分钟就好」；
//  5. 明确人机验证原话且 PO token 已试过 → 才谈出口 IP 信誉，并限定
//     「换同类型数据中心 IP 不解决」。
//
// ③ 与 ④ 可能同时成立：此时必须补回「依赖坏了要升级」那一句。
func parseAdviceByEvidence(code, rawURL string, fail *model.ProbeError, base string) string {
	if fail == nil {
		return base
	}
	// 抖音点播带项目自带的 douyin-argus 插件后，详情接口只在 cookies 缺失/过期
	// （UIFID 拿不到）时才会回 "Fresh cookies"；这里直接给出补 cookies 的做法。
	if code == "cookies_stale" && cookies.SiteOf(rawURL) == "douyin" {
		return "抖音点播需要有效的站点 cookies：详情接口的 Argus 校验会检查 UIFID。" +
			"先在浏览器打开并登录 douyin.com，点扩展的「发送全部 cookie」再重新解析；" +
			"仍不行时在播放页点扩展的「发给 nagi 下载」抓直链；抖音直播链接仍走内置取流"
	}
	if cookies.SiteOf(rawURL) != "youtube" {
		return base
	}
	switch code {
	case "js_solver_outdated", "pot_data_sync", "no_media_formats", "sabr_only",
		"need_js_runtime":
		return base
	}
	// 边车硬证据排在最前：它比求解器证据与 "Sign in to confirm" 都更接近
	// 这次失败的根因（12-12 直接调 bgutil-pot.exe 拿到的失败链）。
	if errorsx.PotProviderFailed(fail.Raw) {
		return "PO token 组件初始化失败（BotGuard 没启动），这次重试救不回来。" +
			"先看任务日志里 PO token 组件的告警；这不是画质、cookies 或求解脚本的问题。" +
			"报错里若还夹着 HTTP 429，那只是同一出口被风控的伴随迹象，别连着重试"
	}
	if hasSolverEvidence(fail.Raw) {
		if errorsx.RateLimitEvidence(fail.Raw) {
			return base + "另外任务日志里还有 JS 求解 / PO token 的证据：这一类要靠升级 yt-dlp 与 EJS 求解脚本" +
				"（设置页「检查更新」）并清掉旧的求解缓存，换节点、重新导入 cookies 都不起作用；" +
				"报错里的限流只是伴随迹象，别连着重试"
		}
		return base
	}
	if errorsx.CookieRotatedEvidence(fail.Raw) {
		return "YouTube 明说这份 cookies.txt 已失效（浏览器侧把登录凭证轮换了）：" +
			"重新导出该站 cookies.txt 并导入，设置页显示的「几天前更新」只是文件写入时间，不代表站点侧仍认这份凭证。" +
			"注意凭证新鲜也不能保证过人机验证（实测全套登录态仍可能被挡），别连着重试"
	}
	if errorsx.RateLimitEvidence(fail.Raw) {
		return "任务日志里有 HTTP 429 / 限流迹象，但这通常只是出口 IP 信誉风控的一种回法，" +
			"不等于「单纯请求太快」：同一出口有时页面能正常打开、没有 429，仍会被要求登录。" +
			"别连着重试（必要时把并发降到 1），先看任务日志排除求解器与 PO token 组件故障，" +
			"再核对设置页的实测出口 IP；换成同类型的数据中心节点不会改变判定"
	}
	if code != "need_login" && code != "no_format" {
		return base
	}
	low := strings.ToLower(fail.Raw)
	botWall := strings.Contains(low, "sign in to confirm") ||
		strings.Contains(low, "captcha challenge")
	if !botWall {
		// 泛化的 no_format 不是「IP 被拉黑」的证据：它也可能只是选错画质。
		return base
	}
	switch {
	case fail.PotTried:
		return "这次确实撞上了 YouTube 的登录/人机验证墙，PO token 也送出过仍被挡；" +
			"在排除任务日志里的求解器崩溃、Data Sync ID 缺失与 BotGuard 失败之后，才轮到怀疑出口 IP 信誉。" +
			"换节点前先确认代理的实测出口 IP 真变了（设置页能看到）；" +
			"换到另一个数据中心 / 云厂商节点通常仍是同类 ASN，判定不会变，住宅或移动出口才是有效变量。同一条出口短期内别连着试"
	case cookies.Exists("youtube"):
		return "cookies 已在用仍撞上人机验证墙：先核对实测出口 IP，再排除求解器 / PO token 组件故障，" +
			"之后才考虑换节点（同类数据中心节点多半无效）；PO token 重试会在解析时自动接管（设置页可关）"
	}
	return base
}
