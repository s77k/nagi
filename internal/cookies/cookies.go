// Package cookies reads/writes Netscape cookie files and maps URLs to sites.
package cookies

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
)

// Site describes one supported login target.
type Site struct {
	Key      string
	Label    string
	LoginURL string
	Domains  []string
	// Live describes how far livestream recording actually goes for this site.
	//   "dvr"  – 正在播的可以录，且能回溯到开播那一刻（--live-from-start）
	//   "live" – 可以录，但只能从点开始的那一刻录，前面播过的不补
	//   ""     – 不支持直播录制
	// 判定依据是 yt-dlp 2026.10.21：--live-from-start 仅支持
	// YouTube / Twitch / TVer / mellow-fan，其余站点即便有直播提取器
	// 也只能从当前时刻起录。别凭印象改这里，改之前先跑
	// yt-dlp --list-extractors 和 yt-dlp --help 核对。
	Live string
}

// Sites keeps the Python ordering (niconico, youtube, bilibili) first, then the
// extra sites added later. yt-dlp drives every one of them, so adding an entry
// here only wires up login cookies, hints and the library grouping.
var Sites = []Site{
	// nicochannel.jp 归到 niconico 只为了让 cookies 能导入/沿用，不单独建站点、
	// 不显示独立标签。频道接口要付费会员，手上没有会员态，未实测 —— 留个口子，
	// 报错照常显示。LiveOf 对 nicochannel 返回空，避免把频道视频当直播。
	{"niconico", "ニコニコ", "https://account.nicovideo.jp/login?popup=1&url=https%3A%2F%2Fwww.nicovideo.jp%2F",
		[]string{"nicovideo.jp", "dwango.jp", "nicochannel.jp"}, "live"},
	{"youtube", "YouTube", "https://accounts.google.com/",
		[]string{"youtube.com", "google.com", "youtu.be"}, "dvr"},
	{"bilibili", "哔哩哔哩", "https://passport.bilibili.com/login",
		[]string{"bilibili.com", "b23.tv"}, "live"},
	// 抖音直播走自研取流（ytdlp.nativeLive → internal/douyin），不再吃 yt-dlp 那个
	// 被挑战页挡死的抽取器；能力填 live：页面数据里没有"从开播那一刻"的证据，
	// 所以只能录当下，界面上不出「从头录制」。点播仍走 yt-dlp，目前会被挡。
	{"douyin", "抖音", "https://www.douyin.com/",
		[]string{"douyin.com", "iesdouyin.com"}, "live"},
	// TikTok 的直播取流包接好了（SIGI_STATE 路，同上一条一样的 live 语义），但
	// **还没真实跑通过**：出口被判 HK，整站 302。用户 11-02 拍板先把能力填上、
	// 由他自己换节点实测 —— 所以这颗按钮现在是"承诺了但未经真机验证"的状态，
	// 录不到时错误卡片会直说是地区问题而不是网络失败。
	{"tiktok", "TikTok", "https://www.tiktok.com/login",
		[]string{"tiktok.com", "tiktokv.com"}, "live"},
	{"twitter", "X", "https://x.com/i/flow/login",
		[]string{"twitter.com", "x.com", "t.co"}, "live"},
	{"instagram", "Instagram", "https://www.instagram.com/accounts/login/",
		[]string{"instagram.com"}, ""},
	{"twitch", "Twitch", "https://www.twitch.tv/login",
		[]string{"twitch.tv"}, "dvr"},
}

// LiveLabel turns the Site.Live code into something the UI can show. Keeping
// the wording here (instead of in JS) means the capability claim and its
// caption cannot drift apart.
func LiveLabel(code string) string {
	switch code {
	case "dvr":
		return "直播·可回溯"
	case "live":
		return "直播·仅当前"
	default:
		return ""
	}
}

// LiveOf reports how far a recording of this URL can reach: "dvr" means the
// part already broadcast can be picked up from the start, "live" means only
// from the moment recording begins, "" means no livestream support.
// It reads the same table the UI shows, so the button and the actual yt-dlp
// flag can never disagree.
func LiveOf(rawurl string) string {
	// nicochannel 的链接归 niconico 只是为了共用 cookie；频道视频不是直播，
	// 不继承 niconico 的 live 能力。以后有会员态、验过频道直播再加。
	if u, err := url.Parse(rawurl); err == nil {
		h := strings.ToLower(u.Hostname())
		if h == "nicochannel.jp" || strings.HasSuffix(h, ".nicochannel.jp") {
			return ""
		}
	}
	if s := SiteByKey(SiteOf(rawurl)); s != nil {
		return s.Live
	}
	return ""
}

// SiteByKey returns the registered site or nil.
func SiteByKey(key string) *Site {
	for i := range Sites {
		if Sites[i].Key == key {
			return &Sites[i]
		}
	}
	return nil
}

// SiteOf maps a URL to a site key, or "other".
func SiteOf(rawurl string) string {
	u, err := url.Parse(rawurl)
	if err != nil {
		return "other"
	}
	host := strings.ToLower(u.Hostname())
	for _, s := range Sites {
		for _, d := range s.Domains {
			if host == d || strings.HasSuffix(host, "."+d) {
				return s.Key
			}
		}
	}
	return "other"
}

// Path is data/cookies/<site>.txt.
func Path(site string) string { return filepath.Join(config.CookiesDir(), site+".txt") }

// Exists reports whether a cookie file is present.
func Exists(site string) bool {
	st, err := os.Stat(Path(site))
	return err == nil && !st.IsDir()
}

// Stats summarises the cookie file for the settings panel.
func Stats(site string) model.CookieStats {
	out := model.CookieStats{Site: site}
	st, err := os.Stat(Path(site))
	if err != nil {
		return out
	}
	raw, err := os.ReadFile(Path(site))
	if err != nil {
		return out
	}
	entries := 0
	for _, ln := range strings.Split(string(raw), "\n") {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "#HttpOnly_") || (ln != "" && !strings.HasPrefix(ln, "#")) {
			entries++
		}
	}
	age := time.Since(st.ModTime()).Hours() / 24
	if age < 0 {
		age = 0
	}
	age = float64(int(age*10+0.5)) / 10
	out.Exists = true
	out.Entries = entries
	out.AgeDays = &age
	return out
}

// Cookie is one Netscape row.
type Cookie struct {
	Domain   string
	Path     string
	Secure   bool
	Expires  int64
	Name     string
	Value    string
	HTTPOnly bool
}

func matchesDomain(domain string, domains []string) bool {
	cd := strings.ToLower(strings.TrimPrefix(domain, "."))
	for _, d := range domains {
		if cd == d || strings.HasSuffix(cd, "."+d) {
			return true
		}
	}
	return false
}

// Parse reads a Netscape cookie file, skipping malformed rows.
func Parse(path string) ([]Cookie, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseReader(f)
}

// ParseReader accepts both plain Netscape rows and the "#HttpOnly_" prefix that
// browser extensions such as "Get cookies.txt LOCALLY" write for httpOnly rows.
func ParseReader(r io.Reader) ([]Cookie, error) {
	var out []Cookie
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		httpOnly := false
		if strings.HasPrefix(line, "#HttpOnly_") {
			line = strings.TrimPrefix(line, "#HttpOnly_")
			httpOnly = true
		} else if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 7 {
			continue
		}
		var exp int64
		fmt.Sscanf(strings.TrimSpace(parts[4]), "%d", &exp)
		out = append(out, Cookie{
			Domain:   parts[0],
			Path:     parts[2],
			Secure:   strings.EqualFold(parts[3], "TRUE"),
			Expires:  exp,
			Name:     parts[5],
			Value:    parts[6],
			HTTPOnly: httpOnly,
		})
	}
	return out, sc.Err()
}

// Import takes a Netscape cookie file and splits it into one file per known
// site. A row belongs to every site whose domain it matches, so a single
// export can fill several files at once.
func Import(raw []byte) (map[string]int, error) {
	rows, err := ParseReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("文件里没有可用 cookie 行（需要 Netscape cookies.txt 格式）")
	}
	out := map[string]int{}
	for _, site := range Sites {
		// Only touch sites that the file actually covers, otherwise a small
		// export would blank out the other sites' saved logins.
		matched := 0
		for _, c := range rows {
			if matchesDomain(c.Domain, site.Domains) {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		n, err := WriteNetscape(site.Key, rows)
		if err != nil {
			return out, err
		}
		if n > 0 {
			out[site.Key] = n
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("没认出站点：文件里的域名不属于 %s", strings.Join(domainsHint(), " / "))
	}
	return out, nil
}

func domainsHint() []string {
	out := make([]string, 0, len(Sites))
	for _, s := range Sites {
		out = append(out, s.Label)
	}
	return out
}

// Header builds a Cookie header for targetURL from the site's cookie file.
func Header(site, targetURL string) string {
	if site == "other" || !Exists(site) {
		return ""
	}
	list, err := Parse(Path(site))
	if err != nil {
		return ""
	}
	host := ""
	if u, err := url.Parse(targetURL); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	now := time.Now().Unix()
	var pairs []string
	for _, c := range list {
		d := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if host != "" && host != d && !strings.HasSuffix(host, "."+d) {
			continue
		}
		if c.Expires > 0 && c.Expires < now {
			continue
		}
		pairs = append(pairs, c.Name+"="+c.Value)
	}
	return strings.Join(pairs, "; ")
}

// Clear removes every exported cookie file and reports how many were deleted.
func Clear() (int, error) {
	entries, err := os.ReadDir(config.CookiesDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	n := 0
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".txt") {
			continue
		}
		if err := os.Remove(filepath.Join(config.CookiesDir(), ent.Name())); err == nil {
			n++
		}
	}
	return n, nil
}

// ClearSite removes only the cookie file of one site so the other logins stay
// usable. It refuses blank sites and anything that is not a known site key,
// which keeps the delete target inside data/cookies/<key>.txt.
func ClearSite(site string) (int, error) {
	site = strings.ToLower(strings.TrimSpace(site))
	if site == "" || strings.ContainsAny(site, `/\.:`) {
		return 0, nil
	}
	if SiteByKey(site) == nil {
		return 0, nil
	}
	p := Path(site)
	if err := os.Remove(p); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	return 1, nil
}

// WriteNetscape stores cookie rows for a site, returning how many matched.
func WriteNetscape(site string, rows []Cookie) (int, error) {
	var keep []Cookie
	spec := SiteByKey(site)
	for _, c := range rows {
		if spec == nil || matchesDomain(c.Domain, spec.Domains) {
			keep = append(keep, c)
		}
	}
	if err := os.MkdirAll(config.CookiesDir(), 0o755); err != nil {
		return 0, err
	}
	var b strings.Builder
	b.WriteString("# Netscape HTTP Cookie File\n")
	b.WriteString("# 本文件含账号会话，切勿提交到仓库或外发\n")
	for _, c := range keep {
		sub := "FALSE"
		if strings.HasPrefix(c.Domain, ".") {
			sub = "TRUE"
		}
		secure := "FALSE"
		if c.Secure {
			secure = "TRUE"
		}
		// Netscape column order: domain, subdomains, path, secure, expiry, name, value.
		// HTTPOnly 在 Netscape 格式里不是独立列，是行首 #HttpOnly_ 前缀——解析侧
		// 认它（ParseReader），写盘不带的话导入→写盘→再导入这一圈就丢位（11-29 审查 M2）。
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			c.Domain, sub, orDefault(c.Path, "/"), secure, c.Expires, c.Name, c.Value)
		if c.HTTPOnly {
			line = "#HttpOnly_" + line
		}
		b.WriteString(line)
	}
	// 原子写：cookies.txt 是账号会话，半截文件会让下一次解析报出"需要登录"这种
	// 看着像站点问题的错。写之前 WriteFileAtomic 自己会补目录。
	if err := config.WriteFileAtomic(Path(site), []byte(b.String()), 0o644); err != nil {
		return 0, err
	}
	return len(keep), nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// LabelOf 返回站点的显示名（图片集出处直接写这个名字）；不认识的键原样返回。
func LabelOf(key string) string {
	for _, s := range Sites {
		if s.Key == key {
			return s.Label
		}
	}
	if key == "" || key == "other" {
		return "其他"
	}
	return key
}
