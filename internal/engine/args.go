package engine

import (
	"fmt"
	"path/filepath"
	"strings"

	neturl "net/url"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/ytdlp"
)

func (e *Engine) buildArgs(id, url, selector string, playlist, fromStart bool, s config.Settings) []string {
	outDir := config.OutputPath(s)
	// 这一句读必须留在锁内：buildArgs 跑在 runTask 解锁之后，并发的 Add() 正在
	// 写 e.tasks —— map 并发读写是进程级 fatal error，recover() 拦不住（缺陷#61）。
	skipWebpage := false
	outName := ""
	sourceURL := ""
	site := cookies.SiteOf(url)
	title := ""
	creator := ""
	extID := ""
	live := false
	e.mu.Lock()
	if t := e.tasks[id]; t != nil {
		skipWebpage = t.PotSkip
		outName = t.Meta.OutName
		sourceURL = t.Meta.SourceURL
		site = t.Site
		title = t.Meta.Title
		creator = t.Meta.Creator
		extID = t.Meta.ExternalID
		live = t.Meta.Live
	}
	e.mu.Unlock()

	// Always end the selector with a best-effort fallback. A quality tier the
	// preview listed can be momentarily missing at download time (e.g. a Shorts
	// that doesn't expose the picked height), and without this yt-dlp aborts
	// with "Requested format is not available". /best degrades gracefully.
	sel := selector
	if !strings.HasSuffix(sel, "/best") {
		sel = sel + "/best"
	}

	// 一条目一文件夹：<分类>/<站点>/<标题> [id]/<标题>[-pN]。设置里的
	// name_template 只管最里层那个文件名，不参与目录结构 —— 用户改设置不会把
	// "一条目一文件夹"改坏。直播一律带片号（第一次就是 p1），片号由盘上现有
	// 成品推出来，所以删掉 p1 再续录不会莫名跳到 p3。
	// 直播的条目目录也带主播名（用户 10-30 24 轮补的口径）：`主播-标题 [id]/`。
	item := itemDir(categoryOf(live), site, liveDisplayName(live, creator, title), extID)
	leaf := nameTemplate(s)
	if live {
		n := nextPart(filepath.Join(outDir, item))
		leaf = insertPart(leaf, partToken+fmt.Sprint(n))
	}
	template := filepath.Join(outDir, item, leaf)
	// A handed-off CDN URL has no extractable title and its "id" is the entire
	// signed query string, which overruns the path limit the moment yt-dlp
	// writes a sidecar. Those tasks bring their own stem.
	if outName != "" {
		// % 要转义：out_name 来自网页标题（handoff），"50% off" 这种标题会把
		// %-模板展开打崩（unsupported format character）。SafeComponent 不拦 %。
		outName = strings.ReplaceAll(outName, "%", "%%")
		template = filepath.Join(outDir, categoryOf(live), site, outName+".%(ext)s")
	}
	// B站 直播躲开 PCDN 节点（参考 BililiveRecorder，只借思路）：那是家宽上行、
	// 走非标端口（样例 `…mcdn.bilivideo.cn:486`），拒连与超时高发，而 yt-dlp 取
	// 排序后的第一个、不会主动躲。包成"先避开、全是没有就回落原样"，所以只给
	// PCDN 的房间不会被判成下不了。**只动直播**：点播那条路现在能跑，不碰。
	dlSel := sel
	if live && site == "bilibili" {
		// PCDN 躲避 + fmp4 容器排除（这版 yt-dlp 拒绝下载 fmp4），两过滤逐子句
		// 上、末尾回落原样 —— 详见 ytdlp.LiveSelector 的注释，那儿的教训值得读。
		dlSel = ytdlp.LiveSelector(sel)
	}
	args := append(ytdlp.BaseArgsWith(s, url, skipWebpage), "-f", dlSel, "--newline", "--progress")

	// handoff 交来的 CDN 直链（out_name 只有 handoff 会设）是浏览器签好、带时效
	// 的地址，yt-dlp 拿它当裸 URL 下载时没有站点上下文，不会自带 Referer/登录态，
	// B站 CDN 校验 Referer 就回 403（11-17 实锤：ffmpeg "Server returned 403 Forbidden"）。
	// 浏览器能下、我们 403，差的就是这两个头。补上同源 Referer 与该站 Cookie，
	// 与 liveTracksArgs / handoffPairArgs 两条 ffmpeg 直下通路的做法一致。
	if outName != "" && sourceURL != "" {
		if u, err := neturl.Parse(sourceURL); err == nil && u.Host != "" {
			args = append(args, "--add-headers", "Referer: "+u.Scheme+"://"+u.Host+"/")
		}
		if c := cookies.Header(site, sourceURL); c != "" {
			args = append(args, "--add-headers", "Cookie: "+c)
		}
	}

	// Rewind a livestream to the moment it began. yt-dlp only implements this
	// where the extractor exposes an is_from_start stream (YouTube, Twitch);
	// on niconico / B站 / X it would be silently ignored, so the flag is dropped
	// instead of raising a hope the site cannot keep.
	//
	// 「从头录」只在**首次入队**生效，续录与「再录一段」一律从现在起录。想精确
	// 回到切口那一刻只能靠 --download-sections 的时间轴，而那条轴我们观测不到：
	// 账本记的是各段文件时长累加，只有第一段真的从开播录时才与播出轴重合。
	// 10-29 据此把整套回拨机制撤掉，别把它当被误删的功能捡回来（§7.4）。
	if fromStart && cookies.LiveOf(url) == "dvr" {
		args = append(args, "--live-from-start")
	}

	// Retry budget. yt-dlp's own config already caps these, but a bounded value
	// is what stops a permanently dead link from pinning a worker forever.
	// "infinite" is folded onto config.MaxRetryLimit by config.SanitizeRetries;
	// the second clamp here is belt-and-braces for a settings.json that got onto
	// disk by some other route (缺陷#8).
	if r := strings.TrimSpace(s.RetryLimit); r != "" {
		if r, _ = config.SanitizeRetries(r); r != "" {
			args = append(args, "--retries", r, "--fragment-retries", r)
		}
	}
	// Rate limiting keeps a background 4K pull from starving the browser.
	if lr := strings.TrimSpace(s.LimitRate); lr != "" {
		args = append(args, "--limit-rate", lr)
	}
	// Sidecars: write/embed are separate because dropping a .srt next to the
	// video and burning it in are different workflows.
	if s.WriteSubs || s.AutoSubs || s.EmbedSubs {
		langs := strings.TrimSpace(s.SubLangs)
		if langs == "" {
			langs = config.DefaultSubLangs
		}
		args = append(args, "--sub-langs", langs)
		if s.WriteSubs {
			args = append(args, "--write-subs")
		}
		if s.AutoSubs {
			args = append(args, "--write-auto-subs")
		}
		if s.EmbedSubs {
			args = append(args, "--embed-subs")
		}
	}
	if s.EmbedThumb {
		args = append(args, "--embed-thumbnail")
		// 封面口径（#142）：每个成品旁边要有同名 jpg。embed 本身把缩略图塞进
		// 容器后就删临时文件，批量任务又没有解析缓存可当封面源——留一份落盘
		// 的（转成 jpg，webp 改名 jpg 是骗容器），ensureCover 认它当封面顶上。
		args = append(args, "--write-thumbnail", "--convert-thumbnails", "jpg")
	}
	if s.EmbedMeta {
		args = append(args, "--embed-metadata")
	}
	if s.EmbedChapters {
		args = append(args, "--embed-chapters")
	}

	args = append(args, "--download-archive", config.ArchiveFile(), "-o", template)
	if playlist {
		args = append(args, "--yes-playlist")
	}
	return append(args, url)
}

// nameTemplate resolves the -o file part, falling back to the built-in one
// whenever the stored value is blank or tries to escape the output directory.
func nameTemplate(s config.Settings) string {
	tpl := strings.TrimSpace(s.NameTemplate)
	if tpl == "" {
		return config.DefaultNameTemplate
	}
	return config.SanitizeTemplate(tpl)
}
