package ytdlp

import (
	"net/url"
	"regexp"
	"strings"
)

// 抖音的"页面壳"地址：任何页面上的视频弹窗都长这样
// （/user/self?from_tab_name=main&modal_id=<视频id>&showTab=post），
// yt-dlp 只认 /video/<id>，而 modal_id 本身就是视频号。
// 用户 10-31 的真实链接就死在这里（Unsupported URL）。
// modal_id 不一定是第一个查询参数，所以在全串里找；主机单独判。
var (
	reDouyinHost   = regexp.MustCompile(`^https?://(?:www\.)?douyin\.com/`)
	reDouyinModaid = regexp.MustCompile(`[?&]modal_id=(\d+)`)
)

// 各站页面壳 / 镜像域 / 官方短域的形状（纯改写，不联网）。需要网络跳转的分享
// 短链（b23.tv、t.co、v.douyin.com、vm.tiktok.com 等）由 server 的短链展开
// 处理；这里只折能离线确认的等价地址，供台账唯一键、防撞与识别门槛共用。
var (
	// Instagram：/<用户名>/p|reel|tv/<短码> 与 /reels/<短码> 都是同一条帖子。
	reIGPath = regexp.MustCompile(`^/(?:[A-Za-z0-9_.]+/)?(p|reel|reels|tv|share)/([A-Za-z0-9_-]+)/?$`)
	// X：/<用户名>/status(es)/<id> 可带 /photo/N、/video/N；/i/web/status/<id> 是旧网页形。
	reXUserStatus = regexp.MustCompile(`^/([A-Za-z0-9_]{1,20})/status(?:es)?/([0-9]+)(?:/(?:photo|video)/[0-9]+)?/?$`)
	reXWebStatus  = regexp.MustCompile(`^/i/web/status(?:es)?/([0-9]+)(?:/(?:photo|video)/[0-9]+)?/?$`)
	// B 站动态页壳：t.bilibili.com/<id>、/dynamic/<id> 的数字 id 就是 opus id。
	reTbilID = regexp.MustCompile(`^(?:https?://)?(?:www\.)?t\.bilibili\.com/([0-9]+)(?:[/?#]|$)`)
	reDynID  = regexp.MustCompile(`^https?://(?:(?:www|m)\.)?bilibili\.com/dynamic/([0-9]+)(?:[/?#]|$)`)
	// YouTube：/embed/<id> 与 /v/<id> 是 watch?v=<id> 的旧写法。
	reYTEmbed = regexp.MustCompile(`^/(?:embed|v)/([A-Za-z0-9_-]{11})(?:/|$)`)
	// niconico：nico.ms/<id> 是官方短域，sm/so/ar/nm 是投稿、lv 是生放送。
	reNicoShort = regexp.MustCompile(`^/((?:sm|so|ar|nm|lv)[0-9]+)/?$`)
	// 抖音：iesdouyin 分享页 /share/video/<id> 与主站 /video/<id> 等价；
	// /share/note/<id> 与 /share/slides/<id> 实测 302 到主站 /note/<id>（图文帖）。
	reIesDouyin = regexp.MustCompile(`^/share/(video|note|slides)/([0-9]+)`)
)

// CanonicalURL 把站点自己的页面壳地址、镜像域与官方短域折回可解析的规范形态；
// 认不出的原样返回。挂在 /api/parse 与 /api/tasks 两个入口上，台账与防撞都以
// 规范形态为准。
func CanonicalURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https") {
		return raw
	}
	if reDouyinHost.MatchString(raw) {
		if m := reDouyinModaid.FindStringSubmatch(raw); m != nil {
			return "https://www.douyin.com/video/" + m[1]
		}
	}
	if m := reTbilID.FindStringSubmatch(raw); m != nil {
		return "https://www.bilibili.com/opus/" + m[1]
	}
	if m := reDynID.FindStringSubmatch(raw); m != nil {
		return "https://www.bilibili.com/opus/" + m[1]
	}
	host := strings.ToLower(u.Hostname())
	// radiko 的「分享」链接（/share/?sid=LFR&t=20261102203000）yt-dlp 不认，
	// 它只认带 #!/ts/ 的播放页。同一个节目两种地址，折成后者才解析得动
	// （11-03 他贴的就是分享链接，报 Unsupported URL）。
	if (host == "radiko.jp" || host == "www.radiko.jp") && strings.HasPrefix(u.Path, "/share") {
		q := u.Query()
		if sid, t := q.Get("sid"), q.Get("t"); sid != "" && t != "" {
			return "https://radiko.jp/#!/ts/" + sid + "/" + t
		}
	}
	if out, ok := foldSiteURL(host, u); ok {
		return out
	}
	return raw
}

// foldSiteURL 按站点折镜像域与页面壳；第二个返回值 false 表示这条地址不在
// 折叠范围内（原样返回，调用方不要误以为改写失败）。
func foldSiteURL(host string, u *url.URL) (string, bool) {
	path := u.Path
	query := u.RawQuery
	withQuery := func(base string) string {
		if query != "" {
			return base + "?" + query
		}
		return base
	}
	switch {
	case host == "instagram.com", host == "www.instagram.com", host == "m.instagram.com",
		host == "instagr.am", host == "www.instagr.am":
		if m := reIGPath.FindStringSubmatch(path); m != nil {
			kind := m[1]
			if kind == "reels" {
				kind = "reel"
			}
			return "https://www.instagram.com/" + kind + "/" + m[2] + "/", true
		}
		if host == "m.instagram.com" || host == "instagr.am" || host == "www.instagr.am" {
			return withQuery("https://www.instagram.com" + path), true
		}
		return "", false
	case host == "x.com", host == "www.x.com", host == "mobile.x.com", host == "m.x.com",
		host == "twitter.com", host == "www.twitter.com", host == "mobile.twitter.com", host == "m.twitter.com":
		if m := reXUserStatus.FindStringSubmatch(path); m != nil {
			return "https://x.com/" + m[1] + "/status/" + m[2], true
		}
		if m := reXWebStatus.FindStringSubmatch(path); m != nil {
			return "https://x.com/i/web/status/" + m[1], true
		}
		// 其它 X 页面（主页、/i/broadcasts/、/i/spaces/、/<user>/live）只折镜像域，
		// 保留路径与查询；twitter.com → x.com 让台账与防撞只有一种写法。
		if host != "x.com" {
			return withQuery("https://x.com" + path), true
		}
		return "", false
	case host == "m.bilibili.com":
		return withQuery("https://www.bilibili.com" + path), true
	case host == "youtube.com", host == "www.youtube.com", host == "m.youtube.com", host == "music.youtube.com", host == "www.youtube-nocookie.com":
		if m := reYTEmbed.FindStringSubmatch(path); m != nil && (host != "www.youtube-nocookie.com" || strings.HasPrefix(path, "/embed/")) {
			q := u.Query()
			q.Set("v", m[1])
			return "https://www.youtube.com/watch?" + q.Encode(), true
		}
		if host == "m.youtube.com" || host == "music.youtube.com" {
			return withQuery("https://www.youtube.com" + path), true
		}
		return "", false
	case host == "nico.ms", host == "www.nico.ms":
		if m := reNicoShort.FindStringSubmatch(path); m != nil {
			if strings.HasPrefix(m[1], "lv") {
				return "https://live.nicovideo.jp/watch/" + m[1], true
			}
			return "https://www.nicovideo.jp/watch/" + m[1], true
		}
		return "", false
	case host == "iesdouyin.com", host == "www.iesdouyin.com":
		if m := reIesDouyin.FindStringSubmatch(path); m != nil {
			kind := "video"
			if m[1] == "note" || m[1] == "slides" {
				kind = "note"
			}
			return "https://www.douyin.com/" + kind + "/" + m[2], true
		}
		return "", false
	case host == "m.twitch.tv":
		return withQuery("https://www.twitch.tv" + path), true
	}
	return "", false
}

var (
	reIDBV     = regexp.MustCompile(`(BV[0-9A-Za-z]{10})`)
	reIDAv     = regexp.MustCompile(`/video/(av\d+)`)
	reIDYT     = regexp.MustCompile(`(?:v=|youtu\.be/|/shorts/|/live/|/embed/)([A-Za-z0-9_-]{11})`)
	reIDNico   = regexp.MustCompile(`/(?:watch|live)/((?:sm|ar|so|lv|nm)\d+)`)
	reIDNicoMS = regexp.MustCompile(`nico\.ms/((?:sm|ar|so|lv|nm)\d+)`)
	reIDDouyin = regexp.MustCompile(`(?:/(?:video|note|music)/|modal_id=)(\d{15,})`)
	reIDIG     = regexp.MustCompile(`instagram\.com/(?:[A-Za-z0-9_.]+/)?(?:p|reel|reels|tv|share)/([A-Za-z0-9_-]+)`)
	reIDX      = regexp.MustCompile(`(?:x|twitter)\.com/(?:i/web/|i/)?(?:[A-Za-z0-9_]{1,20}/)?status(?:es)?/(\d+)`)
	reIDTikTok = regexp.MustCompile(`tiktok\.com/(?:@[^/]+/)?(?:video|photo)/(\d+)`)
	reIDSpace  = regexp.MustCompile(`/i/spaces/([0-9A-Za-z]{13,20})`)
	reIDTwVod  = regexp.MustCompile(`twitch\.tv/videos/(\d+)`)
	reIDTwClip = regexp.MustCompile(`clips\.twitch\.tv/([A-Za-z0-9_-]+)`)
)

// ExternalIDOf 从 URL 里直接抠站点的视频号。批量入队跳过解析、没有 preview，
// 任务因此没有 id——目录退成裸 untitled（10-31 实测：三个视频共用一个目录、
// 定位器认不出成品、报 missing_output）。URL 本身往往就带着号，抠出来当身份，
// 定位器/防撞/台账键全部恢复工作。抠不到回空串，调用方按没有处理。
func ExternalIDOf(raw string) string {
	for _, re := range []*regexp.Regexp{
		reIDBV, reIDAv, reIDYT, reIDNico, reIDNicoMS, reIDDouyin, reIDIG, reIDX,
		reIDTikTok, reIDSpace, reIDTwVod, reIDTwClip,
	} {
		if m := re.FindStringSubmatch(raw); m != nil {
			return m[1]
		}
	}
	return ""
}
