package server

import (
	"encoding/json"
	"io"
	"log"
	"nagi/internal/textutil"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nagi/internal/cdp"
	"nagi/internal/cleanup"
	"nagi/internal/config"
	"nagi/internal/engine"
	"nagi/internal/guard"
	"nagi/internal/webview"
)

// uiPrefKeys 是 /api/ui-prefs 的键白名单 + 值校验。前端 web/app.js 的
// pref()/setPref() 实际只用两个键：theme（只认 "dark"/"light"，见 :223）与
// rail（严格 === true，见 :224）。未知键、值类型或取值不符一律**静默丢弃**、
// 不回错 —— 历史脏键不该让一次正常的偏好保存失败，前端也不会有感觉。
// ⚠ 退出偏好 close_action 不在这里：它另有权威（window-state.json）。
var uiPrefKeys = map[string]func(any) (any, bool){
	"theme": func(v any) (any, bool) {
		s, ok := v.(string)
		if !ok || (s != "dark" && s != "light") {
			return nil, false
		}
		return s, true
	},
	"rail": func(v any) (any, bool) {
		b, ok := v.(bool)
		if !ok {
			return nil, false
		}
		return b, true
	},
}

const (
	uiPrefsMaxBody = 1 << 12 // 4 KB：沿用原先 LimitReader 的口径，改成显式常量
	uiPrefsMaxKeys = 32      // 键数上限：在值校验前挡住「灌一大堆未知键」
)

// validCloseAction 是退出偏好的全量合法值，/api/close-action 与
// /api/window 的 action=remember 共用一份。后者以前收下未知 value 仍回 200，
// 而同一串值走 /api/close-action 是 400 —— 同一个值两条路两种判定。
func validCloseAction(v string) bool {
	switch v {
	case "ask", "", "tray", "quit":
		return true
	}
	return false
}

// handleWindow 是页面顶栏与退出确认框的窗口动作出口，只收 min / max /
// tray / remember / theme / title-reserve 六种。拖拽由 Go 侧窗口过程的
// WM_NCHITTEST 接管，点 × 的收尾走 /api/quit —— 这两件都不经过这里，
// 别再按旧说法找 drag / close。title-reserve 是页面量出的顶栏右侧交互区
// 宽度（可点的状态胶囊 + 窗口键），Go 侧据此把这块让给点击、其余顶栏仍可拖。
// 窗口只在 Windows 有实体（webview 包），别的平台这几个函数是空的。
func (s *Server) handleWindow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"`
		Value  string `json:"value"`
		Dark   bool   `json:"dark"`
		Width  int    `json:"width"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
	switch body.Action {
	case "min":
		webview.Minimize()
	case "max":
		webview.ToggleMaximize()
	case "tray":
		webview.EnterTray()
	case "remember":
		if !validCloseAction(body.Value) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "只接受 ask / tray / quit"})
			return
		}
		webview.RememberClose(body.Value)
	case "theme":
		webview.SyncTheme(body.Dark) // 不是空实现：把窗口底色设成 windowBg(dark)，拖边露出的那圈才跟主题走，删了会露白边
	case "title-reserve":
		webview.SetTitleReserve(body.Width) // 夹取在 webview 里做：负值归零、超大值封顶
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "未知动作"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleUIPrefs 界面偏好的读写，落在 data/ui-prefs.json。
//
// 为什么要有这一条：偏好原本只存在浏览器的 localStorage 里 —— 那是**浏览器
// 自己的私有存储**，清一次浏览数据就没了，换一台机器也带不走，而且出了
// WebView2 之外没人看得见（想备份、想迁移、想看看自己选了什么，都无从下手）。
// 现在改成：localStorage 只当首屏缓存（防深色闪一下白），文件是权威。
//
// ⚠ 退出偏好（close_action）**不进这里**：它另有权威（window-state.json），
// 塞进来就变成三份真相了。
func (s *Server) handleUIPrefs(w http.ResponseWriter, r *http.Request) {
	path := filepath.Join(config.DataDir(), "ui-prefs.json")
	switch r.Method {
	case http.MethodGet:
		raw, err := os.ReadFile(path)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"prefs": map[string]any{}})
			return
		}
		var p map[string]any
		if json.Unmarshal(raw, &p) != nil || p == nil {
			p = map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"prefs": p})
	case http.MethodPost:
		// 先整段读进来再解：Decoder 从 LimitReader 读时若被 4 KB 截断，Decode
		// 的错误原先被丢掉，部分解析出的 prefs 仍会原子覆盖整份文件（主题一声
		// 不响回默认）。现在长度 / 解码 / 键数任一不合规都直接拒绝，绝不写盘。
		// 不用 MaxBytesReader：§13 口径里这条走 LimitReader。
		raw, err := io.ReadAll(io.LimitReader(r.Body, uiPrefsMaxBody+1))
		if err != nil || len(raw) > uiPrefsMaxBody {
			writeErr(w, http.StatusRequestEntityTooLarge, "偏好超过 4 KB 上限")
			return
		}
		var body struct {
			Prefs map[string]any `json:"prefs"`
		}
		// 空 body 保持旧语义（写空 map）：以前 Decode 失败被忽略，落盘就是 {}。
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON")
				return
			}
		}
		if body.Prefs == nil {
			body.Prefs = map[string]any{}
		}
		if len(body.Prefs) > uiPrefsMaxKeys {
			writeErr(w, http.StatusRequestEntityTooLarge, "偏好键数超过上限")
			return
		}
		clean := make(map[string]any, len(uiPrefKeys))
		for k, v := range body.Prefs {
			if check, ok := uiPrefKeys[k]; ok {
				if kept, ok := check(v); ok {
					clean[k] = kept
				}
			}
		}
		out, err := json.MarshalIndent(clean, "", "  ")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "偏好无法序列化")
			return
		}
		// 原子写：这个文件整块覆盖，写一半时崩了下次读回来就是 `{}`，
		// 主题/密度那些偏好会一声不响地回到默认。
		if err := config.WriteFileAtomic(path, out, 0o644); err != nil {
			writeErr(w, http.StatusInternalServerError, "偏好写不进盘："+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "只支持 GET / POST"})
	}
}

// handleCloseAction 退出偏好的读写：""（或 ask）=每次问 / tray / quit。
// 设置页那个滑动选择器走这里。
//
// ⚠ 这不是锦上添花，是补一个洞：点 × 时那个确认框里勾了「以后都这样」之后，
// 框就不再弹，而**框本身就是当时唯一的修改入口** —— 等于把自己锁死在偏好里，
// 想改只能去手编 window-state.json（11-01 他发现的）。有了这个接口，设置页
// 随时能把偏好改回来，包括退回「每次问」重新弹框。
func (s *Server) handleCloseAction(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// 前端在 __nagiAskClose 定义完成后才读这个接口，顺带通知窗口层
		// 「网页确认框已接管」；页面没就绪时仍走原生 askCloseDialog 兜底。
		webview.MarkClosePageReady()
		writeJSON(w, http.StatusOK, map[string]any{"action": webview.CloseAction()})
	case http.MethodPost:
		var body struct {
			Action string `json:"action"`
		}
		// 解码失败不能当"没填"放过去：那样一个空 body 或一段坏 JSON 会静默
		// 把偏好重置成「每次问」，还回 ok:true —— 人以为设好了，下次 × 又开始弹框。
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "请求体不是合法 JSON：{action: ask|tray|quit}")
			return
		}
		if !validCloseAction(body.Action) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "只接受 ask / tray / quit"})
			return
		}
		webview.RememberClose(body.Action)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "action": webview.CloseAction()})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "只支持 GET / POST"})
	}
}

// Warmup 后台预热：把首屏那几件慢活提前跑掉，结果填进各自的缓存。
//
// ⚠ 首屏的 /api/env 会**等**它（见 handleEnv 里的等待），不是并发各跑一遍：
// 实测过并发的情况 —— 预热与首屏同时跑这三件（起子进程、发网络请求、统计磁盘）
// 会互相抢资源，总耗时反而从 2.5s 涨到 6.6s。等一等才是快的。
//
// 为什么需要它：/api/env 冷启动实测要 **2.5 秒**（起子进程取 ffmpeg 与 yt-dlp
// 的版本、探一次出口代理、统计磁盘空间），而首屏的代理芯片、空间胶囊、以及
// 设置页底部的项目根/产物地址全在等这一个响应 —— 用户看到的就是「窗口已经
// 出来了，那几个东西还要过一会才冒出来」。
// 服务一起来就在后台把它们跑掉，等页面来问时基本都已经命中缓存（实测 5ms）。
//
// 并发安全：envcheck 与 proxy 的缓存各自有 mutex，且都保证同一项并发只跑一次，
// 所以预热和首屏请求撞在一起也不会重复跑、更不会写坏。
func (s *Server) Warmup() {
	s.warmupOnce.Do(func() {
		close(s.warmupStarted)
		defer close(s.warmupDone)
		s.runWarmup()
	})
}

func (s *Server) runWarmup() {
	collectEnv(s.Settings(), false)
}

// handleQuit is the single way out. It always sweeps leftovers on the way:
// a half-written .part nobody asked for has never been worth keeping, so the
// old "quit" vs "clean and quit" choice only made people wonder what they were
// supposed to pick. No flag, one path.
type quitIn struct {
	Mode string `json:"mode"`
}

// activeQuitList is what the quit dialog has to show before anyone can choose:
// which tasks are in flight and how much material is sitting in a .part right
// now. A live recording is the case that matters — losing it is unrecoverable,
// so the old unconditional "stop and wipe everything" is no longer acceptable.
func (s *Server) activeQuitList() []map[string]any {
	out := []map[string]any{}
	for _, t := range s.eng.Snapshot() {
		if t.Status != "queued" && t.Status != "running" {
			continue
		}
		out = append(out, map[string]any{
			"id": t.ID, "status": t.Status, "stage": t.Stage,
			"live": t.Meta.Live, "title": textutil.FirstNonEmpty(t.Meta.Title, t.URL),
			"bytes": t.BytesDone, "recorded_sec": t.RecordedSec,
		})
	}
	return out
}

func (s *Server) handleQuit(w http.ResponseWriter, r *http.Request) {
	var body quitIn
	// An empty body is legitimate (curl, or a page that predates this dialog)
	// and means "ask me first", not "delete everything".
	_ = json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body)
	mode := strings.ToLower(strings.TrimSpace(body.Mode))

	if mode == "" || mode == "ask" {
		if active := s.activeQuitList(); len(active) > 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": false, "need_confirm": true, "tasks": active})
			return
		}
		// Nothing in flight, so there is no task to ask about: fall through to
		// the delete branch. 那里还有第二道闸（盘上的 .part）守着，所以"没有
		// 在跑的任务"不等于"可以放心删"。
		mode = "delete"
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode})
	s.QuitNow(mode)
}

// QuitNow 是唯一的出口：/api/quit 与独立窗口的 ×（确认框「退出」/ 托盘菜单
// 「退出」）共用这一条路 —— 前后台一体，不存在第二套收尾。mode=delete 清残留
// 碎片，keep 保留（Web 端确认框里用户可挑）。
// 窗口侧三条原生路径（× 确认框、Alt+F4/任务栏、托盘菜单）现在一律传 keep ——
// 那里没有"删素材"的选项，绝不替人决定删；要删就走网页那个框。
func (s *Server) QuitNow(mode string) {
	// 退出只能收尾一次。网页确认框、窗口 ×、托盘菜单几条路可能同时到达
	// （11-03 实测日志里出现两对「退出前清理 / 收到退出请求」），重入会做两遍
	// 清理、打两遍日志，两个 os.Exit 还互相赛跑。第一次的 mode 说了算。
	quitOnce.Do(func() {
		guard.Go("退出收尾", func() { s.quitNow(mode) })
	})
}

// quitOnce 是进程级的"已经在退了"闸。
var quitOnce sync.Once

func (s *Server) quitNow(mode string) {
	// Let the response reach the page before the process disappears.
	time.Sleep(300 * time.Millisecond)
	// 必须先停任务再清碎片：顺序反了的话，正在下载的任务还握着 .part 的
	// 句柄，Windows 上删除会被占用挡掉，碎片反而留在了盘上。
	// 静默闸与引擎自己的退出路径同款：没等任务停下（15 s 预算）就不清，
	// 别跟一个还活着的下载抢 .part 的句柄。
	settled := s.eng.StopAllAndWait(engine.ExitWaitBudget)
	if mode == "delete" {
		if !settled {
			log.Printf("退出：任务没有在预算内全部停下，保留未完成的片段文件")
		} else if busy, why := s.eng.InflightMaterial(); busy {
			// 与引擎自己的 cleanOnExit 同一道闸（输出目录里还有 .part 就不删）：
			// 两条退出路不同口径的话，同一份中断留下的素材会被"空闲自动退出"
			// 留下、却被"从页面点退出"删掉。
			log.Printf("退出：保留未完成的素材（%s），跳过删除式清理", why)
		} else if removed, freed, errs := s.eng.CleanTemp(); removed > 0 || len(errs) > 0 {
			log.Printf("退出前清理：删除 %d 项，回收 %.1f MB", removed, float64(freed)/1e6)
		}
	} else {
		log.Printf("退出：按你的选择保留未完成的片段文件")
	}
	cdp.KillSpawned()
	// 缓存用完就收：通道那层（实测 855 MB）与独立窗口的 WebView2
	// （实测 134 MB）都按白名单清一遍缓存类目录。放在 KillSpawned 之后 ——
	// 浏览器还活着的时候那些文件全被锁着，只会全部跳过。
	// ⚠ 只清白名单里的缓存目录，**绝不整目录删**：通道 Profile 里还有他从
	// 「去登录」窗口留下的站点登录态，那件事只有「清空登录态（全部）」能做。
	if freed, removed, skipped, _ := cleanup.CleanCaches(); removed > 0 || freed > 0 {
		log.Printf("退出前回收缓存：删 %d 个文件，%.1f MB（%d 项被占用已跳过）",
			removed, float64(freed)/1e6, skipped)
	}
	log.Printf("收到退出请求，任务已停止，进程结束")
	os.Exit(0)
}
