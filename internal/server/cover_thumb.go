package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/proxy"
	"nagi/internal/ytdlp"
)

// ---------- thumbnails ----------

// thumbAllow is the poster/CDN allow-list for /api/thumb. Everything here is a
// first-party media host for a site we support; a thumbnail is only ever
// fetched from one of them, never from an arbitrary URL in a probe result.
var thumbAllow = []string{
	"nimg.jp", // 覆盖 niconico 全部图片 CDN：goptim.video / secure-dcdn.cdn / nicovideo.cdn / nicolive.cdn 等
	"secure-dcdn.cdn.nimg.jp",
	"listing-thumbnail.live.nicovideo.jp",
	// 生放送/アーカイブ 的番組サムネイル在这支（`cdn-generated.seiga.nicovideo.jp/thumb/…`）。
	// 电台类直播的流里**只有音轨**，画面是站点另外贴的这张图 —— 少了这条域名，
	// 以后录到的电台类就算 yt-dlp 认出了封面也会在这里被拒。
	// ⚠ 补的时候本机拿不到实测样本（lv351628819 的存档 10-28 就报 "Video unavailable"），
	// 真机验一次要等下一条还在播的ニコニコ电台。
	"seiga.nicovideo.jp",
	"nicolive.cdn.nimg.jp",
	// YouTube 的封面域名不只有 i.ytimg.com：播放器接口常返回
	// ytimg.googleusercontent.com 这一支，漏掉它就会整张卡片没有封面，
	// 而且失败是静默的（前端 onerror 直接把 img 摘掉，看不出原因）。
	"ytimg.com",
	"img.youtube.com",
	"ytimg.googleusercontent.com",
	"hdslb.com",
	"biliimg.com",
	"douyinpic.com",
	"twimg.com",
	"tiktokcdn.com",
	"cdninstagram.com",
	"fbcdn.net",
	"jtvnw.net",
}

func thumbAllowed(rawurl string) bool {
	u, err := url.Parse(rawurl)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, a := range thumbAllow {
		if host == a || strings.HasSuffix(host, "."+a) {
			return true
		}
	}
	// 静默失败最难查：前端只把 img 摘掉，日志里什么都不留。这里记一笔，
	// 下次再遇到「没封面」就能直接从日志看出是哪个域名被挡了。
	log.Printf("封面被白名单拒绝：%s", host)
	return false
}

// handleCover 按出处记录直接供**成品旁的同名封面**（§7.1 #142：每个成品带同名
// jpg）。素材库卡片优先用它：批量任务没有解析缓存，站点缩略图那一路对它们
// 永远是空的，而封面就躺在成品旁边。路径由服务端从记录的 output 推导，不接受
// 调用方传的任何路径——没有遍历面。
func (s *Server) handleCover(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	// id 会拼进文件名：遮掉路径分隔符/点/保留字符即可（与 handleFileDelete 同一道闸，
	// 为什么不是"纯 hex"见那处的说明）。
	if id == "" || strings.ContainsAny(id, `/\.:*?"<>|`) {
		writeErr(w, http.StatusBadRequest, "记录编号不合法")
		return
	}
	raw, err := os.ReadFile(config.ProvenanceFile(id))
	if err != nil {
		writeErr(w, http.StatusNotFound, "没有这条记录")
		return
	}
	var rec struct {
		Output string `json:"output"`
	}
	if json.Unmarshal(raw, &rec) != nil || rec.Output == "" {
		writeErr(w, http.StatusNotFound, "这条记录没有成品路径")
		return
	}
	out := config.ProductPath(rec.Output)
	// 图片集：output 是目录，封面取目录里第一张图（文件名带 001- 序号，排在最前
	// 的那张就是它）。
	if st, err := os.Stat(out); err == nil && st.IsDir() {
		if entries, err := os.ReadDir(out); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				switch strings.ToLower(filepath.Ext(e.Name())) {
				case ".jpg", ".jpeg", ".png", ".webp":
					f, err := os.Open(filepath.Join(out, e.Name()))
					if err != nil {
						continue
					}
					defer f.Close()
					w.Header().Set("Content-Type", "image/"+mimeOf(filepath.Ext(e.Name())))
					w.Header().Set("Cache-Control", "max-age=3600")
					io.Copy(w, f)
					return
				}
			}
		}
		writeErr(w, http.StatusNotFound, "这组图片里没有能当封面的文件")
		return
	}
	stem := strings.TrimSuffix(out, filepath.Ext(out))
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp"} {
		p := stem + ext
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		defer f.Close()
		w.Header().Set("Content-Type", "image/"+mimeOf(ext))
		w.Header().Set("Cache-Control", "max-age=3600")
		io.Copy(w, f)
		return
	}
	writeErr(w, http.StatusNotFound, "这条记录没有成品封面")
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("url")
	if !thumbAllowed(raw) {
		writeErr(w, http.StatusForbidden, "封面来源不在白名单")
		return
	}
	cache := config.ThumbFileFor(raw)
	if !fileExists(cache) {
		if err := s.downloadThumb(raw, cache); err != nil {
			// 同上：别让封面无声无息地消失，至少把域名和原因留在日志里。
			log.Printf("封面取不到 %s —— %v", redactURL(raw), err)
			writeErr(w, http.StatusNotFound, "封面取不到")
			return
		}
	}
	f, err := os.Open(cache)
	if err != nil {
		writeErr(w, http.StatusNotFound, "封面取不到")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusNotFound, "封面取不到")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "max-age=86400")
	http.ServeContent(w, r, "thumb.jpg", st.ModTime(), f)
}

func (s *Server) downloadThumb(raw, dest string) error {
	if err := os.MkdirAll(config.ThumbDir(), 0o755); err != nil {
		return err
	}
	// 12-11 复审：封面与图片落盘必须按**同一个目标**选出口。原先这里用
	// proxy.ForSettings（全局出口，不按目标分流），而 fetchPicture 用
	// ytdlp.Resolved —— 境内 CDN 判直连、或该出口自己的 NO_PROXY 命中时，
	// 同一张图在预览与落盘会分属两个出口。两条路统一走 Resolved。
	settings := ytdlp.Resolved(s.Settings(), raw)
	client, err := proxy.ClientFor(config.NormalizeProxy(settings.Proxy), 25*time.Second)
	if err != nil {
		return err
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("重定向过多")
		}
		if !thumbAllowed(req.URL.String()) {
			return fmt.Errorf("重定向到非白名单来源")
		}
		return nil
	}
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return err
	}
	// 完整浏览器 UA：裸 UA 会被部分 CDN 直接拦。
	req.Header.Set("User-Agent", pictureUA)
	// 部分图片 CDN 做防盗链，缺 Referer 直接返 403。带一个同源 Referer 即可取到图，
	// 对不做校验的 CDN（ytimg / nimg 等）也无害。
	if u, perr := url.Parse(raw); perr == nil && u.Hostname() != "" {
		req.Header.Set("Referer", fmt.Sprintf("%s://%s/", u.Scheme, u.Hostname()))
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("封面来源返回 %d", resp.StatusCode)
	}
	// 临时件名带序号（partSeq）：固定名的 <dest>.part 在并发首发同一 URL 时会
	// 被两个写者互相截断交叉写，坏图一旦 rename 进缓存就因 fileExists 只看
	// size>0 而永驻。以 .part 结尾不变，崩溃残留仍归维护区清理扫描器认领。
	tmp := fmt.Sprintf("%s.%d.part", dest, partSeq.Add(1))
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, io.LimitReader(resp.Body, 8<<20))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp) // rename 失败也只清自己的临时件
		return err
	}
	return nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Size() > 0
}
