// Package errorsx turns raw yt-dlp output into a code plus an actionable hint.
package errorsx

import (
	"net/url"
	"regexp"
	"strings"

	"nagi/internal/textutil"
)

// tiktokPhotoPathRe 与 gallerydl 的 ttPhotoRe 等价（只看 path，host 另行判断）：
// 必须是 /@用户/photo/<数字> 的帖子级地址。两者必须同一判据——errorsx 若用
// strings.Contains(path, "/photo/")，像 /@u/video/1/photo/1 会被判成「已改识图」
// 而图片门槛拒绝，用户就会看到一次没有后续的失败。
var tiktokPhotoPathRe = regexp.MustCompile(`^/@[a-z0-9_.-]+/photo/[0-9]+/?$`)

// douyinPostPathRe 只认抖音帖子级 /video/<id>（/note/ 另由 KnownImageOnly 覆盖）。
// 不能按整站 douyin.com 放行：主页、直播间取不到内容会被误改成 no_video，
// 且 probeBudget 会把它们从 240 秒压到 60 秒。
var douyinPostPathRe = regexp.MustCompile(`^/(?:video|note)/[0-9]+/?$`)

type pattern struct {
	frag   string
	code   string
	text   string
	advice string
}

var patterns = []pattern{
	// ⚠ 12-12 一手复测（绕过本程序分类，直接跑 yt-dlp -v 与 bgutil-pot.exe）：
	// 该链接在 13.213.73.68（AWS 新加坡）出口下稳定回 LOGIN_REQUIRED，watch 页
	// 当时 HTTP 200、没有 429；12-11 日志里那两处 "HTTP Error 429" 是间歇性的
	// **伴随症状**，不是根因。真正有两个独立故障：
	//   ① 出口 IP 信誉：tv_samsung / visionos / web 客户端一律 LOGIN_REQUIRED，
	//      yt-dlp 最后只吐 "Sign in to confirm you're not a bot"；
	//   ② PO token 边车：BotGuard 初始化打不通 jnn/Create（3 次约 10s 超时），
	//      铸不出 token，救援轮必然失败 —— 而这条 WARNING 以前没有任何判据。
	// 判据表按**可操作性**排序：边车挂了先说边车（能修），再谈人机验证墙；
	// rate_limited / cookies_rotated 组放在 "Sign in to confirm" 之后，避免把
	// 一段混合报错整体说成「被限流，歇几十分钟就好」而把真实病因盖掉。
	{"Error fetching PO Token from", "pot_bgutil_failed",
		"YouTube 的 PO token 组件初始化失败（BotGuard 没启动），这次重试救不回来",
		"看任务日志里 PO token 组件的告警：常见是 BotGuard 连不上 YouTube 的验证服务（约 10 秒超时三次）。" +
			"这不是画质、cookies 或求解脚本的问题，换节点前先确认这一类；报错里若还夹着 HTTP 429，那只是伴随迹象，别连着重试"},
	{"_get_pot_via_cli failed", "pot_bgutil_failed",
		"YouTube 的 PO token 组件初始化失败（BotGuard 没启动），这次重试救不回来",
		"看任务日志里 PO token 组件的告警：常见是 BotGuard 连不上 YouTube 的验证服务（约 10 秒超时三次）。" +
			"这不是画质、cookies 或求解脚本的问题，换节点前先确认这一类；报错里若还夹着 HTTP 429，那只是伴随迹象，别连着重试"},
	{"Failed to initialize BotGuard worker", "pot_bgutil_failed",
		"YouTube 的 PO token 组件初始化失败（BotGuard 没启动），这次重试救不回来",
		"看任务日志里 PO token 组件的告警：常见是 BotGuard 连不上 YouTube 的验证服务（约 10 秒超时三次）。" +
			"这不是画质、cookies 或求解脚本的问题，换节点前先确认这一类；报错里若还夹着 HTTP 429，那只是伴随迹象，别连着重试"},
	{"Cannot get BotGuard expiry info", "pot_bgutil_failed",
		"YouTube 的 PO token 组件初始化失败（BotGuard 没启动），这次重试救不回来",
		"看任务日志里 PO token 组件的告警：常见是 BotGuard 连不上 YouTube 的验证服务（约 10 秒超时三次）。" +
			"这不是画质、cookies 或求解脚本的问题，换节点前先确认这一类；报错里若还夹着 HTTP 429，那只是伴随迹象，别连着重试"},
	{"api/jnn/v1/Create", "pot_bgutil_failed",
		"YouTube 的 PO token 组件初始化失败（BotGuard 没启动），这次重试救不回来",
		"看任务日志里 PO token 组件的告警：常见是 BotGuard 连不上 YouTube 的验证服务（约 10 秒超时三次）。" +
			"这不是画质、cookies 或求解脚本的问题，换节点前先确认这一类；报错里若还夹着 HTTP 429，那只是伴随迹象，别连着重试"},
	{"Sign in to confirm", "need_login", "站点要求登录态", "用浏览器扩展导出 cookies.txt，再在设置页导入"},
	{"captcha challenge before playback", "need_login", "站点要求登录态",
		"用浏览器扩展导出 cookies.txt，再在设置页导入"},
	// cookies 轮换：12-11 那轮夹带过，但 12-12 实测 cookie 全套新鲜（61 个、
	// 0 个过期）仍 LOGIN_REQUIRED，所以它是次因，排在人机验证墙之后。
	{"cookies are no longer valid", "cookies_rotated",
		"站点说这份 cookies.txt 已经失效（浏览器侧把登录凭证轮换了）",
		"重新导出该站 cookies.txt 并导入；设置页显示的「几天前更新」只代表文件写入时间，不代表站点侧仍认这份凭证"},
	{"have likely been rotated", "cookies_rotated",
		"站点说这份 cookies.txt 已经失效（浏览器侧把登录凭证轮换了）",
		"重新导出该站 cookies.txt 并导入；设置页显示的「几天前更新」只代表文件写入时间，不代表站点侧仍认这份凭证"},
	// 11-29 全修：YouTube SABR / PO token 链路的四类证据。此前 conf 里的
	// --no-warnings 把这些 WARNING 全吞了，程序只看得到最后一句
	// "Requested format is not available"，于是表里所有精确判据都成了死规则，
	// UI 再把「所选画质不存在」一路解释成「出口 IP 被拉黑，换住宅 IP」。
	// 判据按**可操作性**排序：先认出求解器崩了（换 IP / 换 cookies 都救不了，
	// 只能升级依赖），再认 token 绑定问题，最后才是「一个格式都没有」这个症状。
	// ⚠ 这些码都不在 engine 的 fallbackCodes 里：降级到浏览器走的是同一个出口，
	// 同一份 cookies，白起一次 Chrome 只会把失败拖慢。
	// ⚠ 12-13 顺序修正（识别不稳定的根因）：Classify 是整段 raw 按表**首个命中**，
	// 而 probeOnce 只留 tail(raw, 4000)。这八条原先排在限流组之后，于是同一次失败
	// 里既有 "HTTP Error 429" 又有 "Missing required Data Sync ID" /
	// "Only images are available" 时恒判 rate_limited：rescueApplies 白名单不含
	// 它 → 救援轮不跑、边车/求解器 WARNING 进不了 Raw，界面写「被限流，歇几十分钟」；
	// raw 超 4000 rune 把 429 行裁掉后，同一个故障又变成 pot_data_sync /
	// js_solver_outdated ⇒ 同一故障两种判定、时好时坏。整块上移到限流组之前，
	// 让硬证据恒定压过伴随症状；need_login 与 pot_bgutil_failed 仍更靠前，
	// 「429 不得排到 Sign in to confirm 前」的既有纪律不变。
	{"addOnDisposeCallback is not a function", "js_solver_outdated",
		"yt-dlp 的 JS 挑战求解脚本与当前播放器脚本不兼容，n/sig 签名解不开",
		"升级 yt-dlp 与 EJS 求解脚本（设置页「检查更新」），并清掉旧的求解缓存后重跑；换出口 IP、重新导入 cookies、改画质都解决不了这一类故障"},
	{"challenge requests using", "js_solver_outdated",
		"yt-dlp 的 JS 挑战求解脚本与当前播放器脚本不兼容，n/sig 签名解不开",
		"升级 yt-dlp 与 EJS 求解脚本（设置页「检查更新」），并清掉旧的求解缓存后重跑；换出口 IP、重新导入 cookies、改画质都解决不了这一类故障"},
	{"Signature solving failed", "js_solver_outdated",
		"yt-dlp 的 JS 挑战求解脚本与当前播放器脚本不兼容，n/sig 签名解不开",
		"升级 yt-dlp 与 EJS 求解脚本（设置页「检查更新」），并清掉旧的求解缓存后重跑；换出口 IP、重新导入 cookies、改画质都解决不了这一类故障"},
	{"Missing required Data Sync ID", "pot_data_sync",
		"PO token 生成失败（缺少必要信息）",
		"升级 yt-dlp 后再试；解析时需要读取 YouTube 观看页，当前版本已保留这一步，不用改设置。仍出现就按 yt-dlp 的提示处理"},
	{"Only images are available", "no_media_formats",
		"YouTube 只回了封面/预览图，没有可用的音视频格式",
		"这不是画质选错：媒体流被整批跳过了。看任务日志里的 WARNING 定位是求解器还是 PO token；升级 yt-dlp / EJS 求解脚本后再试，换出口 IP 无效"},
	{"YouTube is forcing SABR streaming", "sabr_only",
		"YouTube 强制 SABR 流，当前 yt-dlp 拿不到媒体格式",
		"升级 yt-dlp 与 EJS 求解脚本组合；换客户端（tv / mweb）与换节点在本机实测都绕不过去"},
	{"n challenge solving failed", "need_js_runtime", "YouTube 签名没解开，只剩封面图", "本机需有 Node.js；首次解析还要能访问 GitHub 取 EJS 求解脚本"},
	// 限流组排在 need_login 与上面八条求解器 / PO token 硬证据之后：429 与
	// "Sign in to confirm" 同现时，主因是出口 IP 信誉 / BotGuard，429 只说明这次
	// 请求也被配额挡了一下；与求解器 WARNING 同现时同理，它只是伴随症状。判据仍要
	// 写成完整的 "HTTP Error 429"：真实报错里到处是数字（time=00:04:29、视频 id、
	// 端口号），裸子串会误伤。
	{"HTTP Error 429", "rate_limited", "请求过于频繁，被限流", "停止连续重试；歇一会儿（几十分钟）再跑，必要时把并发降到 1"},
	// 分轨直播那条 ffmpeg 通路自己发的话。必须排在 `HTTP Error 403` 前面：
	// 同一次失败里 ffmpeg 的 "[https] HTTP error 403 Forbidden" 也在 blob 里，
	// 而 patterns 是按顺序**首个命中**，排在后面就永远轮不到这句（10-30 补）。
	// 它也不能落进 `forbidden` —— 那个码在降级白名单里，会白起一次浏览器通道，
	// 而浏览器走的是同一个出口，403 照旧。
	{"分轨直播的清单打不开", "manifest_stale", "分轨直播的清单打不开（签名过期，或没带该站登录态）",
		"重新粘贴链接解析一次（清单签名实测 24 小时过期）；没导入该站 cookies.txt 的先去设置页导入"},
	// B站 风控拦截。**必须排在 `HTTP Error 4` 前面** —— "HTTP Error 412" 里就含
	// "HTTP Error 4"，而 patterns 是首个命中，排在后面会被 client_error 抢走，
	// 然后给一句"链接或参数无效"，把人引去改链接（链接根本没坏）。
	// 参考 BililiveRecorder 的 Http412Exception：它把 412 单独认出来并熔断 2 分钟。
	// **这里只认识别、不抄熔断** —— 用户明确否掉过会拦住他重试的冷却/计时器。
	// 也不进降级白名单：换浏览器走的是同一个出口，照样被拦。
	{"HTTP Error 412", "ip_blocked", "站点风控拦了这次请求（HTTP 412）",
		"不是链接坏了：换个出口再试，或导入该站 cookies.txt（带登录态通常更容易过）；本机直连与走代理对 B站 是同一个 IP，换代理端口本身不解决风控"},
	{"request is blocked by server", "ip_blocked", "站点风控拦了这次请求（HTTP 412）",
		"不是链接坏了：换个出口再试，或导入该站 cookies.txt（带登录态通常更容易过）；本机直连与走代理对 B站 是同一个 IP，换代理端口本身不解决风控"},
	// B站 房间接口自己的业务码。参考项目把这两个排除在"请求失败"之外，因为它们
	// 不是网络问题：房间加密要登录态、房间不存在就是真没有。落到 network 会给出
	// "检查代理地址与端口"这种完全无关的建议。
	// ⚠ 这两个码取自参考项目的排除表，**nagi 自己的日志里还没出现过**（没撞过），
	// 所以是按协议补的识别，不是实测复现过的症状。
	{"19002005", "room_encrypted", "这个直播间已加密", "需要该房间的观看权限：导入对应账号的 cookies.txt 再试"},
	{"19002000", "room_missing", "直播间不存在或初始化数据取不到", "核对房间号；主播可能已下播并关闭了直播间"},
	// 下面两条必须排在 forbidden/timeout/network 这些宽模式**之前**：一旦报错被
	// 包装（"Unable to download webpage: …"），宽模式先命中就会给出无关建议，
	// cookies_stale 还会因 network 在降级白名单里而白起一次浏览器通道——同一个
	// 出口，cookie 不会变新鲜。这正是当年 manifest_stale 排位那课的同款。
	{"Fresh cookies", "cookies_stale", "站点要求新鲜的 cookies（cookies 过期或站点风控拦截）",
		"重新导出该站 cookies.txt 再解析；抖音点播还要确保 cookies 里有 UIFID（先在浏览器打开过 douyin.com，再用扩展发送）"},
	// B站 直播只给了 fmp4 档时（选择器已先排除 fmp4，走到这里=全场只有它），
	// 这版 yt-dlp 出于安全拒绝下载。别落 raw：一句话说清是容器问题，跟网络无关。
	// 也要在 no_format 之前——拒绝文案里也可能夹带"Requested format"字样。
	{"is unusual and will be skipped for safety", "fmp4_refused", "这个房间/时段只提供了 fmp4 容器的流，当前 yt-dlp 拒绝下载",
		"升级 yt-dlp（设置里的「检查更新」）可能放开；或换个时段再解析试试"},
	// ffmpeg 直下流地址（handoff / 分轨）打开输入时 CDN 回的 403，措辞是
	// "Server returned 403 Forbidden (access denied)"，不是 yt-dlp 的
	// "HTTP Error 403" —— 光靠下面那条认不出来，会落到 raw 只剩一句"原始报错
	// 已保留在任务日志"（11-17 实锤）。这种 403 几乎都是签名地址过期或没带
	// 该站登录态，换浏览器走的是同一个出口、解决不了，所以**不进降级白名单**，
	// 也不复用 forbidden（它在白名单里会白起一次 Chrome）。给能动手的处置。
	{"Server returned 403", "stream_403", "流地址被 CDN 拒绝（403）：签名已过期，或没带该站登录态",
		"回到浏览器把视频重新播一下、再点一次「发给 nagi 下载」（重新签名拿新地址）；仍不行就在设置页导入该站 cookies.txt"},
	{"HTTP Error 403", "forbidden", "被拒绝访问（权限或地区）", "确认是否需要会员、是否需要该地区的出口 IP"},
	{"not available in your country", "geo_block", "内容在当前地区不可用", "换成内容所在国家/地区的节点，或放弃该源；TikTok 对出口国家/地区尤其敏感"},
	{"not available in your region", "geo_block", "内容在当前地区不可用", "换成内容所在国家/地区的节点，或放弃该源；TikTok 对出口国家/地区尤其敏感"},
	{"available in your country", "geo_block", "内容在当前地区不可用",
		"换成内容所在国家/地区的节点，或放弃该源；TikTok 对出口国家/地区尤其敏感"},
	{"not available from your location", "geo_block", "内容在当前地区不可用",
		"换成内容所在国家/地区的节点，或放弃该源；TikTok 对出口国家/地区尤其敏感"},
	// TikTok 的部分接口直接回中文"地区不支持"，不经过 country/region 的英文串。
	{"地区不支持", "geo_block", "内容在当前地区不可用", "换成内容所在国家/地区的节点，或放弃该源；TikTok 对出口国家/地区尤其敏感"},
	// TikTok 被地区封锁时，页面/接口直接回这句英文（我们自己走 SIGI_STATE 取流
	// 也会撞上）。它是"地区不对"而不是"网络不通" —— 判成 network 会误导人去查
	// 代理端口，而端口其实是通的。
	{"we regret to inform you that we have discontinued operating tiktok", "geo_block",
		"内容在当前地区不可用",
		"换成内容所在国家/地区的节点，或放弃该源；TikTok 对出口国家/地区尤其敏感"},
	// 字节系（抖音 / TikTok）风控：要求过验证、或判"操作频繁"。这两类都不是网络
	// 问题 —— 连着重试只会把一次临时限流坐实成更久的封禁（所以建议里要明确说
	// "不要连续重试"，而不是"换个代理试试"）。
	{"请完成验证", "need_verify", "站点要求先过一次验证",
		"在浏览器里打开该站点（直播间）过一次验证，再重新导入 cookies；不要连续重试"},
	{"安全验证", "need_verify", "站点要求先过一次验证",
		"在浏览器里打开该站点（直播间）过一次验证，再重新导入 cookies；不要连续重试"},
	// 码统一用既有的 rate_limited（见 ShouldHoldRetry 上方那一组）。别再造一个
	// 同义的 rate_limit —— 两个限流码会让人以为有两种不同的限流，而新造的那个
	// 排在后面也永远命中不到。
	// ⚠ 12-13 复查修正：这五条「各站说法」必须留在 need_verify / ip_blocked /
	// cookies_stale / forbidden 等更具体的判据**之后**。上移八条求解器硬证据时
	// 曾把它们一起带到表头，于是「请完成验证 + 操作频繁」「HTTP Error 412 +
	// 操作频繁」「Fresh cookies + 操作频繁」「HTTP Error 403 + too many requests」
	// 全被首个命中抢成 rate_limited，把本轮要修的「限流掩盖根因」重新引了回来。
	// 只有完整的 "HTTP Error 429" 需要压在八条硬证据之后（它在表前段）；这些
	// 宽得多、各站各异的说法要维持 HEAD 的相对位置。
	{"操作频繁", "rate_limited", "请求过于频繁，被限流",
		"停止连续重试；歇一会儿（几十分钟）再跑，必要时把并发降到 1"},
	// 这条覆盖"响应体里有 too many requests、但没有 429 前缀"的情况。串要够具体：
	// 裸的 "many requests" 会误伤。
	{"too many requests", "rate_limited", "请求过于频繁，被限流",
		"停止连续重试；歇一会儿（几十分钟）再跑，必要时把并发降到 1"},
	// 限流的各站说法（11-29 换脸补录）。
	{"this content isn't available. try again later", "rate_limited", "请求过于频繁，被限流",
		"停止连续重试；歇一会儿（几十分钟）再跑，必要时把并发降到 1"},
	{"rate limit exceeded", "rate_limited", "请求过于频繁，被限流",
		"停止连续重试；歇一会儿（几十分钟）再跑，必要时把并发降到 1"},
	{"you have exceeded the rate limit", "rate_limited", "请求过于频繁，被限流",
		"停止连续重试；歇一会儿（几十分钟）再跑，必要时把并发降到 1"},
	{"HTTP Error 404", "not_found", "内容不存在", "检查链接；生放送回看可能已过一周窗口"},
	{"may be deleted or geo-restricted", "not_found", "内容不存在",
		"检查链接；生放送回看可能已过一周窗口"},
	// YouTube 私密/已删视频的原话是 "Video unavailable. This video is private"。
	// 它不含 "Unable to download webpage"，前面各条都匹配不到，此前一直落 raw、
	// 界面只甩一句英文（11-19 实报）。这是站点侧事实，cookie/出口都救不回来，
	// 给句人话让人直接放弃这条，别再去折腾登录态。判据用整句 "this video is
	// private"，不碰宽泛的 "video unavailable"（那条还可能是别的成因）。
	// Instagram 登录墙两脸（11-29 审查 P2-3）：视频位被墙时按无视频处置，
	// 让图文扫描接着试图片——比「视频私密」更接近真相。
	{"rate-limit reached or login required", "no_video", "这条内容没有可下载的视频流",
		"多为纯图片内容，下面已列出页面里的图片可直接勾选下载；若实际有视频，先重新导入该站 cookies.txt 再试"},
	{"restricted video", "no_video", "这条内容没有可下载的视频流",
		"多为纯图片内容，下面已列出页面里的图片可直接勾选下载；若实际有视频，先重新导入该站 cookies.txt 再试"},
	{"this video is private", "video_private", "这个视频已设为私密或已被删除",
		"只有作者本人能看、或已经被删掉了；换一个能正常播放的视频再试，这不是登录或网络的问题"},
	{"members-only", "members_only", "频道会员专属", "该账号需已开通会员，并导入会员态 cookies.txt"},
	{"premium members only", "members_only", "频道会员专属",
		"该账号需已开通会员，并导入会员态 cookies.txt"},
	// 「所选画质不存在」只在真的挑了一档不存在的格式时成立。求解器 / PO token
	// 那组证据排在它前面，确诊为求解器/token 故障时就不会再被这句盖掉。
	{"Requested format is not available", "no_format", "所选画质不存在或站点没给可用格式", "改用「最佳」或更低一档；若任务日志里有求解失败 / 只剩图片的 WARNING，那是解析链路故障，不是画质选错"},
	// 状态码能回来，就说明链路是通的。下面那条 "Unable to download webpage" 必须
	// 排在它们后面，否则 `Unable to download webpage: HTTP Error 400` 会被判成
	// "网络不通"，还因为 network 在 fallbackCodes 里而白起一次 Chrome —— 浏览器
	// 通道发的是同一个请求，照样吃 400。
	{"HTTP Error 400", "bad_request", "站点拒绝了这次请求", "不是网络问题：链接、参数或画质被服务端判定无效。换一档画质、或稍后再试"},
	{"HTTP Error 4", "client_error", "站点认为这个请求有问题", "链接或参数无效；这一类浏览器通道也救不回来"},
	{"HTTP Error 5", "server_error", "站点服务端出错", "等几分钟再重试；不是本机网络或代理的问题"},
	{"timed out", "timeout", "网络超时", "重试或换节点"},
	// 出口在 TLS 握手中途把连接掐了。必须排在 "Unable to download webpage" 之前 ——
	// 那条报错常常长这样：Unable to download webpage: [SSL: UNEXPECTED_EOF_WHILE_READING]，
	// 先命中 network 就会去起浏览器通道（同一个出口，照样断），建议还把人引去
	// "检查代理端口"（端口是通的，是节点把 TLS 掐了）。10-30 用户就是这么被误导的。
	{"unexpected_eof_while_reading", "tls_reset", "出口在握手中途把 TLS 掐断了",
		"换一条节点再试；或在代理客户端里把这个域名改走直连（不是代理端口写错）"},
	{"Unable to download webpage", "network", "网络不通或被重置", "检查代理地址与端口（socks5 比 http 代理更可靠）；连不上时确认代理软件在跑，中断后重跑会续传"},
	{"ERR_PROXY_CONNECTION_FAILED", "network", "网络不通或被重置", "检查代理地址与端口（socks5 比 http 代理更可靠）；连不上时确认代理软件在跑，中断后重跑会续传"},
	{"IncompleteRead", "network", "网络不通或被重置", "检查代理地址与端口（socks5 比 http 代理更可靠）；连不上时确认代理软件在跑，中断后重跑会续传"},
	// 频道存在、但现在没在播。这不是坏了 —— TikTok 的直播适配器这次是真跑通了
	// （10-30 实测 @tv_asahi_news 回的就是这句），所以要说"没在播"，别报成一串英文。
	{"not currently live", "live_idle", "这个直播间现在没在开播", "等开播之后再贴一次链接；直播链接只在播的期间能录"},
	// X Spaces：yt-dlp 的 _VALID_URL 把 id 写死成 13 位且不锚定结尾，14 位的 Space
	// id 会被截掉末位、查到不存在的房间，audioSpace 里便没有 metadata →
	// KeyError('metadata')。这句只会从 yt-dlp 腿冒出来：自研腿把完整 id 原样发给
	// X，不存在截断，同样症状走下面的 space_unavailable（verdict 按码直取，不靠
	// 这张表匹配）。末尾那句"确认是否最新版本"是 yt-dlp 的通用模板，不是结论：
	// 本机打包版与上游 master 这段逐字相同，升级 yt-dlp 修不了（11-13 实测）。
	{"KeyError('metadata')", "space_no_metadata", "X Space 的链接没解析出有效信息",
		"yt-dlp 只认 13 位的 Space id，14 位的新 Space 会被它截掉末位；核对链接完整性，重新导出 X 的 cookies.txt（要带 auth_token 与 ct0），仍不行就换出口节点"},
	// 自研腿的同样症状：X 回了空壳（audioSpace 整个为空，或 audioSpace 在而
	// metadata 为空）。真实成因是 Space 已删除/私密/需要登录 —— 自研不截 id，
	// 截断归因在这里不成立。frag 是我们自己的话，yt-dlp 不会说中文，这一行
	// 不会被 Classify 撞上，只为 verdict("space_unavailable") 提供话术。
	{"找不到这个 Space", "space_unavailable", "X 说查不到这个 Space（可能已删除，或需要登录才能看）",
		"在浏览器里确认这个 Space 还能播放；重新导出 X 的 cookies.txt（要带 auth_token 与 ct0）并导入；仍不行就核对链接完整性"},
	// 回放判词也是 X 亲口给的：state=ended 且 is_space_available_for_replay=false。
	// 等是等不回来的，别和「未开播」混用一句（live_idle 的处置是"等开播"）。
	{"已结束且没有开放回放", "space_ended", "这个 Space 已结束，且没有开放回放",
		"没有回放就录不到历史内容；想录的话要在它开播期间贴链接"},
	{"Unable to extract", "extract_fail", "解析失败", "多半是 yt-dlp 版本过旧，升级后再试"},
	{"Unsupported URL", "unsupported", "暂不支持该站点", "该站需要专用适配器；可在设置里改用浏览器抓流"},
	// ⚠ 只认带空格的完整说法，**绝不能**退回裸 "DRM"：这张表是大小写无关的子串
	// 匹配，三个字母会被**视频 ID** 撞上。11-02 实测：Instagram 图帖里有个子帖叫
	// `DfPQpdrMw6t`，小写后正好含 "drm"，一整条纯图文帖因此被判成"受数字版权保护"，
	// 界面弹出「本项目不处理加密内容」，图片通道根本轮不到。
	// yt-dlp 常见的两种原话都收：`This video is DRM protected`、`protected by DRM`。
	{"drm protected", "drm", "内容受数字版权保护", "本项目不处理加密内容，请在官方客户端观看"},
	{"protected by drm", "drm", "内容受数字版权保护", "本项目不处理加密内容，请在官方客户端观看"},
	{"There is no video in this post", "no_video", "这条内容没有可下载的视频流",
		"多为纯图片内容，下面已列出页面里的图片可直接勾选下载；若实际有视频，先重新导入该站 cookies.txt 再试"},
	{"No video formats found", "no_video", "这条内容没有可下载的视频流",
		"多为纯图片内容，下面已列出页面里的图片可直接勾选下载；若实际有视频，先重新导入该站 cookies.txt 再试"},
	{"No video could be found", "no_video", "这条内容没有可下载的视频流",
		"多为纯图片内容，下面已列出页面里的图片可直接勾选下载；若实际有视频，先重新导入该站 cookies.txt 再试"},
	{"Cookie header", "cookie_invalid", "cookie 无效或已过期", "重新导出 cookies.txt 并导入"},
}

// 12-12 修正：12-11 那版把「含限流 / cookies 轮换证据」当成根因，用它一票否决
// PO token 救援、还让界面说「换节点不解决这一类问题」。一手复测推翻了它：
// 当前 watch 页 HTTP 200、无 429，却稳定 LOGIN_REQUIRED；隔 40 分钟的稀疏请求
// 仍失败，不符合频率模型；换过的两个出口（3.113.250.128 → 13.213.73.68）都是
// AWS 数据中心 ASN。429 是同一道 IP 信誉风控的伴随回法，不是病因。
//
// 所以证据拆成三组各司其职，**别再用 ShouldHoldRetry 去禁救援**：
//   - PotProviderFailed：边车挂了，再跑一轮必然失败且要多等一次超时 → 该拦；
//   - RateLimitEvidence / CookieRotatedEvidence：只用于话术「别连打 / 重导凭证」，
//     以及 diagnosticTail 把被裁掉的证据行上提；
//   - ShouldHoldRetry = 后两组的并集，只表示「这段报错里有伴随证据」。
//
// ⚠ 仍然**不做拦用户手动重试的冷却/计时器**：用户明确否掉过会拦住他重试的
// 机制（见 HTTP Error 412 那条注释）。
var rateLimitEvidence = []string{
	"http error 429",
	"too many requests",
	"rate limit exceeded",
	"you have exceeded the rate limit",
	"操作频繁",
	"this content isn't available. try again later",
}

var rotatedEvidence = []string{
	"cookies are no longer valid",
	"have likely been rotated",
}

var potProviderEvidence = []string{
	"error fetching po token from",
	"_get_pot_via_cli failed",
	"failed to initialize botguard worker",
	"cannot get botguard expiry info",
	"api/jnn/v1/create",
}

var holdRetryEvidence = append(append([]string{}, rateLimitEvidence...), rotatedEvidence...)

func hasAnyEvidence(raw string, frags []string) bool {
	low := strings.ToLower(raw)
	for _, frag := range frags {
		if strings.Contains(low, frag) {
			return true
		}
	}
	return false
}

// ShouldHoldRetry reports whether the raw failure carries rate-limit or rotated
// cookie evidence. It is a **diagnostic** signal only: do not use it to veto the
// rescue pass (12-12 修正，见上方注释)。
func ShouldHoldRetry(raw string) bool { return hasAnyEvidence(raw, holdRetryEvidence) }

// RateLimitEvidence reports the rate-limit-only part of that evidence.
func RateLimitEvidence(raw string) bool { return hasAnyEvidence(raw, rateLimitEvidence) }

// CookieRotatedEvidence reports the specific "browser rotated the cookies"
// warning, so callers can tell a stale-credential failure from plain rate limiting.
func CookieRotatedEvidence(raw string) bool { return hasAnyEvidence(raw, rotatedEvidence) }

// PotProviderFailed reports the BotGuard / bgutil sidecar failure that makes a
// PO-token rescue pass pointless. This is the one evidence set that still
// suppresses an automatic retry.
func PotProviderFailed(raw string) bool { return hasAnyEvidence(raw, potProviderEvidence) }

// Classify returns (code, explanation, advice).
func Classify(message string) (string, string, string) {
	if strings.TrimSpace(message) == "" {
		return "unknown", "未知错误", "查看任务日志末尾"
	}
	low := strings.ToLower(message)
	for _, p := range patterns {
		frag := strings.ToLower(p.frag)
		// 纯数字判据（B站 的房间业务码 19002005 / 19002000）要卡**数字边界**：
		// 裸子串会把"ID 里恰好含这 8 位"当成房间码 —— 和当初裸 "429" 把时间戳
		// 说成限流是同一类错误。
		if isDigits(frag) {
			if !containsDigitToken(low, frag) {
				continue
			}
		} else if !strings.Contains(low, frag) {
			continue
		}
		return p.code, p.text, p.advice
	}
	first := ""
	for _, ln := range strings.Split(message, "\n") {
		if strings.TrimSpace(ln) != "" {
			first = strings.TrimSpace(ln)
			break
		}
	}
	// 认不出来时把 yt-dlp 的原文顶上去是有意的：能命中规则的，前面 patterns
	// 已经翻成中文了，剩下这一条恰恰是"我们也说不上来"，此时一句中文猜测比原文
	// 更误事。（截断按字头算 —— 早先 first[:160] 按字节切，会把日文标题劈成非法
	// UTF-8，屏幕上就是一串替换符。）
	return "raw", textutil.Clip(first, 160, "…"), "原始报错已保留在任务日志"
}

// Verdict 按**码**取那句结论与处置。给"码不是从报错文本里认出来的、而是调用方
// 自己判定"的路用 —— 自研取流判出的未开播、地区封锁就是这一类：它们没有 yt-dlp
// 的原文可匹配，但同一句话不该在两个包里各写一份（改了这边忘了那边，界面上就
// 出现两种说法）。表里同一个码出现多次时取第一条，与 Classify 的"首个命中"同一套
// 规矩。码不在表里时回两个空串，调用方该把它当 bug，而不是拿兜底话术糊过去。
func Verdict(code string) (string, string) {
	for _, p := range patterns {
		if p.code == code {
			return p.text, p.advice
		}
	}
	return "", ""
}

// ---------- 图片路由 ----------
//
// yt-dlp 只懂视频。一条链接其实是图片时，它给出的报错对使用者毫无帮助，
// 诚实的答案是「去看页面本身」。这里回答两个问题：
//
//	KnownImageOnly —— yt-dlp 根本没有对应适配器，跑一次只是白白耗时，
//	                  应当直接跳去浏览器取图。
//	ImageCapable   —— 这个站别的链接 yt-dlp 也许能下，但这一条取不到视频时，
//	                  仍值得试图片，而不是让人撞死在一堵墙上。

// hostUnder 带点边界的域归属：裸 HasSuffix 会让 fakebilibili.com 命中
// bilibili.com，把仿冒域误路由进站点判据（11-29 功能审计）。
func hostUnder(host, dom string) bool {
	return host == dom || strings.HasSuffix(host, "."+dom)
}

func splitURL(rawURL string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	path := strings.ToLower(u.Path)
	if path == "" {
		path = "/"
	}
	return host, path
}

// KnownImageOnly reports links whose shape yt-dlp has no extractor for.
func KnownImageOnly(rawURL string) bool {
	host, path := splitURL(rawURL)
	switch {
	case host == "":
		return false
	case hostUnder(host, "bilibili.com"):
		// Bilibili 适配器只认 av/BV。图文动态 /opus/ 会被重定向到 biligame.com
		// 之类的地方，最后回报一句「不支持该站点」，把真正的图文动态埋掉。
		return host == "t.bilibili.com" ||
			strings.HasPrefix(path, "/opus/") ||
			strings.HasPrefix(path, "/read/") ||
			strings.HasPrefix(path, "/dynamic/")
	case hostUnder(host, "douyin.com"):
		// 抖音图文帖 /note/<id>：yt-dlp 无适配器，只报 Unsupported URL，
		// 而正文图片在详情接口 aweme_detail.images 里。/video/<id> 可能是视频，
		// 不能一律跳过视频探测。
		id := strings.TrimRight(strings.TrimPrefix(path, "/note/"), "/")
		return id != "" && id != path && isDigits(id)
	case hostUnder(host, "tiktok.com"):
		// TikTok 图集帖 /@user/photo/<id>：yt-dlp 只认 /video/，图片由
		// gallery-dl 的 TiktokPostExtractor 处理；/video/ 照旧走视频探测。
		return tiktokPhotoPathRe.MatchString(path)
	}
	return false
}

// ImageCapable reports links that may still carry downloadable pictures even
// when yt-dlp found nothing to play.
func ImageCapable(rawURL string) bool {
	if KnownImageOnly(rawURL) {
		return true
	}
	host, path := splitURL(rawURL)
	if hostUnder(host, "tiktok.com") {
		return tiktokPhotoPathRe.MatchString(path)
	}
	if hostUnder(host, "douyin.com") {
		return douyinPostPathRe.MatchString(path)
	}
	for _, h := range []string{"instagram.com", "instagr.am", "x.com", "twitter.com"} {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

// AsNoVideo turns a dead end into no_video when the link may still hold
// pictures, so the caller can offer the image scan instead of raw English.
// Every other code is passed through untouched — inventing a "no video" for a
// 429 or a DRM wall would send people looking for images that are not there.
func AsNoVideo(code, rawURL string) string {
	if code == "no_video" {
		return code
	}
	// X Space 是录音室、X 直播广播是直播流，都不是图页：任何失败都要原样说，
	// 改道扫图只会扫出一堆头像图。x.com/twitter.com 在 ImageCapable 名单里是
	// 为了图文帖，这里按路径把这两类摘出去。⚠ 别把整站从 ImageCapable 摘掉 ——
	// 会砍掉推文图帖的既有活路。
	if _, path := splitURL(rawURL); strings.HasPrefix(path, "/i/spaces/") ||
		strings.HasPrefix(path, "/i/broadcasts/") {
		return code
	}
	switch code {
	case "unsupported", "extract_fail", "not_found":
		if ImageCapable(rawURL) {
			return "no_video"
		}
	}
	return code
}

// ---------- 直播路由 ----------
//
// 「没有可下载的视频流」对一条直播链接来说是常态，不是故障：房间还没开播，
// 或者已经播完，yt-dlp 都会给出同一句。若当成图片处理，就会把人领到一间
// 没有图片的直播页面上 —— 他要的是录制，不是墙纸。所以先问一遍这是不是
// 直播间，是的话另外归档为 live_idle。

// IsLiveURL reports links that address a livestream room itself, as opposed to
// a finished recording or an ordinary page. Only the URL is inspected, because
// it has to work when yt-dlp came back empty-handed.
func IsLiveURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	// 统一去掉尾斜杠：/@频道/live/、/<user>/live/ 与不带斜杠的是同一间房。
	path := strings.ToLower(strings.TrimRight(u.Path, "/"))
	if path == "" {
		path = "/"
	}
	frag := strings.ToLower(u.Fragment)
	switch {
	case host == "live.bilibili.com", host == "live.douyin.com":
		return true
	case hostUnder(host, "nicovideo.jp"):
		return strings.HasPrefix(path, "/watch/lv")
	case host == "nico.ms":
		// nico.ms/lv<id> 是生放送的官方短域（离线折过之后不会再到这里，留着兜底）。
		return strings.HasPrefix(strings.TrimPrefix(path, "/"), "lv")
	case hostUnder(host, "twitch.tv"):
		// 频道主页就是直播间；录好的视频、片段、目录页不是。片段还有独立域名
		// clips.twitch.tv/<slug>——它也是 twitch.tv 的子域，不单独挡会被当成频道。
		if host == "clips.twitch.tv" || path == "/" {
			return false
		}
		segs := strings.Split(strings.Trim(path, "/"), "/")
		if len(segs) != 1 {
			return false
		}
		switch segs[0] {
		case "videos", "directory", "settings", "downloads", "jobs", "turbo", "p",
			"search", "following", "inventory", "wallet", "subscriptions", "drops", "store", "about":
			return false
		}
		return true
	case hostUnder(host, "tiktok.com"):
		// 房间挂在频道后面：/@频道/live；/@频道/video/<id> 是点播。
		// ⚠ 10-30 接入时本机出不了网验（TikTok 被挡），这条判据是按 URL 形态写的，
		// 换到能出海的出口后要拿真房间链接实测一次。
		return strings.HasPrefix(path, "/@") && strings.HasSuffix(path, "/live")
	case hostUnder(host, "youtube.com"), host == "youtu.be":
		// 点播与直播共用域名，只有带 /live 这一族才是房间：
		// /live/<id> 与 /@频道/live 指向的是同一间。
		return strings.HasPrefix(path, "/live") || strings.HasSuffix(path, "/live")
	case host == "x.com", host == "twitter.com":
		// X 的直播广播挂在 /i/broadcasts/<id>；用户的直播 tab 是 /<user>/live。
		// 推特视频/图文仍是 /<user>/status/<id>，不能因为域名是 X 就全当直播。
		return strings.HasPrefix(path, "/i/broadcasts/") || strings.HasSuffix(path, "/live")
	case hostUnder(host, "radiko.jp"):
		// 电台直播页是 /#!/live/<台>；/#!/ts/<台>/<时间> 是回放，不算直播房间。
		return strings.HasPrefix(frag, "!/live/") || strings.HasPrefix(path, "/live/")
	}
	return false
}

// Reclassify is the single entry the parse route calls. A livestream room that
// yields nothing means "nothing is on air"; everything else falls through to
// the picture route.
func Reclassify(code, rawURL string) string {
	if IsLiveURL(rawURL) {
		switch code {
		case "no_video", "unsupported", "not_found", "extract_fail":
			return "live_idle"
		}
		return code
	}
	return AsNoVideo(code, rawURL)
}

// isDigits 判断判据串是不是纯数字（那种判据要卡数字边界）。
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// containsDigitToken 找 frag 作为**独立数字**出现：前后都不能紧挨字母或数字。
// `code:19002005,` 命中；`12319002005`、`x19002000`（ID 片段）不命中。
func containsDigitToken(s, frag string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], frag)
		if j < 0 {
			return false
		}
		k := i + j
		beforeOK := k == 0 || !isAlnum(s[k-1])
		end := k + len(frag)
		afterOK := end >= len(s) || !isAlnum(s[end])
		if beforeOK && afterOK {
			return true
		}
		i = k + 1
	}
}

func isAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
