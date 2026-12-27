package server

import (
	"errors"
	"log"
	"nagi/internal/textutil"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"nagi/internal/cdp"
	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/engine"
	"nagi/internal/envcheck"
	"nagi/internal/guard"
	"nagi/internal/model"
	"nagi/internal/proxy"
	"nagi/internal/webview"
	"nagi/internal/ytdlp"
)

// ---------- environment ----------

type envResp struct {
	Checks         []envcheck.Item     `json:"checks"`
	Settings       config.Settings     `json:"settings"`
	Root           string              `json:"root"`
	OutputDir      string              `json:"output_dir"`
	Cookies        map[string]any      `json:"cookies"`
	Presets        model.OrderedLabels `json:"presets"`
	Pipeline       []engine.Stage      `json:"pipeline"`
	Proxy          model.ProxyInfo     `json:"proxy"`
	Space          envcheck.Space      `json:"space"`
	Workers        int                 `json:"workers"`
	BrowserChannel map[string]any      `json:"browser_channel"`
	Queue          engine.Stats        `json:"queue"`
	Sites          []siteInfo          `json:"sites"`
	// 前端靠它判断「只跟窗口有关」的控件该不该露出来（见 webview.InWindow）。
	InWindow bool `json:"in_window"`
}

// siteInfo is the public shape of one login target, including whether the site
// can be recorded live so the UI can say so up front.
type siteInfo struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	LoginURL  string `json:"login_url"`
	Live      string `json:"live"`
	LiveLabel string `json:"live_label"`
}

func publicSites() []siteInfo {
	out := make([]siteInfo, 0, len(cookies.Sites))
	for _, s := range cookies.Sites {
		out = append(out, siteInfo{
			Key:       s.Key,
			Label:     s.Label,
			LoginURL:  s.LoginURL,
			Live:      s.Live,
			LiveLabel: cookies.LiveLabel(s.Live),
		})
	}
	return out
}

// collectEnv 并行跑环境自检、出口探测与空间统计。预热与 /api/env 共用这一份，
// 三路缓存各自并发安全（同一项并发只跑一次），不必维护两套 wg 与协程。
func collectEnv(settings config.Settings, force bool) (checks []envcheck.Item, px model.ProxyInfo, space envcheck.Space) {
	var wg sync.WaitGroup
	wg.Add(3)
	// 三条协程各自兜 panic：HTTP handler 的 recover 只护住它自己那条，
	// 子进程探测或磁盘统计在这里炸掉会让整个无控制台进程静默消失。
	guard.Go("环境自检", func() {
		defer wg.Done()
		checks = envcheck.All(settings, force)
	})
	guard.Go("出口探测", func() {
		defer wg.Done()
		px = proxy.Detect(settings, force)
		if px.Checked {
			px.EgressIPs = proxy.EgressSnapshot(px.Proxy)
		}
	})
	guard.Go("空间统计", func() {
		defer wg.Done()
		space = envcheck.SpaceSnapshot(settings, force)
	})
	wg.Wait()
	return
}

func (s *Server) handleEnv(w http.ResponseWriter, r *http.Request) {
	force := false
	if v := r.URL.Query().Get("force"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			force = b
		} else {
			force = true
		}
	}
	// force=1 会踢掉缓存重跑一轮子进程探测，属于"能被轰"的 GET（跨站 <img> 就
	// 能打，连预检都不用）。UI 的 api() 本来每个请求都带 X-nagi，加这道闸对
	// 正常使用零成本，对轰平成本地 DoS。
	if force && r.Header.Get("X-nagi") == "" {
		writeErr(w, http.StatusForbidden, "force 自检需要 X-nagi 头")
		return
	}
	settings := s.Settings()
	if force {
		envcheck.ResetCache()
	} else {
		// 预热在跑就等它（force 是"我要最新值"，那就自己跑，不等）。
		// 没人在预热就直接过 —— 用 default 分支探一下 started 有没有关掉。
		select {
		case <-s.warmupStarted:
			select {
			case <-s.warmupDone:
			case <-time.After(5 * time.Second): // 兜底：预热卡住也不能把首屏拖死
			}
		default:
		}
	}

	outDir, err := config.OutputDir(settings)
	if err != nil {
		outDir = ""
	}
	ck := map[string]any{}
	for _, site := range cookies.Sites {
		ck[site.Key] = cookies.Stats(site.Key)
	}
	// 三件慢活并行跑：环境自检要起子进程取 ffmpeg / yt-dlp 的版本、代理探测要
	// 真的往外发一次请求、空间要统计磁盘 —— 串行的话总耗时是三者相加。
	checks, px, space := collectEnv(settings, force)
	resp := envResp{
		Checks:    checks,
		Settings:  settings,
		Root:      config.Root,
		OutputDir: outDir,
		Cookies:   ck,
		Presets:   ytdlp.Labels(),
		Pipeline:  s.eng.Pipeline(),
		Proxy:     px,
		Space:     space,
		Workers:   s.eng.ActiveWorkers(),
		Queue:     s.eng.Stats(),
		Sites:     publicSites(),
		BrowserChannel: map[string]any{
			"available": cdp.Available(),
			"note":      browserNote(),
		},
		InWindow: webview.InWindow(),
	}
	writeJSON(w, http.StatusOK, resp)
}

// browserNote 说清"会依次试哪个浏览器"。原来那句写死了"系统 Chrome / Edge"，
// 而候选早就从注册表认 Chromium / Brave / Vivaldi / Opera 和几个国产壳子了 ——
// 出问题时，"Chrome 起不来"和"QQBrowser 起不来"是完全不同的两件事。
func browserNote() string { return browserNoteFor(cdp.CandidateNames()) }

func browserNoteFor(names []string) string {
	if len(names) > 0 {
		return "浏览器通道可用（会依次试：" + strings.Join(names, "、") + "，无需扩展）"
	}
	return "没找到能用的 Chromium 系浏览器（Chrome / Edge / Chromium / 国产壳子都算），" +
		"下载失败时无法自动改用浏览器重试；只要登录态的话，设置页「导入 cookies.txt」这条能绕开它"
}

// ---------- settings ----------

type settingsResp struct {
	config.Settings
	Workers      int    `json:"workers"`
	MovedFiles   int    `json:"moved_files,omitempty"`
	MovedBytes   int64  `json:"moved_bytes,omitempty"`
	Rebased      int    `json:"rebased,omitempty"`
	RebaseFailed int    `json:"rebase_failed,omitempty"`
	MoveNote     string `json:"move_note,omitempty"`
}

// settingsIn 是保存设置时的一整份请求体：设置补丁 + "要不要把旧目录里的文件
// 一起搬过来"。move_files 单独放在补丁外面，因为它描述的是这次动作，不是设置值。
type settingsIn struct {
	config.Patch
	MoveFiles *bool `json:"move_files"`
}

// proxyChanged 判这份设置有没有动到**出口**（代理串、自动代理开关）。
// 只有动了才值得重探一次代理、忘掉 PO token 的救援结论 —— 那两件事都很贵，而且
// "忘掉"是有后果的：他换节点重跑攒出来的判定全没了。
// 以前每次 POST /api/settings 都无条件跑一遍，而设置页里的清理勾选框、cookies
// 导入框都在同一个容器里，change 一冒泡就当是一次设置保存（11-03 体检 F-1）。
func proxyChanged(cur, next config.Settings) bool {
	return next.Proxy != cur.Proxy || next.AutoProxy != cur.AutoProxy
}

// rollbackSettings 是搬运失败后的设置回退，走与保存同一把写锁。
// 只在「自己仍是最后写入者」时才回滚：A 保存后解锁去搬文件，B 在这期间
// 另存了一份，此时内存 / 盘上的值已不是 A 的 next —— 再按 A 的 cur 回滚
// 就会把 B 的写入一起抹掉。锁只包这段读-改-写，MoveTree 与调用顺序仍由
// handleSettings 决定（§7.14「先落设置再动盘」不变）。
func (s *Server) rollbackSettings(cur, next config.Settings) {
	s.settingsWriteMu.Lock()
	defer s.settingsWriteMu.Unlock()
	if !reflect.DeepEqual(s.Settings(), next) {
		log.Printf("搬运失败，但设置已被另一次保存更新，跳过回滚以免抹掉新值")
		return
	}
	if err := config.Save(cur); err != nil {
		log.Printf("搬运失败后设置没能自动恢复（%v）；请手动把保存目录改回 %q", err, cur.OutputDir)
	}
	s.setSettings(cur)
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var body settingsIn
	if !decodeBody(w, r, &body) {
		return
	}
	patch := body.Patch
	// 读-改-写必须整段串行：两个页签并发自动保存时各自读到同一份 cur 再依次
	// Save，内存与盘可能停在相反的两份上。专用写锁只盖这一段，MoveTree 留在
	// 锁外 —— §7.14「先落设置再动盘」的顺序边界不能变；搬运失败的回滚自己
	// 再取一次同一把锁（见 rollbackSettings）。早退分支由 defer 解锁，正常
	// 路径主动解。
	s.settingsWriteMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.settingsWriteMu.Unlock()
		}
	}()
	cur := s.Settings()
	next := patch.Apply(cur)

	if patch.OutputDir != nil && strings.TrimSpace(*patch.OutputDir) != "" {
		dir, err := config.OutputDir(next)
		if err != nil || !config.Writable(dir) {
			writeErr(w, http.StatusBadRequest, "目录不可写："+textutil.FirstNonEmpty(dir, *patch.OutputDir))
			return
		}
	}

	// 换产物目录：按用户在确认框里选的那一项办（搬 / 只改路径）。
	// 有任务在跑时一律不搬 —— 下载正在往旧目录写，边写边搬只会搬出半截文件。
	var moved config.MoveStats
	rebased, rebaseFailed := 0, 0
	moveNote := ""
	oldDir, newDir := config.OutputPath(cur), config.OutputPath(next)
	moving := body.MoveFiles != nil && *body.MoveFiles && !config.SamePath(oldDir, newDir)
	if moving && s.eng.Working() {
		writeErr(w, http.StatusConflict, "还有任务在跑：等它结束再改目录，或先在确认框里选「只改路径」")
		return
	}

	// 先落设置，再动盘。以前是「先搬 + 先 rebase，最后 Save」：万一最后写盘失败，
	// 文件已在新目录、出处记录已指新目录，而 settings.json 仍是旧目录 ⇒ 下次开机
	// 对账会把这几条记录当「成品没了」删掉。反过来若搬运失败，把设置回滚到 cur，
	// 两边就仍停在同一套旧路径上（§7.14 的顺序边界，11-05 修）。
	if err := config.Save(next); err != nil {
		writeErr(w, http.StatusInternalServerError, "设置保存失败："+err.Error())
		return
	}
	s.setSettings(next)
	s.settingsWriteMu.Unlock()
	locked = false

	if moving {
		st, err := config.MoveTree(oldDir, newDir)
		switch {
		case errors.Is(err, config.ErrNestedMove):
			// 没碰盘（MoveTree 在 ReadDir 之前就拒了）。目录照改，文件留在原地 ——
			// 拦死他不如告诉他为什么少搬了。
			moveNote = "新目录在旧目录里面，文件没法跟着搬（会搬进它自己）。已只改保存位置，旧文件留在原地。"
		case err != nil:
			s.rollbackSettings(cur, next)
			writeErr(w, http.StatusInternalServerError,
				"搬到一半没搬完（已搬 "+strconv.Itoa(st.Files)+" 个文件）："+err.Error()+
					"。设置已回滚到原目录，新旧两边都可能有东西，看清之后可以再保存一次接着搬")
			return
		default:
			moved = st
			// 真的搬动了东西才改记录。空转一次（新旧是同一个目录）不该把 14 条
			// 记录的 mtime 全刷一遍 —— 刷 mtime 会让"判没在用"的那套办法全失真。
			if moved.Files > 0 {
				n, failed, rerr := config.RebaseProvenance(oldDir, newDir)
				rebased, rebaseFailed = n, len(failed)
				if rerr != nil {
					log.Printf("换目录后改出处记录没改全：%v", rerr)
				}
			}
		}
	}
	workers := s.eng.SetConcurrency(next.Concurrent)
	envcheck.ResetCache()
	// 只有出口真的变了才重探代理、忘掉 PO 救援结论。以前每次保存无条件跑，而设置页
	// 里的清理勾选框与 cookies 导入的 change 会冒泡进整页的自动保存委托 —— 等于
	// 替他按了「重置出口判定」（11-03 体检 F-1）。
	if proxyChanged(cur, next) {
		proxy.ResetCache()
		// The egress may have just changed, which invalidates every verdict the
		// PO-token rescue pass ever reached.
		ytdlp.ResetRescueMemory()
	}
	writeJSON(w, http.StatusOK, settingsResp{Settings: next, Workers: workers,
		MovedFiles: moved.Files, MovedBytes: moved.Bytes,
		Rebased: rebased, RebaseFailed: rebaseFailed, MoveNote: moveNote})
}

// dirPreviewIn 是"换目录前先问一句"的输入：只给目标路径。
func (s *Server) handleDirPreview(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("path"))
	if target == "" {
		writeErr(w, http.StatusBadRequest, "没给路径")
		return
	}
	cur := s.Settings()
	oldDir := config.OutputPath(cur)
	next := cur
	next.OutputDir = target
	newDir := config.OutputPath(next)
	files, byteCount := config.DirUsage(oldDir)
	// outer：旧目录本来就在新目录里面（例如从 media\直播录制 改成 media，或改成盘根 D:\）。
	// 这种"上提一层"是合法搬迁，但结果他未必想得到 —— 搬到 D:\ 会把 图 / 纯视频 /
	// 直播录制 三个分类夹直接摊在盘根上。所以把最外面那几个夹子的名字带回去，
	// 让确认框把话说完（11-03 他截图里正是把保存目录改成 D:\）。
	outer := config.DirInside(newDir, oldDir)
	var topDirs []string
	if outer {
		if entries, err := os.ReadDir(oldDir); err == nil {
			for _, e := range entries {
				if e.IsDir() && len(topDirs) < 6 {
					topDirs = append(topDirs, e.Name())
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"old": oldDir, "new": newDir, "same": config.SamePath(oldDir, newDir),
		// nested：新目录在旧目录里面 —— 这时候不摆"搬不搬"的三选一（搬不成），
		// 前端直接改路径并说明文件为什么留在原地。
		"nested": config.DirInside(oldDir, newDir),
		"outer":  outer, "top_dirs": topDirs,
		"files": files, "bytes": byteCount, "busy": s.eng.Working(),
	})
}
