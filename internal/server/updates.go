package server

// 环境与依赖的手动更新接口（用户 10-31 明确要的）。只有按钮按下去才会动：
// 不做自动自更新——那等于从远程拉代码来执行，与他"怕病毒"的口径冲突（§10）。
//
// 五件可升级/可下载安装的东西与各自的来源：
//   yt-dlp     官方只发 onefile exe。bin 里那个是 onedir，onefile 解包要写 %TEMP%，
//             而 D:\Work 是 Low 完整性目录直接解不动——所以启动器必须换，且子进程
//              统一走 ChildEnv 的 TMP 重定向（#14 的既有机制，10-31 实测 onefile
//              配重定向 --version 正常）。换完顺手把没人再用的 _internal 删掉。
//   ffmpeg     gyan 的 essentials zip（GitHub GyanD/codexffmpeg 镜像，gyan.dev 本机
//              只有 ~10 KB/s）。抽 ffmpeg.exe + ffprobe.exe 两个文件换。
//   gallery-dl 官方独立可执行文件托管在 Codeberg releases（GitHub 只有源码包），
//              单文件换 bin/gallery-dl.exe。
//   node       nodejs.org 官方 win-x64 zip，抽 node.exe 换单文件。
//   pot        bgutil-pot 的发布资产形态不固定，检查给版本；没有认得出的 Windows
//              资产就明说，让人去 release 页手动换，不硬猜。
//
// 组件缺失时这些接口也负责首次安装：默认落点是项目 bin/ 内的固定路径，仍然只在
// 用户点按钮后下载，不做后台自动更新。

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nagi/internal/config"
	"nagi/internal/envcheck"
	"nagi/internal/guard"
	"nagi/internal/proc"
	"nagi/internal/proxy"
)

type updateComp struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	Version string `json:"version,omitempty"`
	Latest  string `json:"latest,omitempty"`
	URL     string `json:"url,omitempty"`
	State   string `json:"state"` // idle / checking / applying / ok / failed
	Note    string `json:"note,omitempty"`
}

type updateHub struct {
	mu    sync.Mutex
	comps map[string]*updateComp
}

// updateNames 同时决定列表展示顺序、检查并发项与暂存目录清理范围。
var updateNames = []string{"yt-dlp", "ffmpeg", "gallery-dl", "node", "pot"}

var updates = &updateHub{comps: map[string]*updateComp{
	"yt-dlp":     {Name: "yt-dlp", Label: "yt-dlp", State: "idle"},
	"ffmpeg":     {Name: "ffmpeg", Label: "ffmpeg + ffprobe", State: "idle"},
	"gallery-dl": {Name: "gallery-dl", Label: "gallery-dl", State: "idle"},
	"node":       {Name: "node", Label: "node", State: "idle"},
	"pot":        {Name: "pot", Label: "bgutil-pot 组件", State: "idle"},
}}

func (h *updateHub) get(name string) *updateComp {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.comps[name] == nil {
		return nil
	}
	c := *h.comps[name] // 值拷贝：锁外只读快照，别拿指针翻内账
	return &c
}

// beginApply 把"没在升级中"的判定和置位合并成一次加锁：分开写就是 check-then-act，
// 两个并发 apply 会都通过，第二个的备份流程会把第一个的回滚路径覆盖掉。
func (h *updateHub) beginApply(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.comps[name]
	if c == nil || c.State == "applying" {
		return false
	}
	c.State = "applying"
	c.Note = ""
	return true
}

func (h *updateHub) set(name string, fn func(c *updateComp)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.comps[name]; c != nil {
		fn(c)
	}
}

func (h *updateHub) snapshot() []*updateComp {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*updateComp, 0, len(h.comps))
	for _, name := range updateNames {
		c := *h.comps[name]
		out = append(out, &c)
	}
	return out
}

// probeVersion 现查一个二进制的自报版本。缓存这类答案等于在升级按钮旁边撒谎。
// proc.Hide 那步不能省：主程序是无控制台的 windowsgui，漏一次就闪黑框
// （finish.go:216 同一条教训，10-31 用户报"时不时弹出提示符窗口"即此）。
// 20s 硬超时也不能省：探测目标可能是刚下载来的 exe（AV 锁、onefile 解包
// 卡住都会挂），没超时 = /api/updates 全局被拖死 + 组件永远停在 applying。
var probeVersion = func(exe string, args []string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.Command(exe, args...)
	proc.Hide(cmd)
	cmd.Dir = config.Root
	cmd.Env = config.ChildEnv()
	var buf bytes.Buffer
	cmd.Stdout = &buf
	err := proc.RunTree(ctx, cmd)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(buf.String())
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	// ffmpeg -version 首行是 "ffmpeg version 9.0.2-essentials_build …"
	if f := strings.Fields(line); len(f) > 2 && f[0] == "ffmpeg" {
		return f[2]
	}
	return line
}

// versionCache 缓存各组件的"自报版本"：首页每次加载都会拉一遍 /api/updates，
// 不加缓存就是每开一次页面起四个子进程。答案只在二进制被换掉时才会变——
// 升级动作自己会来清缓存。60 秒 TTL 兜底。
var (
	versionCacheMu   sync.Mutex
	versionCache     = map[string]string{}
	versionCacheAt   time.Time
	versionCacheGen  uint64
	versionCacheWait chan struct{}
)

func copyVersionMap(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func cachedVersions(s config.Settings) map[string]string {
	for {
		versionCacheMu.Lock()
		if versionCacheAt.After(time.Now().Add(-time.Minute)) {
			out := copyVersionMap(versionCache)
			versionCacheMu.Unlock()
			return out
		}
		if ch := versionCacheWait; ch != nil {
			versionCacheMu.Unlock()
			<-ch
			continue
		}
		gen := versionCacheGen
		done := make(chan struct{})
		versionCacheWait = done
		versionCacheMu.Unlock()

		out := map[string]string{}
		if exe, args := ytdlpProbe(s); exe != "" {
			if v := probeVersion(exe, args); v != "" {
				out["yt-dlp"] = v
			}
		}
		if v := probeVersion(config.FfmpegExe(s), []string{"-version"}); v != "" {
			out["ffmpeg"] = v
		}
		if exe := config.NodeExe(s); exe != "" {
			if v := probeVersion(exe, []string{"-v"}); v != "" {
				out["node"] = v
			}
		}
		if exe := config.GalleryDLExe(); exe != "" {
			if v := probeVersion(exe, []string{"--version"}); v != "" {
				out["gallery-dl"] = v
			}
		}
		if exe := config.PotExe(); exe != "" {
			if v := probeVersion(exe, []string{"--version"}); v != "" {
				out["pot"] = v
			}
		}

		// 无条件刷时间戳：组件都查不到时 out 为空，仍需在 60 秒内复用，
		// 避免被轮询叠成子进程排队；若期间被 invalidateVersionCache 作废则不覆盖。
		versionCacheMu.Lock()
		if versionCacheGen == gen {
			versionCache = out
			versionCacheAt = time.Now()
		}
		versionCacheWait = nil
		close(done)
		versionCacheMu.Unlock()
		return copyVersionMap(out)
	}
}

// invalidateVersionCache 在升级换文件成功后调用，下一次读取现查。
func invalidateVersionCache() {
	versionCacheMu.Lock()
	versionCacheGen++
	versionCache = map[string]string{}
	versionCacheAt = time.Time{}
	versionCacheMu.Unlock()
}

func (s *Server) handleUpdates(w http.ResponseWriter, r *http.Request) {
	// 这一发会起最多五个子进程（各 20 秒超时）去问版本，属于"能被轰"的 GET —— 跨站
	// 一个 <img> 就能打，连预检都不用。与 /api/env?force=1 同类（那边早就加了闸）。
	// UI 的 api() 每个请求都带 X-nagi，扩展只打 /api/ping，加这道闸对正常使用零成本。
	if r.Header.Get("X-nagi") == "" {
		writeErr(w, http.StatusForbidden, "缺少 X-nagi 头")
		return
	}
	versions := cachedVersions(s.Settings())
	comps := updates.snapshot()
	for _, c := range comps {
		if c.State != "idle" {
			continue // 检查/升级中的行保持原样，别把进行中的痕迹抹了
		}
		if v := versions[c.Name]; v != "" {
			c.Version = v
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"components": comps})
}

// egressHTTP 走设置里的出口拿外网（GitHub / nodejs.org）。15 秒读超时够 API 用；
// 下载另给大预算。统一复用 proxy.ClientFor 连接池与代理协议处理。
func (s *Server) egressHTTP(timeout time.Duration) *http.Client {
	sc := proxy.ForSettings(s.Settings())
	c, err := proxy.ClientFor(sc.Proxy, timeout)
	if err == nil {
		return c
	}
	log.Printf("更新出口代理初始化失败（%s），回退直连：%v", sc.Proxy, err)
	return &http.Client{Timeout: timeout}
}

// releaseTag 不走 GitHub/Codeberg API：匿名配额按出口 IP 计，共享出口基本天天
// 被打光。releases/latest 的 302/303 Location 本身就带 tag（releases/tag/<版本>），
// 零配额，两个站点都适用。
func releaseTag(c *http.Client, base, repo string) (string, error) {
	req, err := http.NewRequest("HEAD", strings.TrimRight(base, "/")+"/"+repo+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "nagi-local")
	cl := *c
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("没有拿到重定向（HTTP %d）", resp.StatusCode)
	}
	tag := path.Base(strings.TrimRight(loc, "/"))
	if tag == "" || tag == "latest" || tag == "." {
		return "", fmt.Errorf("重定向里没有版本号：%s", loc)
	}
	return tag, nil
}

// updateSource 描述“releases/latest 跳转拿 tag，资产地址由 tag 拼出来”的组件。
// gallery-dl 的独立可执行文件只发在 Codeberg（GitHub 只有源码包），所以 base 不写死。
type updateSource struct {
	name, base, repo, note string
	asset                  func(tag string) string
	latest                 func(tag string) string // tag → 展示/比较用版本号，nil 表示原样
}

var updateSources = []updateSource{
	{"yt-dlp", "https://github.com", "yt-dlp/yt-dlp", "",
		// 必须钉 tag，不能用 latest/download：校验清单要和下载件同版本。
		func(tag string) string {
			return "https://github.com/yt-dlp/yt-dlp/releases/download/" + tag + "/yt-dlp.exe"
		}, nil},
	{"ffmpeg", "https://github.com", "GyanD/codexffmpeg", "",
		func(tag string) string {
			return "https://github.com/GyanD/codexffmpeg/releases/download/" + tag + "/ffmpeg-" + tag + "-essentials_build.zip"
		}, nil},
	{"gallery-dl", "https://codeberg.org", "mikf/gallery-dl", "",
		func(tag string) string {
			return "https://codeberg.org/mikf/gallery-dl/releases/download/" + tag + "/gallery-dl.exe"
		}, func(tag string) string { return strings.TrimPrefix(tag, "v") }},
	{"pot", "https://github.com", "brainicism/bgutil-ytdlp-pot-provider",
		"这个项目没有固定的 Windows 资产名，升级请去项目的发布页手动替换 bgutil-pot.exe",
		func(string) string { return "" }, nil},
}

// resolveLatest 查一个组件的最新版本与下载地址。检查更新与「缺失时直接点下载」
// 共用这一条：两条路径不能各拼一套地址，否则校验清单与下载件会漂版本。
var resolveLatest = func(s *Server, name string) (latest, url, note string, err error) {
	if name == "node" {
		// node：dist 列表首位可能是 alpha/nightly，只取 LTS。
		c2 := s.egressHTTP(15 * time.Second)
		resp, err := c2.Get("https://nodejs.org/dist/index.json")
		if err != nil {
			return "", "", "", err
		}
		defer resp.Body.Close()
		var list []struct {
			Version string `json:"version"`
			LTS     any    `json:"lts"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&list); err != nil {
			return "", "", "", err
		}
		for _, e := range list {
			if _, isLTS := e.LTS.(string); !isLTS || strings.Contains(e.Version, "-") {
				continue
			}
			return e.Version, "https://nodejs.org/dist/" + e.Version + "/node-" + e.Version + "-win-x64.zip", "", nil
		}
		return "", "", "", errors.New("没找到可用的 LTS 版本")
	}
	for _, src := range updateSources {
		if src.name != name {
			continue
		}
		tag, err := releaseTag(s.egressHTTP(15*time.Second), src.base, src.repo)
		if err != nil {
			return "", "", "", err
		}
		ver := tag
		if src.latest != nil {
			ver = src.latest(tag)
		}
		return ver, src.asset(tag), src.note, nil
	}
	return "", "", "", fmt.Errorf("不认识的组件：%s", name)
}

// beginUpdateCheck 把「没在升级中」的判定与置 checking 合成一次加锁。
// 返回 false 时整轮检查必须跳过：无条件置 checking 会把正在 applying 的行
// 刷掉，beginApply 的 State=="applying" 闸随即失效，两个升级就能并发对同一
// 组 .bak / os.Rename 动手，回滚路径互相覆盖。末尾那次 set 的同类判断是
// 这条的第二道，但只有起始不覆写它才拦得住。
func beginUpdateCheck(name string) bool {
	ok := false
	updates.set(name, func(c *updateComp) {
		if c.State == "applying" {
			return
		}
		c.State = "checking"
		ok = true
	})
	return ok
}

// settleUpdateCheck 兜住检查协程的所有出口：正常路径末尾那次 set 已经把
// State 落成 idle / failed；若中途 panic（guard.Go 会吞掉它保住进程）或早退，
// State 还停在 "checking"，这里补成 failed —— 否则 /api/updates 会一直显示
// 「检查中」，单飞标志虽已复位，界面却永远等不到结果。applying 是升级流程
// 置的，检查这条链一律不许覆盖它。
func settleUpdateCheck(name string) {
	if r := recover(); r != nil {
		log.Printf("检查 %s 更新版本 panic：%v", name, r)
	}
	updates.set(name, func(c *updateComp) {
		if c.State == "checking" {
			c.State, c.Note = "failed", "检查流程异常中断，请重试"
		}
	})
}

func (s *Server) checkUpdates() {
	var wg sync.WaitGroup
	wg.Add(len(updateNames))
	for _, name := range updateNames {
		name := name
		guard.Go(name+" 检查", func() {
			defer wg.Done()
			defer settleUpdateCheck(name)
			if !beginUpdateCheck(name) {
				return
			}
			latest, url, note, err := resolveLatest(s, name)
			updates.set(name, func(u *updateComp) {
				if u.State == "applying" {
					return // 正在换文件，别翻回 idle
				}
				u.Latest, u.URL = latest, url
				if err != nil {
					u.Note, u.State = "查最新版失败："+err.Error(), "failed"
					return
				}
				u.Note, u.State = note, "idle"
			})
		})
	}
	wg.Wait()
}

var updatesChecking int32

func (s *Server) handleUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	// 单飞：连点只跑一轮，别让四组 goroutine 和共享状态互相踩。
	if atomic.CompareAndSwapInt32(&updatesChecking, 0, 1) {
		guard.Go("updates 单飞", func() {
			defer atomic.StoreInt32(&updatesChecking, 0)
			s.checkUpdates()
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleUpdatesApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	c := updates.get(body.Name)
	if c == nil {
		writeErr(w, http.StatusBadRequest, "不认识的组件："+body.Name)
		return
	}
	if c.State == "applying" {
		writeErr(w, http.StatusConflict, "这一项正在升级中")
		return
	}
	// Windows 下在用 exe 被占用会让 os.Rename 失败；与其等下载校验十几分钟
	// 才在换文件那一步失败，不如在入口就挡掉。
	if s.eng != nil && s.eng.Working() {
		writeErr(w, http.StatusConflict, "还有任务在下载或录制，先停掉再升级")
		return
	}
	if c.URL == "" {
		if body.Name == "pot" {
			writeErr(w, http.StatusBadRequest, "pot 没有认得出的 Windows 升级包，去项目的发布页手动替换 bgutil-pot.exe")
			return
		}
		// 缺失组件不必先点「检查更新」：现查一次同版本的下载地址，再进入下载。
		latest, url, note, err := resolveLatest(s, body.Name)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "拿不到最新版下载地址："+err.Error())
			return
		}
		if url == "" {
			writeErr(w, http.StatusBadRequest, "这个组件没有可自动下载的包，请按说明手动更新")
			return
		}
		updates.set(body.Name, func(u *updateComp) {
			if u.State != "applying" {
				u.Latest, u.URL, u.Note, u.State = latest, url, note, "idle"
			}
		})
	}
	if !updates.beginApply(body.Name) {
		writeErr(w, http.StatusConflict, "这一项正在升级中")
		return
	}
	go func() {
		defer func() {
			// goroutine 不在 HTTP recover 的保护范围内：一次 panic 就让组件
			// 永远停在 applying，所有重试都被拒到进程重启为止。
			if r := recover(); r != nil {
				fail := func() {
					updates.set(body.Name, func(c *updateComp) { c.State, c.Note = "failed", "升级流程内部错误，请重试" })
				}
				fail()
				log.Printf("升级 %s panic：%v", body.Name, r)
			}
		}()
		s.applyUpdate(body.Name)
	}()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// applyUpdate 下载 → 校验 → 备份 → 换 → 复验。任何一步失败都把备份换回去，
// 绝不停在半途。写 data\tmp，产物升级完即删。
//
// 「校验」这一环以前只验"下载来的文件能不能跑出 --version"——那等于先执行再检查，
// 一个被换过的包早就在本机跑起来了。现在下载完先比 SHA-256（yt-dlp 的 SHA2-256SUMS、
// nodejs.org 的 SHASUMS256.txt），不匹配直接中止；拿不到清单的来源（ffmpeg 那个镜像）
// 照实记成"未做完整性校验"，不冒充已校验。
func (s *Server) applyUpdate(name string) {
	st := s.Settings()
	fail := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		updates.set(name, func(c *updateComp) { c.State, c.Note = "failed", msg })
		log.Printf("升级 %s 失败：%s", name, msg)
	}

	stage := stageDir(name)
	// 上次被硬杀留下的暂存目录顺手清掉（正在升级的组件一个都不碰）。
	sweepStaleStages()
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		fail("建不了暂存目录：%v", err)
		return
	}
	defer os.RemoveAll(stage)

	comp := updates.get(name)
	dl := filepath.Join(stage, filepath.Base(comp.URL))
	if err := s.download(comp.URL, dl, 15*time.Minute); err != nil {
		fail("下载失败：%v", err)
		return
	}

	// 完整性校验必须排在**运行下载来的二进制之前**：下面 probeVersion 会真的执行
	// 它，被替换过的包不该有机会在本机跑起来。不匹配就中止，在用的旧文件原封不动。
	checked, verr := s.verifyDownload(name, comp.URL, dl)
	if verr != nil {
		// 「没法校验」与「校验不通过」必须分开说：前者是清单取不到，不是文件有问题，
		// 说成"没通过校验"会让人以为下到了坏包。
		var unv *unverifiableError
		if errors.As(verr, &unv) {
			fail("没法校验下载的文件：%v。已中止，在用的旧文件没动——清单取不到时先看代理，或过一会儿再试", verr)
		} else {
			fail("下载的文件没通过完整性校验：%v。已中止，在用的旧文件没动", verr)
		}
		return
	}
	verifyNote := "已校验 SHA-256"
	if !checked {
		verifyNote = "未做完整性校验（这个来源没有可用的校验清单）"
		log.Printf("升级 %s：%s", name, verifyNote)
	}

	var targets []string // (新文件 → 在用位置)
	var verifyArgs []string
	switch name {
	case "yt-dlp":
		targets = []string{dl}
		verifyArgs = []string{"--version"}
	case "gallery-dl":
		targets = []string{dl}
		verifyArgs = []string{"--version"}
	case "node":
		if err := extractZip(dl, stage, "node.exe"); err != nil {
			fail("解包失败：%v", err)
			return
		}
		targets = []string{filepath.Join(stage, "node.exe")}
		verifyArgs = []string{"-v"}
	case "ffmpeg":
		if err := extractZip(dl, stage, "ffmpeg.exe", "ffprobe.exe"); err != nil {
			fail("解包失败：%v", err)
			return
		}
		targets = []string{filepath.Join(stage, "ffmpeg.exe"), filepath.Join(stage, "ffprobe.exe")}
		verifyArgs = []string{"-version"}
	case "pot":
		targets = []string{dl}
		verifyArgs = []string{"--version"}
	}
	// 换之前先验新货能跑（TMP 走 ChildEnv 的重定向，onefile 才解得开）。
	for _, t := range targets {
		if probeVersion(t, verifyArgs) == "" {
			fail("下载来的文件跑不起来（--version 无输出），没动旧的")
			return
		}
	}

	if name == "yt-dlp" {
		if _, ok := ytdlpUpgradeTarget(st); !ok {
			fail("ytdlp_cmd 指向的是解释器或命令前缀，无法确定要替换哪个文件；没动旧的，请手动升级 yt-dlp")
			return
		}
	}
	live, install, why := planUpdateTargets(name, st)
	if why != "" {
		fail("%s", why)
		return
	}
	if install {
		for _, l := range live {
			if err := os.MkdirAll(filepath.Dir(l), 0o755); err != nil {
				fail("建不了保存目录：%v", err)
				return
			}
		}
	}

	// 备份旧的（首次安装没有旧文件），新货顶上；换完复验，失败整体回滚。
	baks, err := placeFiles(live, targets)
	if err != nil {
		fail("%v", err)
		return
	}
	ver := probeVersion(live[0], verifyArgs)
	if ver == "" {
		restoreFiles(live, baks)
		fail("换上之后跑不起来，已回滚")
		return
	}
	for _, bak := range baks {
		if bak != "" {
			_ = os.Remove(bak)
		}
	}
	// yt-dlp 换成 onefile 后 _internal 再没人读，删掉省 40 MB。
	if name == "yt-dlp" {
		_ = os.RemoveAll(filepath.Join(filepath.Dir(live[0]), "_internal"))
	}
	updates.set(name, func(c *updateComp) { c.State, c.Version, c.Note = "ok", ver, verifyNote })
	invalidateVersionCache() // 二进制换了，缓存的自报版本作废
	if install {
		log.Printf("安装 %s 完成：%s（%s）", name, ver, verifyNote)
	} else {
		log.Printf("升级 %s 完成：现在 %s（%s）", name, ver, verifyNote)
	}
}

// placeFiles 把 targets 逐个复制到 live：已存在的旧文件先改名为 .bak，首次安装直接新建。
// 任一步失败都会把已改动的现场恢复回去（有备份换回、新建的删掉），不会留下半套文件。
func placeFiles(live, targets []string) ([]string, error) {
	baks := make([]string, len(live))
	for i, l := range live {
		if _, err := os.Stat(l); err == nil {
			bak := l + ".bak"
			_ = os.Remove(bak)
			if err := os.Rename(l, bak); err != nil {
				restoreFiles(live[:i], baks[:i])
				return nil, fmt.Errorf("旧文件换不动（多半正被占用，先停掉相关任务）：%v", err)
			}
			baks[i] = bak
		}
		if err := copyFile(targets[i], l); err != nil {
			restoreFiles(live[:i+1], baks[:i+1])
			return nil, fmt.Errorf("新文件落位失败：%v", err)
		}
	}
	return baks, nil
}

// restoreFiles 把前 len(live) 个位置恢复：有 .bak 就换回去，没有就删掉新拷入的文件。
func restoreFiles(live, baks []string) {
	for j := 0; j < len(live); j++ {
		if baks[j] != "" {
			_ = os.Rename(baks[j], live[j])
		} else {
			_ = os.Remove(live[j])
		}
	}
}

// ytdlpProbe 拼出 yt-dlp 版本探测的命令：整组前缀后接 --version，与
// envcheck.checkYtdlp 同一口径。ytdlp_cmd 是「命令前缀」（可能多段，如
// python -m yt_dlp），只取首段会量成解释器的版本。
func ytdlpProbe(s config.Settings) (exe string, args []string) {
	cmd := config.YtdlpCmd(s)
	if len(cmd) == 0 || strings.TrimSpace(cmd[0]) == "" {
		return "", nil
	}
	return cmd[0], append(append([]string{}, cmd[1:]...), "--version")
}

// ytdlpUpgradeTarget 判自定义 ytdlp_cmd 是否指向一个可以直接替换的 yt-dlp
// 可执行文件。首段是解释器（python / node / shell…）时，替换它等于把解释器
// 换成 yt-dlp.exe —— 这种多段前缀只能拒绝自动升级，让人手动处理。
func ytdlpUpgradeTarget(s config.Settings) (string, bool) {
	cmd := config.YtdlpCmd(s)
	if len(cmd) == 0 || strings.TrimSpace(cmd[0]) == "" {
		return "", false
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(cmd[0]), filepath.Ext(cmd[0])))
	switch base {
	case "python", "python3", "py", "node", "deno", "bun", "cmd", "powershell", "pwsh", "sh", "bash":
		return "", false
	}
	return cmd[0], true
}

// liveTargets 返回当前实际在用的可执行文件位置，升级只换这些路径。
// yt-dlp 必须读 settings.ytdlp_cmd，否则自定义命令时替换了没人用的包，
// 页面自报版本却始终不变；首段是解释器的命令前缀不返回目标（见 ytdlpUpgradeTarget）。
func liveTargets(name string, st config.Settings) []string {
	switch name {
	case "yt-dlp":
		if exe, ok := ytdlpUpgradeTarget(st); ok {
			return []string{exe}
		}
	case "node":
		if exe := config.NodeExe(st); exe != "" {
			return []string{exe}
		}
	case "ffmpeg":
		exe := config.FfmpegExe(st)
		return []string{exe, filepath.Join(filepath.Dir(exe), "ffprobe.exe")}
	case "gallery-dl":
		if exe := config.GalleryDLExe(); exe != "" {
			return []string{exe}
		}
	case "pot":
		if exe := config.PotExe(); exe != "" {
			return []string{exe}
		}
	}
	return nil
}

// ytdlpCustomCmd 判 yt-dlp 是否由设置里的「启动命令」自定义（非空数组）。
func ytdlpCustomCmd(st config.Settings) bool {
	for _, x := range st.YtdlpCmd {
		if strings.TrimSpace(x) != "" {
			return true
		}
	}
	return false
}

// insideRoot 判绝对路径是否落在项目目录内（含项目目录本身）。
func insideRoot(root, abs string) bool {
	rel, err := filepath.Rel(root, abs)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// installTargets 是新装时的落点：全部位于项目目录内，不碰系统 PATH 上的程序。
func installTargets(name string, st config.Settings) []string {
	bin := filepath.Join(config.Root, "bin")
	root, _ := filepath.Abs(config.Root)
	switch name {
	case "yt-dlp":
		// 手填的项目内单文件路径就是安装落点：拷过去后 ytdlp_cmd 立刻生效，
		// 不会下完又落到别处导致设置指向的文件依旧缺失。
		if cmd := config.YtdlpCmd(st); len(cmd) == 1 && filepath.IsAbs(cmd[0]) && insideRoot(root, cmd[0]) {
			return []string{cmd[0]}
		}
		return []string{filepath.Join(bin, "yt-dlp", "yt-dlp.exe")}
	case "ffmpeg":
		// 已有 ffmpeg.exe 但缺 ffprobe.exe 时补在同一个目录，--ffmpeg-location 才能一起找到。
		if exe := config.FfmpegExe(st); exe != "" && exe != "ffmpeg" {
			return []string{exe, filepath.Join(filepath.Dir(exe), "ffprobe.exe")}
		}
		return []string{filepath.Join(bin, "ffmpeg.exe"), filepath.Join(bin, "ffprobe.exe")}
	case "gallery-dl":
		return []string{filepath.Join(bin, "gallery-dl.exe")}
	case "node":
		return []string{filepath.Join(bin, "node.exe")}
	}
	return nil
}

// planUpdateTargets 决定这次是替换现有文件还是新装到项目 bin/：
//   - 在用路径全部存在且位于项目目录内 → 替换（保持原有“不替换系统 PATH 程序”的边界）；
//   - 否则按默认落点新装；自定义 yt-dlp 命令找不到文件时明确拒绝，不擅自改投 bin/。
func planUpdateTargets(name string, st config.Settings) (live []string, install bool, why string) {
	root, _ := filepath.Abs(config.Root)
	existing := liveTargets(name, st)
	if len(existing) > 0 {
		out := make([]string, len(existing))
		allOK := true
		for i, l := range existing {
			abs, ok := resolveLivePath(l)
			if !ok {
				allOK = false
				break
			}
			if !insideRoot(root, abs) {
				return nil, false, "在用程序不在项目目录内，不自动替换：" + abs
			}
			out[i] = abs
		}
		if allOK {
			return out, false, ""
		}
	}
	if name == "yt-dlp" && ytdlpCustomCmd(st) {
		cmd := config.YtdlpCmd(st)
		targets := installTargets(name, st)
		if len(cmd) != 1 || len(targets) != 1 || filepath.Clean(cmd[0]) != filepath.Clean(targets[0]) {
			return nil, false, "自定义的 yt-dlp 启动命令找不到对应可执行文件，没动旧的；清空该设置或改成有效路径"
		}
	}
	if targets := installTargets(name, st); len(targets) > 0 {
		return targets, true, ""
	}
	return nil, false, "找不到在用的可执行文件，没动旧的"
}

// stageDir 是某个组件的升级暂存目录：data/tmp/updates/<组件>。
//
// 它在 data/tmp 里，而 cleanup 把整个 data/tmp 当一项报出来 —— 所以 `updates` 被
// 列进 protectedScratchNames，整目录清理不碰它（升级途中被删就白下一遍）。
func stageDir(name string) string {
	return filepath.Join(config.TmpDir(), "updates", name)
}

// sweepStaleStages 清掉**没在升级**的组件留下的暂存目录，返回删了几个、回收多少字节。
// 正常路径靠 applyUpdate 的 defer 收尾，只有进程被硬杀才会剩下；不清的话
// data/tmp/updates 会一直压着几十 MB，而清理扫描器按约定不碰这个目录。
//
// 正在升级的那几个一个都不碰 —— 两个组件可以同时升级。
func sweepStaleStages() (removed int, freed int64) {
	for _, name := range updateNames {
		if c := updates.get(name); c != nil && c.State == "applying" {
			continue
		}
		dir := stageDir(name)
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		size := envcheck.DirBytes(dir)
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("清升级暂存目录 %s 失败：%v", dir, err)
			continue
		}
		removed++
		freed += size
	}
	return removed, freed
}

// checksumURL 返回该组件校验和清单的地址；空串表示这个来源没有可用的清单。
func checksumURL(name, assetURL string) string {
	var file string
	switch name {
	case "yt-dlp":
		file = "SHA2-256SUMS"
	case "node":
		file = "SHASUMS256.txt"
	default:
		return "" // ffmpeg 那个镜像与 pot 没有稳定的清单
	}
	// 清单与下载件**同目录**：两个地址必须指向同一个版本，否则下完 exe 再拉清单
	// 之间发了新版，清单里那行就是新版的哈希 —— 假阳性。
	if i := strings.LastIndex(assetURL, "/"); i > 0 {
		return assetURL[:i] + "/" + file
	}
	return ""
}

var sha256Line = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// lookupSHA 从清单里按文件名取 SHA-256。清单有两种常见写法：`<hex>  name` 与
// `<hex> *name`（二进制标记），都只比基名。首字段必须是 64 位十六进制，否则
// 损坏的清单行会被当成校验结果，把「没法校验」误报成「完整性校验不通过」。
func lookupSHA(list, name string) string {
	for _, line := range strings.Split(list, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || !sha256Line.MatchString(fields[0]) {
			continue
		}
		f := strings.TrimPrefix(fields[len(fields)-1], "*")
		if f == name || filepath.Base(f) == name {
			return strings.ToLower(fields[0])
		}
	}
	return ""
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// unverifiableError 标记"没法校验"（清单取不到、清单里没有这一项、算哈希失败）。它
// 与"算出来不匹配"是两回事：前者不是篡改证据，话术必须分开，否则用户会以为下到了
// 坏包。包一层是为了 errors.As 能认出来，人话只留外层那条。
type unverifiableError struct{ err error }

func (u *unverifiableError) Error() string { return u.err.Error() }
func (u *unverifiableError) Unwrap() error { return u.err }

func unverifiable(format string, a ...any) error {
	return &unverifiableError{err: fmt.Errorf(format, a...)}
}

// verifyDownload 比对下载文件的 SHA-256。第一个返回值是"有没有校验源"：没有源
// （或清单取不到、清单里没有这一项）时返回 false —— 调用方不能把它当成"校验通过"，
// 必须照实记成未校验。返回错误只在**确实算出了不匹配**或读取失败时出现，一律中止。
func (s *Server) verifyDownload(name, assetURL, file string) (bool, error) {
	src := checksumURL(name, assetURL)
	if src == "" {
		return false, nil
	}
	c := s.egressHTTP(30 * time.Second)
	resp, err := c.Get(src)
	if err != nil {
		return false, unverifiable("取校验清单失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, unverifiable("取校验清单失败：HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return false, unverifiable("读校验清单失败：%v", err)
	}
	base := filepath.Base(assetURL)
	want := lookupSHA(string(raw), base)
	if want == "" {
		return false, unverifiable("校验清单里没有 %s 这一项", base)
	}
	got, err := fileSHA256(file)
	if err != nil {
		return false, unverifiable("算下载文件的 SHA-256 失败：%v", err)
	}
	if !strings.EqualFold(got, want) {
		return true, fmt.Errorf("SHA-256 不匹配（清单 %s，实得 %s）", want, got)
	}
	return true, nil
}

// resolveLivePath 把"在用的可执行文件"解成绝对路径并确认它真的在那儿。
// 裸名（FfmpegExe 的兜底 "ffmpeg"）走 LookPath；解析不到就返回 false ——
// 调用方宁可拒绝更新，也不要往当前工作目录里丢文件。
func resolveLivePath(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", false
	}
	abs := p
	if !filepath.IsAbs(abs) {
		found, err := exec.LookPath(p)
		if err != nil {
			return "", false
		}
		abs = found
	}
	if st, err := os.Stat(abs); err != nil || st.IsDir() {
		return "", false
	}
	return abs, true
}

func (s *Server) download(src, dst string, budget time.Duration) error {
	c := s.egressHTTP(budget)
	resp, err := c.Get(src)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, io.LimitReader(resp.Body, 2<<30))
	return err
}

// extractZip 从 zip 里按文件名抽指定成员到 dir（zip 内可能在子目录，只比基名）。
func extractZip(zp, dir string, names ...string) error {
	zr, err := zip.OpenReader(zp)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, want := range names {
		found := false
		for _, f := range zr.File {
			if filepath.Base(f.Name) != want || f.FileInfo().IsDir() {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			out, err := os.Create(filepath.Join(dir, want))
			if err != nil {
				rc.Close()
				return err
			}
			_, err = io.Copy(out, io.LimitReader(rc, 1<<30))
			out.Close()
			rc.Close()
			if err != nil {
				return err
			}
			found = true
			break
		}
		if !found {
			return fmt.Errorf("包里没有 %s", want)
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}
