package engine

import (
	"os"
	"path/filepath"
	"strings"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/naming"
	"nagi/internal/proc"
	"nagi/internal/proxy"
	"nagi/internal/textutil"
	"nagi/internal/uamap"
)

// 分轨直播的录制通路（§7.1 方案①）。
//
// niconico 生放送这类站点，master（multivariant）清单下面挂的是画面、声音两条
// 独立的 variant 流。yt-dlp 的 `bv*+ba/b` 语义是"视频下完 → 再下音频 → 合并"，
// 而直播中的视频永远下不完，音频那条根本不会开始 —— 中途结束只会交付无声画面
// （10-30 实测 lv351698550，§12 #100/#101）。
//
// 这条通路绕过 yt-dlp，让 ffmpeg 直接吃 master 清单：hls demuxer 自己会把每条
// variant 都打开，`-map 0:v:0? -map 0:a:0?` 各选一路，`-c copy` 进同一个 mpegts
// —— 一条进程、一个 .part，两轨同时落盘。收尾完全复用现有机械：结束并保存 /
// 断连自动保存 / 自动切片都经由 salvage，remuxCopy 的 `-map 0 -c copy` 把两轨
// 一起转正，probeProduct 探出有画面有声音，`no_audio` 标注自然不再出现。
//
// 方案②（同任务起两个 yt-dlp）被否的原因：e.procs 一任务一进程，killTree、
// 进度、KeepClear、退出三道闸都要为第二个进程重写，收尾还要等两条都停 ——
// 不如让 ffmpeg 自己同时收。

// recorderUA 是 ffmpeg 去收流时对 CDN 自报的身份，按站点给（见 internal/uamap）。
// 清单与分片多半认浏览器；密钥请求认的是会话 cookie，UA 只是不能太扎眼。
// 已经能正常录的站点维持桌面 UA 不变；抖音 / TikTok 换成移动端 —— 这两个本来
// 就没走通，值得试参考实现验证过的形态。
func recorderUA(site string) string { return uamap.Recorder(site) }

// headerLines 组装 ffmpeg -headers 的身份三件套：UA 取 uamap 的录制身份，
// Referer 用页面地址，Cookie 按站点会话带（没有就空着）。liveTracksArgs 与
// handoffPairArgs 两条 ffmpeg 通路共用——此前两处各抄一份，其中 handoff 版
// 漏了 Referer/Cookie（11-17 B站 403 事故的成因之一）。
func headerLines(site, page string) []string {
	lines := []string{"User-Agent: " + recorderUA(site)}
	if page != "" {
		lines = append(lines, "Referer: "+page)
	}
	if c := cookies.Header(site, page); c != "" {
		lines = append(lines, "Cookie: "+c)
	}
	return lines
}

// recInputArgs / recOutputArgs 是所有「让 ffmpeg 去收一条流」的公共稳健参数，
// 与平台无关 —— YouTube / 哔哩哔哩 / niconico / 抖音 / TikTok 全都吃得到。
//
// 逐条为什么（都对着真实的失败场景，别当成装饰精简掉）：
//
//	-rw_timeout          给读操作设上限。没有它，网络僵死时 ffmpeg 会**无限挂住** ——
//	                     直播一录就是几小时，僵死一次整场白录。单位是微秒。
//	-analyzeduration     弱网下给 ffmpeg 更多时间认流，否则开头丢几帧就判"打不开"。
//	-probesize           同上，给更多数据去探测格式。
//	-fflags +discardcorrupt  丢掉坏包，而不是把坏数据写进成品。
//	-thread_queue_size   输入排队长度，弱网下不至于丢帧。
//	-reconnect*          单次 TCP 抖动接回来。**delay_max 给 60 秒**：跨境节点
//	                     10 秒太短，一次慢握手就判失败。
//
// ⚠ 必须分成输入/输出两组，别合成一个：下面那四个是 **muxer（输出）选项**，
// 放在 -i 之前 ffmpeg 会直接拒绝开流（实测报错 "cannot be applied to input
// url … Move this option before the file it belongs to"）。参考实现也是把它们
// 排在 -i 之后的。
//
//	-bufsize             抖动缓冲，抗 CDN 抽风。
//	-max_muxing_queue_size   音视频差速时不会因为队列满而崩。
//	-correct_ts_overflow 长时间录制的时间戳回绕修正。
//	-avoid_negative_ts   避免负时间戳（长录分段处常见）。
//
// 这些是从 DouyinLiveRecorder（4.0.7）的 ffmpeg 前缀里核对出来的 —— 它在
// 几十个平台上跑了很久，这套参数是它的默认值。
func recInputArgs() []string {
	return []string{
		"-rw_timeout", "15000000",
		"-analyzeduration", "20000000",
		"-probesize", "10000000",
		"-fflags", "+discardcorrupt",
		"-thread_queue_size", "1024",
		"-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "60",
	}
}

// recOutputArgs 见 recInputArgs 的说明：这四个是 muxer 选项，只能落在 -i 之后。
func recOutputArgs() []string {
	return []string{
		"-bufsize", "8000k",
		"-max_muxing_queue_size", "1024",
		"-correct_ts_overflow", "1",
		"-avoid_negative_ts", "1",
	}
}

// scopedHTTPProxy 是 ffmpeg 那份出口：它只讲 HTTP 代理，socks 形态换成同端口的
// http 形态（Clash/v2rayN 的混合端口两种都听）。设置里单独给 ffmpeg 指了地址
// 时以它为准。
func scopedHTTPProxy(s config.Settings) string {
	if p := strings.TrimSpace(s.FfmpegProxy); p != "" {
		return p
	}
	if scoped := proxy.ForSettings(s); strings.TrimSpace(scoped.Proxy) != "" {
		return proxy.HTTPForm(scoped.Proxy)
	}
	return ""
}

// liveTracksArgs 组装这条通路的完整 ffmpeg 命令；不适用时回 nil，调用方照旧走
// yt-dlp 老路。适用判据全部来自任务自己存下的 Meta —— 「再录一段/继续录制/自动
// 切片」重建的任务因此不需要重新解析。
//
// fromStart 时让路：这条路从"现在"这一刻录起，冒充能回到开播是撒谎（能回溯的
// 站点目前没有分轨的，真出现时老路的 --live-from-start 才是对的工具）。
func (e *Engine) liveTracksArgs(id string, s config.Settings, fromStart bool) []string {
	if fromStart {
		return nil
	}
	e.mu.Lock()
	t := e.tasks[id]
	if t == nil {
		e.mu.Unlock()
		return nil
	}
	live, split, manifest := t.Meta.Live, t.Meta.SplitTracks, t.Meta.Manifest
	site, title, extID, page := t.Site, t.Meta.Title, t.Meta.ExternalID, t.URL
	creator := t.Meta.Creator
	preset := t.Preset
	e.mu.Unlock()
	if !live || !split || !strings.Contains(manifest, ".m3u8") {
		return nil
	}
	// 「仅音频」在分轨直播上必须走老路：这条通路固定把画面、声音两轨一起录，
	// 照走就等于把用户明确的"只要声音"作废，还白占几倍带宽（10-30 补）。
	// yt-dlp 的 `-f ba/b` 对直播是"一条无限增长的音频文件"，正是他要的东西。
	//
	// X Space 是例外：它本来就只有一条音频轨（清单里是 audio-space），「仅音频」
	// 等于「全部内容」，让路反而会走回 yt-dlp 那条打不通 api.x.com 的老路
	// （11-13 实测）。例外按**内容**收窄到 Space 页（URL 含 /i/spaces/），不按
	// 站点名：X 的视频直播（/i/broadcasts/）真有画面轨，站点级豁免会把选了
	// 「仅音频」的用户连画面一起录进去（16 轮 W2 判定豁免过宽）。
	if preset == "audio" && !(site == "twitter" && strings.Contains(page, "/i/spaces/")) {
		return nil
	}

	outDir := config.OutputPath(s)
	// 目录名与文件名都带主播名（用户 10-30 定的口径），`[id]` 仍挂在目录尾巴上。
	itemAbs := filepath.Join(outDir, itemDir(DirLive, site, liveDisplayName(true, creator, title), extID))
	leaf := withPart(naming.BuildFilename(liveDisplayName(true, creator, title), "", "mp4", itemAbs), nextPart(itemAbs))
	part := filepath.Join(itemAbs, leaf) + ".part"

	args := proc.FFmpegPrologue(config.FfmpegExe(s))
	if httpProxy := scopedHTTPProxy(s); httpProxy != "" {
		args = append(args, "-http_proxy", httpProxy)
	}
	// AES-128 的密钥请求带着这条会话 cookie 才不会被 403（10-30 实测裸 ffmpeg
	// 取 nico 的密钥就是 403）。没有登录态就空着，密钥拿不到时 ffmpeg 会响亮地
	// 失败，而不是悄悄交付无声片子。
	args = append(args, "-headers", strings.Join(headerLines(site, page), "\r\n")+"\r\n")
	// 清单走 https、密钥走 crypto、代理走 httpproxy：白名单缺一样，ffmpeg 直接
	// 拒开这条流。
	args = append(args, "-protocol_whitelist", "file,http,https,tcp,tls,crypto,httpproxy")
	// 与平台无关的稳健参数（含重连）：逐条为什么见 recRobustArgs。
	// §7.8 明确不做的「断线自动重连」指的是重开录制会话 —— 进程退出仍走断连
	// 自动保存，这里只是不让一次 TCP 抖动掀翻整场录制。
	args = append(args, recInputArgs()...)
	// 两条 variant 各取一路，`?` 允许缺席（电台类只有声音时不至于整场失败；
	// 两路全无 ffmpeg 自己会报错，不存在静默空文件）。muxer 那四个选项必须落在
	// -i 之后（见 recInputArgs 的踩坑说明）。
	args = append(args, "-i", manifest)
	args = append(args, recOutputArgs()...)
	return append(args, "-map", "0:v:0?", "-map", "0:a:0?",
		"-c", "copy", "-f", "mpegts", part)
}

// handoffPairArgs 组装 handoff 分离轨的下载命令：YouTube VOD 的画面、声音是
// 两条浏览器已经解签的直出地址（页面上的原始格式全是 signatureCipher，抄不到
// 明文），画面在任务 URL、声音在 Meta.HandoffAudio。一条 ffmpeg 同时收进
// mpegts，收尾与分轨直播共用同一套 salvage 机械。不适用回 nil，照走 yt-dlp。
func (e *Engine) handoffPairArgs(id string, s config.Settings) []string {
	e.mu.Lock()
	t := e.tasks[id]
	if t == nil || t.Meta.HandoffAudio == "" || t.Meta.Live {
		e.mu.Unlock()
		return nil
	}
	title, extID, site := t.Meta.Title, t.Meta.ExternalID, t.Site
	video, audio, page := t.URL, t.Meta.HandoffAudio, t.Meta.SourceURL
	e.mu.Unlock()

	outDir := config.OutputPath(s)
	itemAbs := filepath.Join(outDir, itemDir(DirVideo, site, title, extID))
	leaf := withPart(naming.BuildFilename(title, "", "mp4", itemAbs), nextPart(itemAbs))
	part := filepath.Join(itemAbs, leaf) + ".part"

	args := proc.FFmpegPrologue(config.FfmpegExe(s))
	if httpProxy := scopedHTTPProxy(s); httpProxy != "" {
		args = append(args, "-http_proxy", httpProxy)
	}
	// 11-17 实测「发给 nagi 下载」拿回 ffmpeg 的 `Server returned 403 Forbidden`：
	// handoff 地址是浏览器签好、带时效的 CDN 直链，B站/YouTube 的 CDN 会校验
	// Referer（有的还要该站会话 Cookie）。这里原先只带 UA，缺 Referer/Cookie
	// 就被 403 —— 而上面的 liveTracksArgs 早就三样都带、注释也写明"裸 UA 会被
	// 部分 CDN 拦、缺 Referer 失败"。同一份流地址，浏览器能下、我们 403，差就差
	// 在这两个头。runFFmpegTracks 的日志文案一直写着"UA/Referer/Cookie 已随命令
	// 带上"，正是本该如此却漏实现的证据。
	args = append(args, "-headers", strings.Join(headerLines(site, page), "\r\n")+"\r\n")
	args = append(args, "-protocol_whitelist", "file,http,https,tcp,tls,httpproxy")
	// 同上：与平台无关的稳健参数（直出地址没有密钥请求，所以白名单少了 crypto，
	// 其余照旧）。逐条为什么见 recRobustArgs。
	args = append(args, recInputArgs()...)
	args = append(args, "-i", video, "-i", audio)
	args = append(args, recOutputArgs()...)
	return append(args, "-map", "0:v:0", "-map", "1:a:0",
		"-c", "copy", "-f", "mpegts", part)
}

// runFFmpegTracks 是 ffmpeg 直下型通路（分轨直播 / handoff 分离轨）的共同收尾：
// rc==0 走 salvage 转正，意外退出交回既有处置链。via 决定出处记录的 tool；
// openFail 是"一开始就一字节没写进来"时给人看的那句话。
func (e *Engine) runFFmpegTracks(id string, s config.Settings, args []string, via, openFail string) (int, []string, []string, []string) {
	shown := make([]string, len(args))
	copy(shown, args)
	for i, a := range shown {
		if a == "-headers" && i+1 < len(shown) {
			shown[i+1] = "«UA/Referer/Cookie 已随命令带上，不显示»"
			break
		}
	}
	e.update(id, func(t *Task) {
		// Via 记的是"这条片子是谁录的"：出处记录的 tool 跟着它走。不写的话
		// 素材库里会谎称这条走了 yt-dlp（10-30 补，见 §12 #107）。
		t.Via = via
		t.Log = []string{"$ " + textutil.Clip(strings.Join(shown, " "), 400, "")}
	})

	part := args[len(args)-1]
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		return 1, []string{"无法创建条目目录：" + err.Error()}, nil, nil
	}
	e.noteProduced(id, part)

	rc, errs, tail := e.spawnFFmpeg(id, args)
	if rc != 0 {
		// 一分钱都没写进来 = 清单或地址在开头就被拒了。这句话要能让人动手，
		// 别把 ffmpeg 的 "Server returned 403" 原样丢回去，也别落进 forbidden
		// 那条会白起浏览器通道的编码里 —— 换个浏览器走的是同一个出口，照样 403。
		if st, err := os.Stat(part); err != nil || st.Size() < 64*1024 {
			return rc, append(errs, openFail), tail, []string{part}
		}
		return rc, errs, tail, []string{part}
	}
	rep := e.salvage(id, s, []string{part})
	if !rep.OK {
		return 1, append(errs, "直播结束但转封装失败："+rep.ErrorText+"（"+rep.Note+"）"), tail, nil
	}
	return 0, errs, tail, []string{rep.Dest}
}

// runLiveTracks 跑通录制并按退出方式分流：
//   - ffmpeg 自己退出（清单打出 ENDLIST，直播自然结束）→ .part 是 mpegts，必须
//     转封装才能交付 —— 与「结束并保存」走同一个 salvage 入口，成品作为 produced
//     交回，runTask 照常写台账、写出处、探轨数。
//   - 意外退出 → 把 .part 交回 runTask 现有的处置链（断连自动保存 → 自动重试 →
//     报错），这条通路不为失败另写一套。
//
// 回给日志的命令把 -headers 的值摘掉：那里面是会话 cookie，不能整串落进
// logs/server.log 和卡片日志。
//
// 这一支本身只是分轨直播那一路的固定参数包装（出处 tool 与开场失败话术），
// 录制与收尾的机械都在 runFFmpegTracks 里。
func (e *Engine) runLiveTracks(id string, s config.Settings, args []string) (int, []string, []string, []string) {
	return e.runFFmpegTracks(id, s, args, "ffmpeg-live", "分轨直播的清单打不开（签名过期，或没带该站登录态）")
}
