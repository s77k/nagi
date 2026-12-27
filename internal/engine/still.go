package engine

// 电台类直播常常整场**只有一条音轨**：站点播放器上那帧从头挂到尾的图，是它另外贴的
// 番組サムネイル，**不在流里**（10-30 实测：`lv351628819` 那场 44 分 01 秒的成品，
// ffprobe 只给出一条 aac，容器还是 mpegts）。用户口径：「哪怕只有一帧画面也要从头发
// 到尾」，所以画面由我们补成一条 1 fps 的静帧视频轨，音频原样 copy 不重编码。
//
// 判据只看成品自己（"读得出来但没有画面尺寸"），**不按站点猜** —— §12 #71 就是拿
// 站点天花板当判据翻出来的车。有画面的普通录制一条都不许碰：那等于把人家的 1080p
// 再编码一遍，还会把 §12 #57 那套尾部校验的基准搞乱。
//
// 成本是实测过的（本机 `bin\ffmpeg.exe`）：静帧铺 44 分 01 秒 = 15.3 s / +1.31 MB，
// 两小时约 42 s / +3.5 MB。

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/proxy"
	"nagi/internal/uamap"
)

// stillFrameMaxBytes 是封面取回的顶：番組サムネイル没有 8 MB 的，而这里读的是
// 别人给的地址，必须有顶。
const stillFrameMaxBytes = 8 << 20

// attachStillFrame 给"只有音轨"的成品补一条静帧画面。coverURL 是解析那一轮记下来的
// 节目封面；expectDur 是这条素材自己的时长（用来确认补完没把音频剪短）。
// 成功返回 true。界面上那句话由前端按出处记录里的 `still_frame` 自己拼 ——
// 文案只有一份，不在 Go 里写死一遍再去和界面对账。
func attachStillFrame(exe, product, coverURL string, expectDur float64, s config.Settings) bool {
	if exe == "" || product == "" || coverURL == "" {
		return false
	}
	// 自卫：已经有画面就一条都不碰。调用方是按"没有画面尺寸"才进来的，但以后再加
	// 调用点的人不该顺手把 1080p 重新编码一遍。
	if h, _ := probeStillFrame(exe, product); h > 0 {
		return false
	}
	img, cacheIt, ok := stillFrameSource(coverURL, s)
	if !ok {
		log.Printf("补画面：拿不到节目封面（%s），这条产物只有声音", hostOf(coverURL))
		return false
	}
	if cacheIt {
		defer os.Remove(img)
	}
	out := product + ".still.mp4"
	_ = os.Remove(out)
	if _, err := runFFmpeg(exe, 5*time.Minute,
		"-v", "error", "-y",
		"-loop", "1", "-framerate", "1", "-i", img,
		"-i", product,
		"-map", "0:v:0", "-map", "1:a?",
		"-c:v", "libx264", "-tune", "stillimage", "-preset", "veryfast",
		"-pix_fmt", "yuv420p", "-c:a", "copy",
		"-shortest", "-movflags", "+faststart", out); err != nil {
		_ = os.Remove(out)
		log.Printf("补画面：静帧合成失败（%s），保留原来的纯音频成品", hostOf(coverURL))
		return false
	}
	// 只认"补完真的有画面、时长也没被剪短"这一种结果就替换原件。没验过就换，
	// 等于拿一次失败的编码毁掉唯一那份成品。
	h, dur := probeStillFrame(exe, out)
	if h <= 0 {
		_ = os.Remove(out)
		log.Printf("补画面：产物里没有画面尺寸，不替换原件")
		return false
	}
	if expectDur > 0 && dur > 0 && dur < expectDur*0.98 {
		_ = os.Remove(out)
		log.Printf("补画面：时长从 %.0f 秒掉到 %.0f 秒，不替换原件", expectDur, dur)
		return false
	}
	kept, ok := replaceProductWithBackup(product, out)
	if !ok {
		if kept {
			log.Printf("补画面：双失败，原成品保留在 %s.still.bak（provenance 仍记 product 路径，人工找回以 .still.bak 为准）", product)
		}
		return false
	}
	return true
}

// replaceProductWithBackup 把通过校验的新成品 out 原子地换到 product 路径。
//
// 替换必须"先备份、再就位、失败回滚"。直接 Remove(product) 再 Rename 是
// 拿唯一成品赌一次系统调用：Rename 一失败，product 已经没了，再把 out 删掉
// 就两份全丢（11-17 审查抓到，日志却还写"产物是这份静帧版"，自相矛盾）。
//
// 返回 (backupKept, ok)：ok 表示新成品已就位；backupKept 表示失败回滚也失败、
// 原成品只能留在 .still.bak 里（调用方据此把它写进日志，便于人工找回）。
func replaceProductWithBackup(product, out string) (backupKept bool, ok bool) {
	backup := product + ".still.bak"
	_ = os.Remove(backup) // 清掉上次崩溃可能留下的同名文件，否则 Rename 会失败。
	if err := os.Rename(product, backup); err != nil {
		_ = os.Remove(out)
		log.Printf("补画面：备份原件失败（%v），保留纯音频那份", err)
		return false, false
	}
	if err := os.Rename(out, product); err != nil {
		// 静帧版没就位 —— 把原纯音频成品从备份改回来，让上层照旧按 product
		// 路径记 provenance；out 是没用的中间产物，删掉。
		if rbErr := os.Rename(backup, product); rbErr != nil {
			// 回滚也失败是极端情况：原成品仍在 backup，绝不能删它。宁可留一份
			// .still.bak 在盘上（上层可能记幽灵路径，但文件没丢、可人工找回），
			// 也不能为了"干净"把唯一成品抹掉。
			log.Printf("补画面：静帧版就位失败（%v），回滚也失败（%v）—— 原成品保留在 %s", err, rbErr, backup)
			return true, false
		}
		_ = os.Remove(out)
		log.Printf("补画面：静帧版就位失败（%v），已回滚保留纯音频成品", err)
		return false, false
	}
	// 静帧版已就位到 product，备份的纯音频那份不再需要。
	_ = os.Remove(backup)
	return false, true
}

// stillFrameSource 先找本机缩略图缓存（解析那张卡片时 `/api/thumb` 就已经取过一遍），
// 没有再自己去取。cacheIt 为真表示返回的是一个临时文件，用完要清。
func stillFrameSource(coverURL string, s config.Settings) (path string, cacheIt bool, ok bool) {
	if p := config.ThumbFileFor(coverURL); statSize(p) > 0 {
		return p, false, true
	}
	client, err := proxy.ClientFor(coverProxy(s, coverURL), 20*time.Second)
	if err != nil {
		return "", false, false
	}
	// 不跟跳转：这个地址来自 yt-dlp 的返回值，跟一次重定向等于允许它把本机指向
	// 任意内网地址。要跳转的封面就当作取不到（成品保留纯音频那份并说明）。
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequest(http.MethodGet, coverURL, nil)
	if err != nil {
		return "", false, false
	}
	// 完整浏览器 UA + 同源 Referer：裸 UA 会被部分 CDN 直接拦，缺 Referer
	// 会被判防盗链 403（与界面取封面用的是同一套姿势）。UA 取 uamap 的默认身份
	// —— 这一处不按站点分（封面来自各个 CDN），要的就是"一个像样的桌面浏览器"。
	req.Header.Set("User-Agent", uamap.Desktop(""))
	if u, perr := url.Parse(coverURL); perr == nil && u.Hostname() != "" {
		req.Header.Set("Referer", fmt.Sprintf("%s://%s/", u.Scheme, u.Hostname()))
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, false
	}
	tmp := filepath.Join(config.TmpDir(), "still-"+sha1Hex(coverURL)+".img")
	if err := os.MkdirAll(config.TmpDir(), 0o755); err != nil {
		return "", false, false
	}
	f, err := os.Create(tmp)
	if err != nil {
		return "", false, false
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, stillFrameMaxBytes+1))
	closeErr := f.Close()
	if err != nil || closeErr != nil || n == 0 || n > stillFrameMaxBytes {
		_ = os.Remove(tmp)
		return "", false, false
	}
	// 只认图片的头几个字节：把一坨 HTML 存进封面缓存，等于以后每次显示都在读垃圾。
	if !looksLikeImage(tmp) {
		_ = os.Remove(tmp)
		return "", false, false
	}
	// 顺手存进缩略图缓存，素材库那张卡片以后就不必再联网取同一张图。
	cache := config.ThumbFileFor(coverURL)
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err == nil && statSize(cache) <= 0 {
		if data, err := os.ReadFile(tmp); err == nil {
			_ = config.WriteFileAtomic(cache, data, 0o644)
		}
	}
	return tmp, true, true
}

// probeStillFrame 一次 ffmpeg 读出"有没有画面 + 多长"。这是纯音轨那条少见的路上
// 多出来的一次探测（有画面的普通成品一次都不多花，§14 数过"一次保存起 4 个 ffmpeg"
// 那笔账，这里不加新的常规开销）。
func probeStillFrame(exe, path string) (height int, dur float64) {
	out, _ := runFFmpeg(exe, 20*time.Second, "-i", path)
	if m := reFFDuration.FindStringSubmatch(out); m != nil {
		h, _ := strconv.Atoi(m[1])
		mi, _ := strconv.Atoi(m[2])
		sec, _ := strconv.ParseFloat(m[3], 64)
		dur = float64(h)*3600 + float64(mi)*60 + sec
	}
	// 尺寸一律用 `reFFFrame`（素材库标画质用的就是它）：自己另写一条"Video: … NxN"
	// 的正则会栽在 `yuv420p(tv, bt709), 320x240` 这种带逗号的段上 —— 第一版就是这么
	// 把补好的画面又判成"没有画面"的（测试当场抓住）。
	if m := reFFFrame.FindStringSubmatch(out); m != nil {
		w, _ := strconv.Atoi(m[1])
		v, _ := strconv.Atoi(m[2])
		height = shortSide(w, v)
	}
	return height, dur
}

// coverProxy 用这条封面地址该走的那条出口（境内 CDN 别硬塞进海外代理）。
func coverProxy(s config.Settings, coverURL string) string {
	if !s.AutoProxy {
		return s.Proxy
	}
	return proxy.ForTarget(s, coverURL).Proxy
}

// ensureCover 给成品配一张同名封面 jpg —— 用户 10-30 定的成品口径：素材夹里留
// 「视频 mp4 + 封面 jpg」，每一次直播（每一片）都自带一张。图源只走一份：
//  1. 解析那一轮取到、缓存进 data/thumbs 的封面（stillFrameSource 复用同一份，
//     不跟跳转、只认真图片头、8 MB 封顶）；
//  2. 同一任务改名之前子进程写下的旧封面 —— 换个主干留下，不重复下载。
//
// 两个都没有就跳过：宁可没有封面，也不伪造一张。返回是否落成了封面。
// 认"旧封面"按 coverKey 比主干：补主播名、.flv→.mp4 都改过名字，光比字符串会认不出自己那份。
func (e *Engine) ensureCover(id string, s config.Settings, dest string, oldPaths []string) bool {
	if dest == "" || isImageName(dest) {
		return false // 图类成品自己就是那张图，不再配封面
	}
	e.mu.Lock()
	coverURL := ""
	if t := e.tasks[id]; t != nil {
		coverURL = strings.TrimSpace(t.Meta.Thumbnail)
	}
	e.mu.Unlock()

	out := swapExt(dest, ".jpg")
	dir := filepath.Dir(dest)
	dKey, dPart := coverKey(dest)
	// 精确同名：子进程宣告过的输出名（produced / rawDest）剥掉 .part 再换个图片
	// 后缀，就是它顺手写下的那张封面。**这一条不能省**，光靠 coverKey 模糊比主干
	// 会漏：两套命名对标题里的非法字符处理不同 —— yt-dlp 把 `00:08` 写成 `00_08`
	// （换成下划线），naming 是 `illegal.ReplaceAllString(text,"")` 直接删成 `0008`。
	// 一个字符之差就认不出自己那份，实战里因此留下两张 md5 完全相同的封面（#144）。
	// 按宣告过的名字精确找，与退役的 dropThumbSidecars 同一条铁律：不猜、只认自己那份。
	exact := map[string]bool{}
	for _, p := range append([]string{dest}, oldPaths...) {
		if p == "" {
			continue
		}
		base := strings.TrimSuffix(p, ".part")
		for ext := range imageExt {
			exact[strings.ToLower(swapExt(base, ext))] = true
		}
	}
	var leftovers []string
	if entries, err := os.ReadDir(dir); err == nil {
		own := map[string]bool{out: true}
		for _, p := range append(append([]string{dest}, oldPaths...), out) {
			if p != "" {
				own[strings.ToLower(p)] = true
			}
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			full := filepath.Join(dir, name)
			if !isImageName(name) || own[strings.ToLower(full)] {
				continue
			}
			if !exact[strings.ToLower(full)] {
				k, part := coverKey(name)
				if part != dPart || k == "" || !strings.HasSuffix(dKey, k) {
					continue // 别的素材的封面、别的片号的，一律不动
				}
			}
			leftovers = append(leftovers, full)
		}
	}

	wrote := looksLikeImage(out) // 同名封面已经在盘上（子进程顺手写的那张）：认它，不再联网
	origin := "盘上已有"
	if !wrote && coverURL != "" {
		origin = "取不到"
		if src, cleanup, ok := stillFrameSource(coverURL, s); ok {
			if cleanup {
				defer os.Remove(src)
			}
			if data, err := os.ReadFile(src); err == nil && len(data) > 0 && len(data) <= 8<<20 {
				if err := config.WriteFileAtomic(out, data, 0o644); err == nil {
					wrote = true
					origin = "站点封面"
				}
			}
		}
	}
	if !wrote {
		for _, p := range leftovers {
			if !looksLikeImage(p) {
				continue
			}
			_ = os.Remove(out)
			if os.Rename(p, out) == nil {
				wrote = true
				origin = "旧图改名"
				break
			}
		}
	}
	// 顶上的那张留下，同一素材其余的旧封面清掉 —— 一张素材配一张封面，不是配三张。
	dropped := 0
	for _, p := range leftovers {
		if !strings.EqualFold(p, out) {
			if os.Remove(p) == nil {
				dropped++
			}
		}
	}
	done := wrote && statSize(out) > 0
	// 这一步以前一声不响：实战留下两张 md5 完全相同的封面，日志里一个字都没有，
	// 只能靠回收站取证（#144）。有封面要配、或认出了旧图，就留一行 —— 下次直接
	// 从日志分清是"图源取不到"还是"旧图没认出来"，不用再翻盘。
	if done || coverURL != "" || len(leftovers) > 0 {
		state := "没落成"
		if done {
			state = "已落成"
		}
		log.Printf("封面%s：%s（来源：%s）；认出同素材旧图 %d 张、清掉 %d 张",
			state, filepath.Base(out), origin, len(leftovers), dropped)
	}
	return done
}

// coverKey 把一个文件名收敛成可比较的主干：至多剥两层**认识的后缀**（`.part`、图片、
// 容器），再剥掉片号。只剥认识的这一层是关键 —— `节目-p1.backup.jpg` 的 `.backup`
// 不是任何已知后缀，主干就留在 `节目-p1.backup`，跟成品对不上，用户自己改过名的图
// 不许被顶掉（与 dropSidecars「后缀必须正好相等」同一条铁律）。
func coverKey(path string) (string, int) {
	name := strings.TrimSuffix(filepath.Base(path), ".part")
	for i := 0; i < 2; i++ {
		ext := strings.ToLower(filepath.Ext(name))
		if !mediaExt[ext] && !imageExt[ext] {
			break
		}
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	m := partTailRe.FindStringSubmatch(name)
	part := 0
	if m != nil {
		part, _ = strconv.Atoi(m[1])
	}
	return partTailRe.ReplaceAllString(name, ""), part
}

// imageExt 是成品口径里"图"的那几种后缀。
var imageExt = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true, ".bmp": true,
}

func isImageName(path string) bool {
	return imageExt[strings.ToLower(filepath.Ext(path))]
}

func looksLikeImage(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 12)
	n, _ := io.ReadFull(f, head)
	switch {
	case n >= 3 && head[0] == 0xFF && head[1] == 0xD8:
		return true // JPEG
	case n >= 8 && head[0] == 0x89 && string(head[1:4]) == "PNG":
		return true
	case n >= 6 && (string(head[:3]) == "GIF"):
		return true
	case n >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return true
	case n >= 2 && string(head[0:2]) == "BM":
		return true
	}
	return false
}

func statSize(path string) int64 {
	if st, err := os.Stat(path); err == nil {
		return st.Size()
	}
	return -1
}

func sha1Hex(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// hostOf 只把域名写进日志：封面地址常常带着签名串，整条贴进日志没有意义。
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.SplitN(raw, "?", 2)[0]
	}
	return u.Host
}
