package gallerydl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/proxy"
)

// gallery-dl 1.32.21 没有抖音提取器（实测 -j 对 /note/<id> 回 Unsupported URL），
// yt-dlp 的 DouyinIE 对图文帖又只把背景音乐 mp3 当视频吐出来（media_type=2 时
// aweme_detail.images 才是正文图，video.play_addr 只是一首 .mp3）。所以抖音图文
// 自己走详情接口取 images，不假手 gallery-dl.exe。
//
// 协议与 plugins/douyin-argus/yt_dlp_plugins/extractor/douyin_argus.py 保持同一套：
// ArgusSecurityPlugin 要求精确小写的 x-tt-argus: 1 与 uifid 头，Go 的 Header.Set
// 会把键规范成 "X-Tt-Argus" 而被网关判 Signature Not Found，必须直接写 map 键。
var (
	douyinNoteRe = regexp.MustCompile(`^https?://(?:www\.)?douyin\.com/note/([0-9]+)/?($|\?)`)
	douyinPostRe = regexp.MustCompile(`^https?://(?:www\.)?douyin\.com/(?:note|video)/([0-9]+)/?($|\?)`)
)

// DouyinNote 报告是不是抖音图文帖专属地址（/note/<id>）。
func DouyinNote(raw string) bool { return douyinNoteRe.MatchString(raw) }

// DouyinPost 报告是不是抖音帖子级地址（/note/ 图文，或可能含图的 /video/）。
// 个人主页、直播间、仿冒域一律不放行，避免把整账号的图倒进勾选器。
func DouyinPost(raw string) bool { return douyinPostRe.MatchString(raw) }

var (
	douyinDetailAPI = "https://www.douyin.com/aweme/v1/web/aweme/detail/"
	douyinClientFor = proxy.ClientFor
)

const douyinUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

func scanDouyin(ctx context.Context, targetURL string, s config.Settings) (Result, error) {
	m := douyinPostRe.FindStringSubmatch(targetURL)
	if m == nil {
		return Result{}, errors.New("不是抖音帖子级链接")
	}
	resolved := s
	if s.AutoProxy {
		resolved = forTarget(s, targetURL)
	}
	client, err := douyinClientFor(resolved.Proxy, 20*time.Second)
	if err != nil {
		return Result{}, err
	}
	cookie, uifid := douyinCookieHeader()
	req, err := douyinRequest(ctx, m[1], cookie, uifid)
	if err != nil {
		return Result{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return Result{}, err
	}
	if resp.StatusCode == http.StatusForbidden {
		return Result{}, errors.New("抖音接口拒绝这次请求（403）：重新导一份含 UIFID 的 cookies.txt 再试")
	}
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("抖音详情接口返回 HTTP %d", resp.StatusCode)
	}
	return parseDouyinDetail(body)
}

func douyinCookieHeader() (string, string) {
	if !cookies.Exists("douyin") {
		return "", ""
	}
	header := cookies.Header("douyin", "https://www.douyin.com/")
	list, err := cookies.Parse(cookies.Path("douyin"))
	if err != nil {
		return header, ""
	}
	now := time.Now().Unix()
	for _, c := range list {
		if (c.Name == "UIFID" || c.Name == "UIFID_TEMP") && c.Value != "" &&
			(c.Expires <= 0 || c.Expires > now) {
			return header, c.Value
		}
	}
	return header, ""
}

func douyinRequest(ctx context.Context, id, cookie, uifid string) (*http.Request, error) {
	u := douyinDetailAPI + "?device_platform=webapp&aid=6383&aweme_id=" + url.QueryEscape(id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", douyinUA)
	req.Header.Set("Referer", "https://www.douyin.com/")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	req.Header.Set("Accept-Encoding", "identity")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	// ⚠ 直接写 map 键，不能走 Header.Set（会被规范化成 X-Tt-Argus）。
	req.Header["x-tt-argus"] = []string{"1"}
	if uifid != "" {
		req.Header["uifid"] = []string{uifid}
	}
	return req, nil
}

// parseDouyinDetail 把 aweme_detail.images 折成图片通道的 Result。
// 没有 images 时返回零 Items（不是错误），让上层照旧说「可能是视频帖」。
func parseDouyinDetail(body []byte) (Result, error) {
	var payload struct {
		StatusCode  int `json:"status_code"`
		AwemeDetail *struct {
			AwemeID string `json:"aweme_id"`
			Desc    string `json:"desc"`
			Author  struct {
				Nickname string `json:"nickname"`
			} `json:"author"`
			Images []struct {
				URLList []string `json:"url_list"`
				Width   int      `json:"width"`
				Height  int      `json:"height"`
			} `json:"images"`
		} `json:"aweme_detail"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return Result{}, fmt.Errorf("抖音详情返回不是 JSON：%v", err)
	}
	if payload.AwemeDetail == nil {
		if payload.StatusCode != 0 {
			return Result{}, fmt.Errorf("抖音详情接口业务码 %d，重新导一份含 UIFID 的 cookies.txt 再试", payload.StatusCode)
		}
		return Result{}, errors.New("抖音详情接口没返回帖子内容：补一份含 UIFID 的 cookies.txt 再试")
	}
	d := payload.AwemeDetail
	out := Result{Title: buildTitle(d.Author.Nickname, d.AwemeID, d.Desc)}
	for _, im := range d.Images {
		u := pickDouyinImageURL(im.URLList)
		if u == "" {
			continue
		}
		out.Items = append(out.Items, Item{URL: u, Width: im.Width, Height: im.Height})
	}
	out.PureImages = len(out.Items) > 0
	return out, nil
}

// pickDouyinImageURL 从同一个图的多条 CDN 直链里优先挑 jpeg/jpg/png，
// 都认不出就取第一条。签名绑在整条 URL 上，绝不自己拼后缀或改参数。
func pickDouyinImageURL(list []string) string {
	fallback := ""
	for _, raw := range list {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		if fallback == "" {
			fallback = u
		}
		if parsed, err := url.Parse(u); err == nil {
			p := strings.ToLower(parsed.Path)
			if strings.Contains(p, ".jpeg") || strings.Contains(p, ".jpg") || strings.Contains(p, ".png") {
				return u
			}
		}
	}
	return fallback
}
