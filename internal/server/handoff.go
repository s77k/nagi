package server

import (
	"context"
	"io"
	"log"
	"nagi/internal/config"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nagi/internal/cookies"
	"nagi/internal/guard"
	"nagi/internal/naming"
	"nagi/internal/proxy"
	"nagi/internal/textutil"
	"nagi/internal/ytdlp"
)

// 浏览器扩展把"页面自己已经授权好的流地址"送进来，nagi 用它直接下载。
//
// 为什么要这条通道：YouTube 的机器人校验认的是浏览器会话本身 —— Google 按请求
// 下发的 botguard 挑战，加上那个 Profile 的 cookie 历史。同一个 URL、同一台机器、
// 同一个代理入口下，真 Chrome 播得动，而最新版 yt-dlp 加上 Chrome 的 TLS/HTTP2 指纹、
// PO token、tv 客户端共五档组合全部被拒。"看起来像浏览器"这条路已经到顶，剩下的
// 办法只有让浏览器把它已经拿到的那份地址交出来。
//
// 这条路一旦成立，顺带解决的正是转播那套架构的骨架：授权与摄取分开 —— 浏览器负责
// 授权，nagi 负责把分片连续落盘，保存某一段只是冻结当前的分片清单。

// handoffStream 是一条可选轨；YouTube 用 manifest，B 站可能只给分离的视/音轨。
type handoffStream struct {
	URL      string `json:"url"`
	AudioURL string `json:"audioUrl"`
}

type handoffIn struct {
	Site        string          `json:"site"`
	PageURL     string          `json:"pageUrl"`
	Title       string          `json:"title"`
	Live        bool            `json:"live"`
	HLS         string          `json:"hls"`
	DASH        string          `json:"dash"`
	Thumb       string          `json:"thumb"`
	Progressive []handoffStream `json:"progressive"`
	Expires     int64           `json:"expires"`
	Status      string          `json:"status"`
	Reason      string          `json:"reason"`
}

var (
	_handoffYT     = regexp.MustCompile(`(?:v=|youtu\.be/|/shorts/|/live/|/embed/)([A-Za-z0-9_-]{11})`)
	_handoffBV     = regexp.MustCompile(`(BV[0-9A-Za-z]{10})`)
	_handoffDouyin = regexp.MustCompile(`douyin\.com/(?:video/)?(\d{15,})`)
)

// handoffLabels 是给卡片看的平台名；键必须和 extension 那边的 site 对齐。
var handoffLabels = map[string]string{"youtube": "YouTube", "bilibili": "哔哩哔哩", "douyin": "抖音"}

// handoffExternalID 拿站点自己的视频号当台账键：直播分段、防撞、重录都要靠它，
// 拿不到就得回落到任务 id，那样每次"再录一遍"都会另起一本账。
func handoffExternalID(pageURL string) string {
	if m := _handoffYT.FindStringSubmatch(pageURL); m != nil {
		return m[1]
	}
	if m := _handoffBV.FindStringSubmatch(pageURL); m != nil {
		return m[1]
	}
	if m := _handoffDouyin.FindStringSubmatch(pageURL); m != nil {
		return m[1]
	}
	return ""
}

// pickHandoff 决定真正交给下载器的是哪条地址。manifest 优先：它是浏览器已经
// 签好、且带完整档位的一张总单；其次要纯直出（画面+声音一条流）；都没有才收
// 分离轨对（YouTube VOD 的常态：画面、声音各一条已解签地址），由 ffmpeg 同收。
func pickHandoff(b *handoffIn) (src, kind, audio string) {
	if b.HLS != "" {
		return b.HLS, "hls", ""
	}
	if b.DASH != "" {
		return b.DASH, "dash", ""
	}
	for _, p := range b.Progressive {
		if p.URL != "" && p.AudioURL == "" {
			return p.URL, "progressive", ""
		}
	}
	for _, p := range b.Progressive {
		if p.URL != "" && p.AudioURL != "" {
			return p.URL, "pair", p.AudioURL
		}
	}
	return "", "", ""
}

// unsafeStreamHost 挡的是"外部页面让我们去下本机或内网的东西"。地址来自网页，
// 不校验就等于给任意页面一条读本机端口的通道 —— 包括 nagi 自己的写接口。
func unsafeStreamHost(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return true
	}
	h := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsUnspecified()
	}
	// Windows 把 2130706433 / 127.1 / 0x7f000001 这类短形也解析进环回，而
	// net.ParseIP 不认它们：纯数字（含八进制/整数形）与 0x 十六进制形一律拒。
	if numericHost(h) {
		return true
	}
	return h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".local")
}

// numericHost 认 Windows 会解析成 IP 的短形主机名：纯数字（2130706433、
// 0177000001、127.1）与 0x 十六进制（0x7f000001）。正常域名至少有一段含
// 字母，不会被误伤。
func numericHost(h string) bool {
	if h == "" {
		return false
	}
	if strings.HasPrefix(h, "0x") {
		if len(h) == 2 {
			return false
		}
		for _, r := range h[2:] {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
				return false
			}
		}
		return true
	}
	for _, lab := range strings.Split(h, ".") {
		if lab == "" {
			return false
		}
		for _, r := range lab {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func (s *Server) handleHandoff(w http.ResponseWriter, r *http.Request) {
	extensionOrigin(w, r) // 扩展的取流入口；Firefox 未授权 host 权限时靠这条 ACAO 过 CORS
	var body handoffIn
	if !decodeBody(w, r, &body) {
		return
	}
	body.Site = strings.ToLower(strings.TrimSpace(body.Site))
	// 这一行是给"点了按钮但没下来"准备的：失败时先要知道页面当时到底给了什么
	// —— 没有 manifest 是没播起来，status 不是 OK 是会话没到位，全有却 403
	// 才是出口绑错了。不记就只能靠猜。
	log.Printf("取流请求：site=%s 状态=%s 原因=%q hls=%v dash=%v 直出=%d 直播=%v 时效=%d 页面=%s",
		body.Site, body.Status, body.Reason, body.HLS != "", body.DASH != "", len(body.Progressive),
		body.Live, body.Expires, textutil.Clip(body.PageURL, 120, "…"))
	if _, ok := handoffLabels[body.Site]; !ok {
		writeErr(w, http.StatusBadRequest, "这个站点没有取流通道")
		return
	}
	src, kind, audio := pickHandoff(&body)
	if src == "" {
		writeErr(w, http.StatusBadRequest, "页面里没有可下载的流地址；先让视频真正播起来，再点一次")
		return
	}
	if ok, why := ytdlp.ValidateURL(src); !ok {
		writeErr(w, http.StatusBadRequest, "流地址不合法："+why)
		return
	}
	if unsafeStreamHost(src) {
		writeErr(w, http.StatusForbidden, "流地址指向本机或内网，已拒绝")
		return
	}
	// 分离轨的音频地址与画面同罪：它一样会被 ffmpeg 真的请求，漏验就等于给
	// 外部页面一条读本机/内网的通道（画面验了音频没验，11-29 功能审计）。
	if audio != "" {
		if ok, why := ytdlp.ValidateURL(audio); !ok {
			writeErr(w, http.StatusBadRequest, "音频流地址不合法："+why)
			return
		}
		if unsafeStreamHost(audio) {
			writeErr(w, http.StatusForbidden, "音频流地址指向本机或内网，已拒绝")
			return
		}
	}
	// 签名地址都有时效，过期后下载器只会拿到 403，与其让人等一轮不如当场说清。
	if body.Expires > 0 && int64(time.Now().Unix()) > body.Expires+60 {
		writeErr(w, http.StatusBadRequest, "这份流地址已经过期，回去把视频播一下再点一次")
		return
	}
	if len(body.PageURL) > 2000 {
		writeErr(w, http.StatusBadRequest, "页面地址过长")
		return
	}

	id := handoffExternalID(body.PageURL)
	// A CDN address has no title to extract and its "id" is the whole signed
	// query string, so the stem has to come from the page we just read.
	stem := strings.TrimSpace(body.Title)
	if stem == "" {
		stem = handoffLabels[body.Site] + " 取流"
	}
	if id != "" {
		stem += " [" + id + "]"
	}
	preview := map[string]any{
		"title":         strings.TrimSpace(body.Title),
		"platform":      handoffLabels[body.Site],
		"id":            id,
		"is_live":       body.Live,
		"source_url":    body.PageURL,
		"live_cap":      cookies.LiveOf(body.PageURL),
		"out_name":      naming.SafeComponent(stem, handoffLabels[body.Site]+" 取流", 120),
		"handoff_audio": audio,
		"thumbnail":     body.Thumb,
		"live_status": func() string {
			if body.Live {
				return "is_live"
			}
			return ""
		}(),
	}
	if dup, ok := s.eng.LiveCollision(preview); ok {
		writeErr(w, http.StatusConflict, "这场直播已经在录了（任务 "+dup.ID+"，"+dup.Stage+"）—— 先结束那一段再接手，别让两个下载器抢同一个文件")
		return
	}
	// 与单条入队口同款的点播防撞：扩展一键发送的流地址已经排队/在下载时，
	// 再发一次只会开出抢同一个文件的第二路（#55）。
	if dup, ok := s.eng.VodConflict(src); ok {
		writeErr(w, http.StatusConflict, "这条已经在下载/排队中（任务 "+dup.ID+"，"+dup.Stage+"）—— 别让两个下载器抢同一个文件")
		return
	}
	task := s.eng.Add(src, "balanced", "", false, false, preview)
	if body.Thumb != "" {
		// 缩略图抓进缓存（后台跑，失败只记日志）：ensureCover 的第一优先源就是
		// ThumbFileFor(封面URL)，handoff 任务没有解析环节，全靠这里补上。
		guard.Go("cacheThumb", func() { s.cacheThumb(body.Site, body.Thumb) })
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "task": task, "via": kind, "bytes_expire": body.Expires,
	})
}

// cacheThumb 把扩展带来的页面缩略图抓进缩略图缓存（ThumbFileFor），ensureCover
// 的第一优先源就有了——handoff 任务没有解析环节，这是它唯一的封面来源。
// 失败只记日志：封面缺失有占位符兜着，不能因为它拖住入队响应。
func (s *Server) cacheThumb(site, rawurl string) {
	if unsafeStreamHost(rawurl) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", pictureUA)
	switch site {
	case "bilibili":
		req.Header.Set("Referer", "https://www.bilibili.com/")
	case "youtube":
		req.Header.Set("Referer", "https://www.youtube.com/")
	}
	settings := ytdlp.Resolved(s.Settings(), rawurl)
	client, err := proxy.ClientFor(config.NormalizeProxy(settings.Proxy), 20*time.Second)
	if err != nil {
		log.Printf("封面缓存出口初始化失败（%s）：%v", textutil.Clip(rawurl, 60, "…"), err)
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("封面缓存取图失败（%s）：%v", textutil.Clip(rawurl, 60, "…"), err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("封面缓存取图失败：HTTP %d", resp.StatusCode)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil || len(data) < 64 {
		return
	}
	p := config.ThumbFileFor(rawurl)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := config.WriteFileAtomic(p, data, 0o644); err != nil {
		log.Printf("封面缓存写失败：%v", err)
	}
}
