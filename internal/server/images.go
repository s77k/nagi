package server

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"nagi/internal/textutil"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/engine"
	"nagi/internal/gallerydl"
	"nagi/internal/guard"
	"nagi/internal/proxy"
	"nagi/internal/ytdlp"
)

// ---------- picture picker ----------
//
// Some links carry pictures but no video (X image tweets, Bilibili text
// posts). yt-dlp refuses those outright, so gallery-dl extracts the post's
// media via the site API instead — exactly this post's pictures, nothing from
// the recommendation feed around it.

var scanIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// scanImagePost 是图片扫描入口的测试接缝：测试替换它，不连真 gallery-dl。
var scanImagePost = gallerydl.ScanContext

var pictureUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

type imageScanIn struct {
	URL string `json:"url"`
}

// douyinScanWithoutGalleryDL 判这条链接是否可能是不需要 gallery-dl 的抖音帖子：
// 要么折规范后已是主站 /note/ 或 /video/<id>，要么是 v.douyin.com 短链（展开后
// 可能落到这两类）。其他链接缺 gallery-dl 时仍应直接 503，不联网展开。
func douyinScanWithoutGalleryDL(raw string) bool {
	if gallerydl.DouyinPost(gallerydl.Canonical(raw)) {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && strings.EqualFold(u.Hostname(), "v.douyin.com")
}

// handleImageScan 把帖子链接交给 gallery-dl，列出这一条帖子里的图。
// 扫描从「浏览器渲染页面、在 DOM 里扒 <img>」换成站点 API 精确抽取：推荐流
// 头像、相关帖的图混进来，那是 DOM 扫描的结构性缺陷；API 只认帖子短代码，
// 从源头根治。仍要人过一遍勾选器——API 抽的是"帖子有什么"，"想要哪几张"
// 这一步人的口径说了算。
func (s *Server) handleImageScan(w http.ResponseWriter, r *http.Request) {
	var body imageScanIn
	if !decodeBody(w, r, &body) {
		return
	}
	if ok, why := ytdlp.ValidateURL(body.URL); !ok {
		writeErr(w, http.StatusBadRequest, why)
		return
	}
	// 缺 gallery-dl 是安装问题，先报掉，不必为一条注定用不了的链接去联网展开短链。
	// 抖音帖子由 Go 侧详情接口直取、不依赖 gallery-dl.exe：除已折成主站帖子地址
	// 的链接外，v.douyin.com 短链展开后也可能是图文帖，同样放行到展开之后再判。
	if gallerydl.Exe() == "" && !douyinScanWithoutGalleryDL(body.URL) {
		writeErr(w, http.StatusServiceUnavailable,
			"程序目录的 bin 文件夹里没有 gallery-dl.exe，图文识别用不了。到「设置 → 维护 → 环境与更新」点「下载」安装，或手动把它放进 bin 文件夹再试")
		return
	}
	// 分享短链先展开（t.co / b23.tv / v.douyin.com 等本身没有帖子形状），
	// 再折页面壳/镜像域——否则门槛认不出它们。
	if target := resolveShortLink(r.Context(), body.URL, s.Settings()); target != body.URL {
		body.URL = target
	}
	// B站动态页壳（t.bilibili.com/<id>、/dynamic/<id>）折成 opus——errorsx 承诺
	// 过「已改为识别图片」，门槛要认同一批链接（11-22 审查 P1）。
	body.URL = gallerydl.Canonical(body.URL)
	if !gallerydl.Scannable(body.URL) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false,
			"error": "图文识别认这五种链接：Instagram 帖子（/p/、/reel/、/share/…）、X 帖子（/status/…）、B站图文动态（/opus/…）、抖音图文帖（/note/、/video/ 图文）、TikTok 图集（/@用户/photo/…）。主页和视频链接不归它管"})
		return
	}
	// 展开后最终确认：不是抖音帖子又缺 gallery-dl，照样按安装问题报掉。
	if !gallerydl.DouyinPost(body.URL) && gallerydl.Exe() == "" {
		writeErr(w, http.StatusServiceUnavailable,
			"程序目录的 bin 文件夹里没有 gallery-dl.exe，图文识别用不了。到「设置 → 维护 → 环境与更新」点「下载」安装，或手动把它放进 bin 文件夹再试")
		return
	}

	started := time.Now()
	sc, err := scanImagePost(r.Context(), body.URL, s.Settings())
	if err != nil {
		// cookie 过期、链接失效这些"人能看懂的原因"都在 err 里，原样透传。
		// 「图片识别没成功：」前缀由前端统一加，这里不重复。
		log.Printf("gallery-dl 扫描 %s 失败：%v", redactURL(body.URL), err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if len(sc.Items) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "这个帖子里没有图片（可能是视频帖）"})
		return
	}
	writeImagePicker(w, body.URL, sc, time.Since(started))
}

func writeImagePicker(w http.ResponseWriter, source string, sc gallerydl.Result, elapsed time.Duration) {
	if n := dropStaleScanCaches(); n > 0 {
		log.Printf("清理遗留的图片预览缓存：%d 个过期会话", n)
	}
	log.Printf("图片扫描 %s：gallery-dl 命中 %d 张（%v）",
		redactURL(source), len(sc.Items), elapsed.Round(100*time.Millisecond))
	sid, err := newScanID()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法创建预览缓存")
		return
	}
	items := make([]map[string]any, 0, len(sc.Items))
	// 预览地址白名单：/api/images/thumb 只服务这次扫描真正列出来的地址（见
	// handleImageThumb 的能力校验）。少了这份清单，任何页面都能拿一个猜得到的
	// sid 让本机替它去取任意图片。
	allowed := make([]string, 0, len(sc.Items)*2)
	for _, it := range sc.Items {
		// gallery-dl 给的是抽取器自己的原样直链，url 即下载地址——不再有
		// "升级成原图"的猜测，也就不再需要页面原样的回退份。
		// 预览走 /api/images/thumb 代理（Instagram 的签名地址缺本站 cookie
		// 回 404），所以源页面地址要留在会话里。宽高来自 kwdict，喂勾选器尺寸栏。
		base := "/api/images/thumb?sid=" + sid + "&u="
		thumb := gallerydl.ThumbURL(it.URL)
		item := map[string]any{
			"url": it.URL, "kind": "content",
			"width": it.Width, "height": it.Height,
			"thumb": base + url.QueryEscape(thumb),
		}
		if thumb != it.URL {
			item["full"] = base + url.QueryEscape(it.URL)
		}
		items = append(items, item)
		allowed = append(allowed, thumb, it.URL)
	}
	persistScanSource(sid, source)
	if err := persistScanItems(sid, allowed); err != nil {
		// 白名单写不进去，预览会整片 404 —— 宁可现在说清楚，也别让人对着
		// 一格格裂图猜是网络问题。
		log.Printf("图片预览白名单写失败 %s：%v", sid, err)
		writeErr(w, http.StatusInternalServerError, "无法创建预览缓存")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "sid": sid, "title": sc.Title, "items": items, "url": source,
	})
}

// srcIndexFile holds the page URL the scan came from so previews can be
// fetched with the right site's cookies.
const srcIndexFile = "_src.txt"

// persistScanSource / loadScanSource keep the page URL that produced a scan.
// The picker only ever sends back CDN URLs, and those carry no hint of which
// site they came from — which matters because Instagram's signed CDN links
// answer 404 unless the request carries that site's cookies.
func persistScanSource(sid, src string) {
	if src == "" {
		return
	}
	dir := config.ScanSessionDir(sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("图片来源会话建不出来 %s：%v（Instagram 预览将逐张 404）", sid, err)
		return
	}
	if err := config.WriteFileAtomic(filepath.Join(dir, srcIndexFile), []byte(src), 0o644); err != nil {
		log.Printf("图片来源会话写失败 %s：%v（Instagram 预览将逐张 404）", sid, err)
	}
}

func loadScanSource(sid string) string {
	b, err := os.ReadFile(filepath.Join(config.ScanSessionDir(sid), srcIndexFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// itemsIndexFile 记这次扫描真正列出来的图片地址（缩略图与原图各一条）。
const itemsIndexFile = "_items.json"

// persistScanItems 把预览白名单写进会话目录。/api/images/thumb 靠它认"这张图
// 是不是这次识别出来的"——sid 只是个 16 位十六进制串，猜得到；白名单猜不到。
func persistScanItems(sid string, urls []string) error {
	dir := config.ScanSessionDir(sid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(urls)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(filepath.Join(dir, itemsIndexFile), raw, 0o644)
}

// loadScanItems 读白名单。第二个返回值 false = 会话不存在或清单读不出来（会话
// 过期、被取消、旧版本留下的目录），调用方必须据此拒绝，而不是当成"空清单放行"。
func loadScanItems(sid string) (map[string]bool, bool) {
	raw, err := os.ReadFile(filepath.Join(config.ScanSessionDir(sid), itemsIndexFile))
	if err != nil {
		return nil, false
	}
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	set := make(map[string]bool, len(list))
	for _, u := range list {
		set[u] = true
	}
	return set, true
}

// writeSourceCredential 往成品夹里写来源凭据。文件夹名只取标题，同名不同来源的
// 两个帖子会落进同一个夹子；直接覆盖就把先来那组的出处抹掉了（这组图从此追不回
// 是从哪个页面来的）。所以一行一个来源、重复的不写第二遍。
func writeSourceCredential(folder, src string) error {
	src = strings.TrimSpace(src)
	if src == "" {
		return nil
	}
	p := filepath.Join(folder, srcIndexFile)
	lines := []string{}
	if raw, err := os.ReadFile(p); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if line == src {
				return nil // 同一来源重复保存，不用再写一遍
			}
			lines = append(lines, line)
		}
	}
	lines = append(lines, src)
	return config.WriteFileAtomic(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

// handleImageThumb proxies one preview into the per-scan scratch folder.
func (s *Server) handleImageThumb(w http.ResponseWriter, r *http.Request) {
	sid := strings.TrimSpace(r.URL.Query().Get("sid"))
	raw := strings.TrimSpace(r.URL.Query().Get("u"))
	if !scanIDPattern.MatchString(sid) {
		writeErr(w, http.StatusBadRequest, "图片预览不存在")
		return
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		writeErr(w, http.StatusBadRequest, "不支持的图片地址")
		return
	}
	// sid 是能力令牌，不是目录名：会话必须真实存在，且 u 必须是这次扫描列出来的
	// 地址之一。少了这道闸，任何页面都能用
	// <img src="…/api/images/thumb?sid=0000000000000000&u=任意地址"> 让本机替它取图
	// —— SSRF 闸只挡本机与内网，挡不住"经我的代理出口去取别人的图"，也挡不住往
	// data/imgscan 里灌盘（单张上限 32 MB，24 小时后才回收）。
	allowed, ok := loadScanItems(sid)
	if !ok {
		writeErr(w, http.StatusNotFound, "图片预览已失效，请重新识别一次")
		return
	}
	if !allowed[raw] {
		writeErr(w, http.StatusForbidden, "这张图不属于这次识别")
		return
	}

	dir := config.ScanSessionDir(sid)
	sum := sha1.Sum([]byte(raw))
	cache := filepath.Join(dir, hex.EncodeToString(sum[:])+".img")
	if !fileExists(cache) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			writeErr(w, http.StatusInternalServerError, "无法创建预览缓存")
			return
		}
		// Instagram 的 CDN 地址带签名，缺了本站 cookie 时会被判 404，
		// 所以这里按「源页面」取会话，而不是按 CDN 域名（那样一条都匹配不上）。
		src := loadScanSource(sid)
		if err := s.fetchPicture(raw, cache, 25*time.Second, cookies.Header(cookies.SiteOf(src), src)); err != nil {
			log.Printf("图片预览取不到 %s —— %v", redactURL(raw), err)
			writeErr(w, http.StatusNotFound, "预览取不到")
			return
		}
	}
	f, err := os.Open(cache)
	if err != nil {
		writeErr(w, http.StatusNotFound, "预览取不到")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusNotFound, "预览取不到")
		return
	}
	w.Header().Set("Cache-Control", "max-age=3600")
	http.ServeContent(w, r, filepath.Base(cache), st.ModTime(), f)
}

type imageDownloadIn struct {
	SID   string   `json:"sid"`
	URL   string   `json:"url"`
	Title string   `json:"title"`
	Items []string `json:"items"`
}

// handleImageDownload saves the ticked pictures, then drops every preview made
// for this scan so nothing is left behind.
func (s *Server) handleImageDownload(w http.ResponseWriter, r *http.Request) {
	var body imageDownloadIn
	if !decodeBody(w, r, &body) {
		return
	}
	if len(body.Items) == 0 {
		writeErr(w, http.StatusBadRequest, "还没有勾选任何图片")
		return
	}
	if !scanIDPattern.MatchString(body.SID) {
		writeErr(w, http.StatusBadRequest, "图片预览已失效，请重新识别一次")
		return
	}
	// 和 /api/images/thumb 共用同一道能力闸：sid 只是 16 位十六进制串，
	// 少了白名单校验，任何扩展都能让本机按用户代理出口抓任意地址，
	// 还能借 body.SID 删掉别的识别会话的预览缓存。
	allowed, ok := loadScanItems(body.SID)
	if !ok {
		writeErr(w, http.StatusNotFound, "图片预览已失效，请重新识别一次")
		return
	}
	for _, item := range body.Items {
		if !allowed[item] {
			writeErr(w, http.StatusForbidden, "这些图片不属于这次识别")
			return
		}
	}

	settings := s.Settings()
	outRoot, err := config.OutputDir(settings)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "保存目录不可用，请检查路径和写入权限")
		return
	}
	siteKey := cookies.SiteOf(body.URL)
	prefix := filepath.Join(outRoot, engine.DirImages, siteKey)
	title := sanitizeFolder(body.Title)
	folder := filepath.Join(prefix, title)
	// 父路径是用户选的，不能动；只有目录本身逼近 Windows 260 字符上限时才缩末级标题。
	if utf8.RuneCountInString(folder) > 260 {
		keep := 260 - utf8.RuneCountInString(prefix) - 1
		if keep < 1 {
			keep = 1
		}
		if t := strings.Trim(textutil.Clip(title, keep, ""), " ."); t != "" {
			title = t
		} else {
			title = "未命名"
		}
		folder = filepath.Join(prefix, title)
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "无法创建保存目录")
		return
	}

	// 下载与预览走同一条路：CDN 认的是源站点的会话，不是 CDN 域名。
	cookieHeader := cookies.Header(siteKey, body.URL)

	// 队列卡片：和视频任务共用 Task，卡片才长得一样（11-03 他的口径）。
	task := s.eng.AddImageSet(body.URL, body.Title, siteKey, len(body.Items), folder)
	var finalBytes int64
	// 只有编号预留需要互斥：文件写入与网络下载都不持锁，不同标题夹的保存
	// 互不阻塞。
	start := reserveImageNumbers(folder, len(body.Items))
	defer releaseImageNumbers(folder)
	saved, failed, skipped, failures := saveImages(body.Items, folder, start,
		func(raw, dest string) error {
			return fetchPictureFn(s, raw, dest, 60*time.Second, cookieHeader)
		},
		func(done int, bytes int64) {
			finalBytes = bytes // 回调串行，saveImages 等全部 worker 结束才返回。
			s.eng.ImageSetProgress(task.ID, done, bytes)
		},
		func() bool { return s.eng.Stopped(task.ID) },
	)

	// 行已经被删（用户中途把卡片删了）就不能再写 provenance：卡片没了记录还在，
	// 素材库里就是一条指向不存在任务的幽灵出处。判据用 TaskByID（行在才写），
	// 不用 Stopped —— Cancel 路已存下部分仍写记录是既有语义，不在这里改。
	if saved > 0 && s.eng.TaskByID(task.ID) != nil {
		// 素材夹里唯一保留的边车就是这个来源凭据：识别阶段的缓存（含 _src.txt）
		// 在这一步之后整目录删掉，不往成品夹里落一份的话，没有任何东西还能回答
		// "这组图片是从哪个页面来的"（实测现有 18 张成品图全都追不回出处，就是这个
		// 原因）。同名不同来源的另一个帖子落进同一个夹子时不能覆盖，追加一行。
		if err := writeSourceCredential(folder, body.URL); err != nil {
			log.Printf("图片来源凭据 _src.txt 写失败 %s：%v（这组图将追不回出处）", folder, err)
		}
		// 出处记录：素材库的「图片集」卡片就是从这里读的。output 指向**目录**，
		// handleFiles / handleCover 对目录各有一条分支。落盘前过 `StorePath`，
		// 和视频记录同一套规矩：项目内的存相对（整个文件夹改名换盘还认得），
		// 项目外的存绝对 —— 两份口径迟早会对不上（11-03 体检 N-2）。
		rec := map[string]any{
			"kind": "images", "task_id": task.ID,
			"recorded_at": time.Now().Format("2006-01-02 15:04:05"),
			"output":      config.StorePath(folder), "count": saved,
			"bytes":  finalBytes,
			"source": body.URL, "source_url": body.URL, "title": body.Title,
			"platform": cookies.LabelOf(siteKey),
		}
		if raw, err := json.MarshalIndent(rec, "", " "); err == nil {
			id, _ := newScanID()
			if err := config.WriteFileAtomic(config.ProvenanceFile(id), raw, 0o644); err != nil {
				log.Printf("图片集出处记录写失败：%v（素材库会看不到这一组）", err)
			}
		}
	}

	// 收尾：取消 / 一张都没成 / 正常。
	status, text, advice := "finished", "", ""
	if skipped > 0 || s.eng.Stopped(task.ID) {
		status = "canceled"
	} else if saved == 0 {
		status, text = "error", "一张都没存下来"
		advice = textutil.Clip(strings.Join(failures, "；"), 300, "")
	}
	status = s.eng.EndImageSet(task.ID, status, text, advice)

	// Previews are scratch: after the pick they are pure dead weight.
	cleaned := 0
	cacheDir := config.ScanSessionDir(body.SID)
	if st, err := os.Stat(cacheDir); err == nil && st.IsDir() {
		if entries, err := os.ReadDir(cacheDir); err == nil {
			cleaned = len(entries)
		}
		_ = os.RemoveAll(cacheDir)
	}

	log.Printf("图片下载 %s 成功 %d 失败 %d 跳过 %d，清理预览 %d 项 -> %s", body.URL, saved, failed, skipped, cleaned, folder)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "status": status, "dir": folder, "saved": saved, "failed": failed, "skipped": skipped,
		"failures": failures, "cleaned": cleaned, "task_id": task.ID,
	})
}

// partSeq 给下载临时件发序号。downloadThumb 与 fetchPicture 都先把响应落到 dest
// 旁的临时件再 rename 进缓存，以前两处共用固定名 <dest>.part：并发首发同一个
// 未缓存的 URL 时两个写者会互相截断交叉写，先完成者把混合内容 rename 进缓存
// —— fileExists 只看 size>0，坏图从此永驻。序号让每次下载拿自己的临时件。
// 临时件归宿按落点分两种：downloadThumb 落 thumbs/、图片下载落输出树，
// 两者的 .part 崩溃残留都由维护区扫描器认领；图片预览落 data/imgscan/<sid>/，
// 不在扫描根里，靠选择器关闭时整目录回收、弃扫的由 dropStaleScanCaches 按 24h 收掉。
var partSeq atomic.Uint64

// 同一标题夹的并发保存要共用一段连续编号（§8 P1 遗留），但**锁只覆盖编号
// 预留**：若把整段 saveImages 锁住，网络下载（每张最长 60 秒）会被串行化，
// 两个毫不相干的帖子也会互相阻塞。这里按文件夹记录「已预留到哪」，在途批次
// 全部结束才回收记录；之后再来请求会重新读目录已有编号。
type imageNumberReservation struct {
	next   int // 下一个可分配的起始序号（saveImages 的 start）
	active int // 正在进行的保存批次数
}

var (
	imageNumberMu sync.Mutex
	imageNumbers  = map[string]*imageNumberReservation{}
)

func imageNumberKey(folder string) string {
	// Windows 文件系统大小写不敏感：同名标题只差大小写也必须落进同一个槽。
	return strings.ToLower(filepath.Clean(folder))
}

// reserveImageNumbers 在锁内为 folder 的 n 张图预留一段连续编号。
func reserveImageNumbers(folder string, n int) int {
	if n < 1 {
		n = 1
	}
	key := imageNumberKey(folder)
	imageNumberMu.Lock()
	defer imageNumberMu.Unlock()
	slot := imageNumbers[key]
	if slot == nil {
		slot = &imageNumberReservation{next: nextImageIndex(folder)}
		imageNumbers[key] = slot
	}
	start := slot.next
	slot.next += n
	slot.active++
	return start
}

// releaseImageNumbers 结束本批保存：所有在途批次都退出后才删槽，避免提前
// 丢失高水位、让正在重叠的下一批回退到已被占用的编号。
func releaseImageNumbers(folder string) {
	key := imageNumberKey(folder)
	imageNumberMu.Lock()
	defer imageNumberMu.Unlock()
	slot := imageNumbers[key]
	if slot == nil {
		return
	}
	slot.active--
	if slot.active <= 0 {
		delete(imageNumbers, key)
	}
}

// fetchPictureFn 是图片下载的测试接缝：单测替换它，不连真站点（fetchPicture
// 会拒绝本机/内网地址，单测没法用 httptest 当图源）。
var fetchPictureFn = func(s *Server, raw, dest string, timeout time.Duration, cookieHeader string) error {
	return s.fetchPicture(raw, dest, timeout, cookieHeader)
}

// fetchPicture pulls one picture with the same proxy settings as everywhere
// else, plus a same-origin Referer because several CDNs serve hotlink blocks.
func (s *Server) fetchPicture(raw, dest string, timeout time.Duration, cookieHeader string) error {
	// 地址是从抽取结果来的，不是我们给的。不挡本机/内网就等于给任意页面一条
	// 读本机端口的通道 —— 包括 nagi 自己 8765 上的写接口（handoff 那条路早就挡了，
	// 见 unsafeStreamHost；取图这一路是漏的，11-02 审查时补上）。
	if unsafeStreamHost(raw) {
		return errors.New("图片地址指向本机、内网或无效地址，已拒绝")
	}
	// 代理按目标分域（用户 11-21 口径：YouTube 这类只能走代理，代理和直连要
	// 分开）：scontent / pbs.twimg 是境外，hdslb 是境内。与视频通道同一套
	// ytdlp.Resolved —— auto 时按目标选出口，手填时照填的来。
	settings := ytdlp.Resolved(s.Settings(), raw)
	client, err := proxy.ClientFor(config.NormalizeProxy(settings.Proxy), timeout)
	if err != nil {
		return err
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("重定向过多")
		}
		// 每一跳都重新验：起手干净不代表 302 之后还干净。
		if unsafeStreamHost(req.URL.String()) {
			return errors.New("图片被重定向到本机、内网或无效地址，已拒绝")
		}
		return nil
	}
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", pictureUA)
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
	if cookieHeader != "" {
		req.Header.Set("Cookie", cookieHeader)
	}
	if u, err := url.Parse(raw); err == nil {
		req.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("来源返回 %d", resp.StatusCode)
	}

	tmp := fmt.Sprintf("%s.%d.part", dest, partSeq.Add(1))
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	// 上限必须有：预览夹里存的是原图，而"多大算异常"没人管的话，一次弃扫就能把盘
	// 占住（这条通道以前是无上限 io.Copy）。多读 1 字节用来判断"是不是超了"。
	const maxPreviewBytes = 32 << 20
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxPreviewBytes+1))
	if err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if n > maxPreviewBytes {
		f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("图片超过 %d MB，未保存", maxPreviewBytes>>20)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if st, err := os.Stat(tmp); err != nil || st.Size() == 0 {
		_ = os.Remove(tmp)
		return errors.New("抓到的内容为空")
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp) // rename 失败也只清自己的临时件，不留扫描器可认的坏缓存
		return err
	}
	return nil
}

// handleImageCancel ditches previews for a scan the user walked away from.
func (s *Server) handleImageCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SID string `json:"sid"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	n := 0
	if scanIDPattern.MatchString(body.SID) {
		dir := config.ScanSessionDir(body.SID)
		if entries, err := os.ReadDir(dir); err == nil {
			n = len(entries)
		}
		_ = os.RemoveAll(dir)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleaned": n})
}

func newScanID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func shortHash(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}

var safeFolder = regexp.MustCompile(`[^0-9A-Za-z一-龥._ -]+`)

// 保留旧三位前缀；%03d 超过 999 后要求匹配短哈希，避免把日期当成序号。
var longImageName = regexp.MustCompile(`^[1-9][0-9]{3,8}-[0-9a-f]{8}\.[a-z]+$`)

// nextImageIndex 返回已有的最大序号。
func nextImageIndex(folder string) int {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return 0
	}
	top := 0
	for _, ent := range entries {
		prefix, _, ok := strings.Cut(ent.Name(), "-")
		if ent.IsDir() || !ok || (len(prefix) != 3 && !longImageName.MatchString(ent.Name())) {
			continue
		}
		if n, err := strconv.Atoi(prefix); err == nil && n > top {
			top = n
		}
	}
	return top
}

func sanitizeFolder(title string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return "未命名"
	}
	t = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' {
			return '-'
		}
		return r
	}, t)
	t = safeFolder.ReplaceAllString(t, "")
	t = strings.Trim(textutil.Clip(strings.Join(strings.Fields(t), " "), 160, ""), " .")
	if t == "" {
		return "未命名"
	}
	return t
}

var knownExt = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
	".gif": true, ".bmp": true, ".avif": true, ".heic": true,
}

func pictureExt(path string) string {
	if i := strings.Index(path, "?"); i > 0 {
		path = path[:i]
	}
	ext := strings.ToLower(filepath.Ext(path))
	if knownExt[ext] {
		return ext
	}
	return ".jpg"
}

// redactURL drops the query string before a URL reaches the log: CDN links are
// signed (Instagram's oh=/oe=, niconico's image=...), and printing those is
// putting a live credential in a plain-text file.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// dropStaleScanCaches removes preview folders older than a day: scans that were
// abandoned mid-way never call the download step that would clean up after them.
func dropStaleScanCaches() int {
	root := config.ImageScanDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err == nil {
			n++
		}
	}
	return n
}

// imageWorkers 是图片下载的并发度。4 是实测出来的甜点（见 saveImages 的注释）：
// 单连接被节点卡在 ~1.1 MB/s，4 条合并 ~2.5 MB/s，8 条反而更慢。
const imageWorkers = 4

// saveImages 把勾选的图片按 `<序号>-<短哈希>.<ext>` 落进 folder，返回成功/失败
// 数与失败清单（**按勾选顺序**，与谁先下完无关）。
//
// 为什么并发：出境这条路上**单连接**被卡在 ~1.1 MB/s（11-02 实测），4 条合并
// ~2.5 MB/s —— 与视频分片并发是同一个道理。20 张图串行时，时间几乎全花在一次次
// 往返上。也不能更大：8 路实测反而比 4 路慢（节点被挤成排队）。
//
// fetch 由调用方注入：真实现要带站点 cookie 和 raw 回退，也正因为要连真 CDN，
// 这段循环本身才用假 fetcher 来测（本地 httptest 会被 SSRF 闸门挡掉，那是对的）。
func saveImages(items []string, folder string, start int,
	fetch func(raw, dest string) error,
	progress func(done int, bytes int64),
	stop func() bool,
) (saved, failed, skipped int, failures []string) {
	type result struct {
		raw     string
		err     error
		skipped bool
	}
	results := make([]result, len(items))
	var done int
	var bytes int64
	// 累加与通知在同一把锁内，避免并发回调使进度倒退。
	var progressMu sync.Mutex
	interrupted := errors.New("图片处理异常中断")
	forEachIndexed(len(items), imageWorkers, func(i int) {
		// 外层会恢复单张异常，未完成的条目不能按零值算成功。
		results[i] = result{raw: items[i], err: interrupted}
		// 取消是在**每一张开始之前**查的：图片没有子进程可杀，正在下的那张让
		// 它自己走完（最多几秒），后面的不再开始。
		if stop != nil && stop() {
			results[i] = result{raw: items[i], skipped: true}
			return
		}
		raw := strings.TrimSpace(items[i])
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			results[i] = result{raw: items[i], err: errors.New("不是 http(s) 地址")}
			return
		}
		name := fmt.Sprintf("%03d-%s%s", start+i+1, shortHash(u.String()), pictureExt(u.Path))
		dest := filepath.Join(folder, name)
		if err := fetch(u.String(), dest); err != nil {
			results[i] = result{raw: u.String(), err: err}
			return
		}
		results[i] = result{raw: u.String()}
		var n int64
		if st, err := os.Stat(dest); err == nil {
			n = st.Size()
		}
		progressMu.Lock()
		defer progressMu.Unlock()
		done++
		bytes += n
		if progress != nil {
			progress(done, bytes)
		}
	})
	failures = []string{}
	for _, r := range results {
		switch {
		case r.skipped:
			skipped++
		case r.err != nil:
			failed++
			// 带上原因：只有 URL 的话，403 和「地址已失效」看起来一模一样，
			// 而这两种情况的处置办法完全不同。
			failures = append(failures, r.raw+" —— "+r.err.Error())
		default:
			saved++
		}
	}
	return saved, failed, skipped, failures
}

// forEachIndexed 用固定数量的 worker 把 0..n-1 交给 fn，全部做完才返回。
// 单独抽出来是为了能测"每个下标恰好跑一次、并发不超过 workers" —— 下载逻辑
// 本身要连真 CDN，测不动。
func forEachIndexed(n, workers int, fn func(i int)) {
	if n <= 0 {
		return
	}
	if workers < 1 {
		workers = 1
	}
	if workers > n {
		workers = n
	}
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		// 两层兜底：单张图的回调炸了只丢这一张（worker 继续消费 next，
		// 否则无人接收 channel 会把入队那条路一起卡死）；worker 自身再外层兜一层。
		guard.Go("图片通道 worker", func() {
			defer wg.Done()
			for i := range next {
				guard.Wrap("图片通道任务", func() { fn(i) })()
			}
		})
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}
