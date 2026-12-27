package server

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/proxy"
	"nagi/internal/ytdlp"
)

// 分享短链识别预案：这些域名本身不含帖子/视频/房间的形状，只能跟随 HTTP 跳转
// 拿到真实页面地址，再交给 CanonicalURL 与后面的识别链。
//
// 只认固定白名单，不做"任何 http 地址都跟跳转"：短链是用户粘贴的外部输入，
// 无差别跟随等于给任意地址一条绕过本机/内网闸的通道（每跳都过 unsafeStreamHost）。
var shortLinkHosts = map[string]bool{
	"t.co":          true, // X / Twitter 的链接包装
	"b23.tv":        true, // B 站分享短链
	"v.douyin.com":  true, // 抖音分享短链
	"vm.tiktok.com": true,
	"vt.tiktok.com": true,
}

// isShortLink 报告这条链接是不是已知的分享短链（需要联网跳转才能认出真实页面）。
// 同域短链（tiktok.com/t/<码>）与 Instagram /share/<码> 也在这里认出来；Instagram
// 的 share 页实测是 200 HTML（无 HTTP 跳转），但 gallery-dl 自己能跟随并抽出帖子，
// 所以它只需过图文门槛，不靠这里的跳转。
func isShortLink(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if shortLinkHosts[host] {
		return true
	}
	path := strings.ToLower(u.Path)
	if host == "tiktok.com" || strings.HasSuffix(host, ".tiktok.com") {
		return strings.HasPrefix(path, "/t/")
	}
	return false
}

// followShortLink 是联网那一半的测试接缝：测试替换它，不连真站点。
var followShortLink = followShortLinkHTTP

// 短链目标在短时间内稳定；缓存成功结果可避免同一短链在解析、图片扫描、
// 批量入队里重复跳转。只缓存成功结果，失败仍即时重试，避免网络抖动被放大。
const shortLinkTTL = 60 * time.Second

type shortResolution struct {
	to string
	at time.Time
}

var (
	shortLinkMu    sync.Mutex
	shortLinkCache = map[string]shortResolution{}
)

func cachedShortTarget(key string) (string, bool) {
	shortLinkMu.Lock()
	defer shortLinkMu.Unlock()
	e, ok := shortLinkCache[key]
	if !ok || time.Since(e.at) > shortLinkTTL {
		return "", false
	}
	return e.to, true
}

func rememberShortTarget(key, to string) {
	shortLinkMu.Lock()
	defer shortLinkMu.Unlock()
	now := time.Now()
	for k, e := range shortLinkCache {
		if now.Sub(e.at) > shortLinkTTL {
			delete(shortLinkCache, k)
		}
	}
	shortLinkCache[key] = shortResolution{to: to, at: now}
}

func followShortLinkHTTP(ctx context.Context, raw string, s config.Settings) (string, error) {
	key := strings.TrimSpace(raw)
	if to, ok := cachedShortTarget(key); ok {
		return to, nil
	}
	scoped := ytdlp.Resolved(s, raw)
	client, err := proxy.ClientFor(config.NormalizeProxy(scoped.Proxy), 8*time.Second)
	if err != nil {
		return "", err
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 6 {
			return errors.New("重定向过多")
		}
		if unsafeStreamHost(req.URL.String()) {
			return errors.New("短链跳到了本机或内网地址")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", pictureUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	// 读掉有上限的响应体再关闭，共享 Transport 才能把这根连接放回空闲池复用。
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	final := ""
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	if resp.StatusCode >= 400 || final == "" || unsafeStreamHost(final) {
		return "", errors.New("短链没展开出可用地址")
	}
	rememberShortTarget(key, final)
	return final, nil
}

// resolveShortLink 把短链展开成真实页面地址；不是短链或展开失败时原样返回，
// 让后面的识别链照常去解析（失败只多等一轮，不会把用户挡在门外）。
func resolveShortLink(ctx context.Context, raw string, s config.Settings) string {
	raw = strings.TrimSpace(raw)
	if !isShortLink(raw) {
		return raw
	}
	final, err := followShortLink(ctx, raw, s)
	if err != nil {
		log.Printf("短链展开失败 %s：%v", redactURL(raw), err)
		return raw
	}
	if ok, _ := ytdlp.ValidateURL(final); !ok {
		return raw
	}
	if final != raw {
		log.Printf("短链展开 %s → %s", redactURL(raw), redactURL(final))
	}
	return final
}
