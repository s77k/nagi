// Package bilibili 只做一件小事：从一个直播间链接问出主播名字。
//
// 为什么需要它：yt-dlp 的 BiliLive 抽取器不给 uploader/channel（10-30 实测
// Meta.Creator 一直是占位「—」），直播文件名就带不上主播名。B 站自己的
// getInfoByRoom 接口里有 data.anchor_info.base_info.uname，但它要 WBI 签名，
// 不签名直接回 code -352（风控）—— 实测过。
//
// 协议是照着 B 站公开的 WBI 算法自己写的（不抄任何第三方实现）：
//  1. GET api.bilibili.com/x/web-interface/nav 拿 data.wbi_img.img_url/sub_url；
//  2. 两个文件名拼起来，按 64 位重排表取前 32 位当 mixin key，缓存 4 小时；
//  3. 参数按 key 排序、urlencode，加上 wts，再接 key 算 md5 → w_rid。
//
// 没登录也能用：请求带 live.bilibili.com 的 Referer/Origin 与浏览器 UA 即可；
// 本程序有 B 站 cookies.txt 时会顺带带上（更稳）。
package bilibili

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	liveHostDefault = "https://api.live.bilibili.com"
	navURLDefault   = "https://api.bilibili.com/x/web-interface/nav"
	userAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36"
	wbiTTL          = 4 * time.Hour
)

// mixinKeyOrder 是 WBI 的公开重排表（64 项），取前 32 位。
var mixinKeyOrder = [64]int{
	46, 47, 18, 2, 53, 8, 23, 32, 15, 50, 10, 31, 58, 3, 45, 35,
	27, 43, 5, 49, 33, 9, 42, 19, 29, 28, 14, 39, 12, 38, 41, 13,
	37, 48, 7, 16, 24, 55, 40, 61, 26, 17, 0, 1, 60, 51, 30, 4,
	22, 25, 54, 21, 56, 59, 6, 63, 57, 62, 11, 36, 20, 34, 44, 52,
}

type wbiKey struct {
	key string
	at  time.Time
}

var (
	keyMu  sync.Mutex
	cached wbiKey
)

// mixinKey 把 nav 返回的两个文件名拼成签名用的 key。
func mixinKey(img, sub string) string {
	full := img + sub
	var b strings.Builder
	for _, i := range mixinKeyOrder[:32] {
		if i < len(full) {
			b.WriteByte(full[i])
		}
	}
	return b.String()
}

// wbiEscape 去掉 WBI 规定要剔除的四个字符（! ' ( ) *）。
func wbiEscape(v string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '!', '\'', '(', ')', '*':
			return -1
		}
		return r
	}, v)
}

// Sign 复刻 WBI 签名：参数按 key 排序、urlencode，拼上 wts，再接 key 取 md5。
// 导出是为了让测试能拿固定输入钉住算法。
func Sign(key string, ts int64, params map[string]string) url.Values {
	q := url.Values{}
	for k, v := range params {
		q.Set(k, wbiEscape(v))
	}
	q.Set("wts", strconv.FormatInt(ts, 10))
	sum := md5.Sum([]byte(q.Encode() + key))
	q.Set("w_rid", hex.EncodeToString(sum[:]))
	return q
}

// RoomID 从直播间链接里取房间号：只认第一段纯数字（/1741666338）。
// B 站直播的链接形状只有这一种；短号（/6）本身也是数字，接口会自己换算成真实房间号。
func RoomID(rawURL string) (int64, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return 0, false
	}
	host := strings.ToLower(u.Hostname())
	if host != "live.bilibili.com" && host != "www.bilibili.com" {
		return 0, false
	}
	seg := strings.Trim(strings.TrimPrefix(u.Path, "/"), "/")
	if i := strings.IndexByte(seg, '/'); i >= 0 {
		seg = seg[:i]
	}
	if seg == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(seg, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// AnchorName 问一次主播名。调用方拿到错误一律当"没名字"处理 —— 一个名字不该
// 挡住解析，也不该在界面上冒红。
func AnchorName(ctx context.Context, rawURL string, hc *http.Client, cookie string) (string, error) {
	return anchorName(ctx, rawURL, hc, cookie, navURLDefault, liveHostDefault)
}

func anchorName(ctx context.Context, rawURL string, hc *http.Client, cookie, navURL, liveHost string) (string, error) {
	room, ok := RoomID(rawURL)
	if !ok {
		return "", errors.New("链接里没有直播间号")
	}
	key, err := fetchWBIKey(ctx, hc, cookie, navURL)
	if err != nil {
		return "", err
	}
	q := Sign(key, time.Now().Unix(), map[string]string{
		"room_id":      strconv.FormatInt(room, 10),
		"web_location": "444.8",
	})
	u := liveHost + "/xlive/web-room/v1/index/getInfoByRoom?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	setHeaders(req, cookie)
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("B站房间信息读取失败（HTTP %d）", resp.StatusCode)
	}
	var body struct {
		Code int `json:"code"`
		Data struct {
			Anchor struct {
				Base struct {
					Uname string `json:"uname"`
				} `json:"base_info"`
			} `json:"anchor_info"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	if body.Code != 0 {
		return "", fmt.Errorf("B站房间信息返回错误（code %d）", body.Code)
	}
	name := strings.TrimSpace(body.Data.Anchor.Base.Uname)
	if name == "" {
		return "", errors.New("B站用户信息里没有昵称")
	}
	return name, nil
}

// fetchWBIKey 取并缓存 WBI key（4 小时）。nav 接口本身不需要签名。
func fetchWBIKey(ctx context.Context, hc *http.Client, cookie, navURL string) (string, error) {
	keyMu.Lock()
	defer keyMu.Unlock()
	if cached.key != "" && time.Since(cached.at) < wbiTTL {
		return cached.key, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, navURL, nil)
	if err != nil {
		return "", err
	}
	setHeaders(req, cookie)
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("B站账号信息读取失败（HTTP %d）", resp.StatusCode)
	}
	var body struct {
		Data struct {
			Wbi struct {
				ImgURL string `json:"img_url"`
				SubURL string `json:"sub_url"`
			} `json:"wbi_img"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	img := baseName(body.Data.Wbi.ImgURL)
	sub := baseName(body.Data.Wbi.SubURL)
	if len(img) < 32 || len(sub) < 32 {
		return "", errors.New("nav 没给全 wbi_img")
	}
	key := mixinKey(img, sub)
	if key == "" {
		return "", errors.New("算不出 WBI key")
	}
	cached = wbiKey{key: key, at: time.Now()}
	return key, nil
}

// baseName 取 URL 最后一段、去掉扩展名（"…/7cd08494.png" → "7cd08494"）。
func baseName(raw string) string {
	s := raw
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s = s[:i]
	}
	return s
}

func setHeaders(req *http.Request, cookie string) {
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")
	req.Header.Set("Accept-Language", "zh-CN")
	req.Header.Set("Referer", "https://live.bilibili.com/")
	req.Header.Set("Origin", "https://live.bilibili.com")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
}
