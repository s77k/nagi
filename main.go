// nagi —— 单文件夹便携版：exe + bin\yt-dlp\yt-dlp.exe + bin\ffmpeg.exe，前端已内嵌。
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/guard"
	"nagi/internal/server"
	"nagi/internal/webview"
)

//go:embed web
var embeddedWeb embed.FS

func main() {
	// 没有控制台：panic 默认写到没人看的 stderr，进程就这么无声消失。
	// 顶上兜一层，至少把 panic 与调用栈写进 logs/server.log（setupLog 之后生效，
	// 在那之前的 panic 由前端"服务已断开"横幅兜住）。
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	port := flag.Int("port", 0, "覆盖监听端口（默认读 data/settings.json）")
	noOpen := flag.Bool("no-open", false, "启动后不要自动打开浏览器")
	flag.Parse()

	config.EnsureDirs()
	setupLog() // -H=windowsgui 没有控制台，坏设置的解析错误必须写进 logs/server.log。
	settings, settingsLoadErr := config.LoadErr()
	// 首次启动把生效设置落盘：以前 settings.json 不存在时，界面与文档里那
	// 26 个键全是内存里的默认值，排障时无从对照（11-29 全修 P2）。
	settingsCreated, settingsErr := config.EnsureSettingsFile(settings)
	if *port > 0 {
		settings.Port = *port
	}
	if settingsLoadErr != nil {
		log.Printf("设置读取失败，已按默认值运行：%v", settingsLoadErr)
	}
	if settingsErr != nil {
		log.Printf("设置文件首次落盘失败（继续按默认值运行）：%v", settingsErr)
	} else if settingsCreated {
		log.Printf("首次启动：默认设置已落盘 %s", config.SettingsFile())
	}
	// 启动期把关键开关记一行：换 IP 排障时，至少能一眼看出程序实际用的是
	// 哪条代理、PO token 是开是关，而不是靠猜。实测出口 IP 仍以设置页为准
	// （这里刻意不联网，避免启动被回显服务拖住）。
	log.Printf("设置快照：proxy=%q auto_proxy=%t po_token=%t（端口覆盖=%d）",
		settings.Proxy, settings.AutoProxy, settings.PoToken, *port)

	// 同一项目根只许一份（#139 的闸，10-31 用户点头）。把手在别人手里就只找
	// 它、唤起它——老逻辑 ping 超时会换端口另起一份，两份共用 data/ 抢台账，
	// 那条路就是 #139 复发两次的根子。对面要是正在启动或卡住，多试几轮；找不
	// 到就老实退出，两个进程抢一本账比不启动更糟。
	if owned, err := claimRoot(); err != nil {
		log.Printf("互斥判定失败（%v），按端口规则继续", err)
	} else if !owned {
		url := ""
		for i := 0; i < 5 && url == ""; i++ {
			for p := settings.Port; p < settings.Port+10 && url == ""; p++ {
				if found, ours := existingApp("http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(p)) + "/"); found && ours {
					url = "http://127.0.0.1:" + strconv.Itoa(p) + "/"
				}
			}
			if url == "" && i < 4 {
				time.Sleep(time.Second)
			}
		}
		if url != "" {
			log.Printf("nagi已在运行 → %s", url)
			// W5：独立窗口模式下"再次启动=唤起已有窗口"（FindWindow 找得到隐藏
			// 窗口），找不到才回落浏览器。窗口标题就是 "nagi"。
			if !*noOpen && !webview.FocusExisting("nagi") {
				openBrowser(url)
			}
		} else {
			log.Printf("同一项目根已有实例（互斥把手在它手里），但 %d-%d 端口都没应答；不另起一份",
				settings.Port, settings.Port+9)
		}
		time.Sleep(2 * time.Second)
		return
	}

	web, err := fs.Sub(embeddedWeb, "web")
	if err != nil {
		fatal("内嵌界面缺失：" + err.Error())
	}
	srv := server.New(settings, web)

	ln, chosen, alreadyURL, err := listen(settings.Port)
	if alreadyURL != "" {
		// 与上面那条互斥分支同一个顺序：**先唤已有窗口，唤不到才开浏览器**。
		// 以前这里是直接开浏览器，于是"程序在跑时再双击"会因为走到哪一条分支而
		// 有两种结果（11-02 实测到的正是这个：窗口没被叫出来，反倒弹了个浏览器页）。
		log.Printf("nagi已在运行 → %s", alreadyURL)
		if !*noOpen && !webview.FocusExisting("nagi") {
			openBrowser(alreadyURL)
		}
		time.Sleep(2 * time.Second)
		return
	}
	if err != nil {
		fatal(fmt.Sprintf("端口 %d 起连续 10 个都被占用：%v", settings.Port, err))
	}
	if chosen != settings.Port {
		log.Printf("端口 %d 被其他程序占用，改用 %d", settings.Port, chosen)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(chosen))
	// 只有一份前端 web/index.html。曾经的 nagi1/nagi2 变体页与 uiPage 开关
	// 已于 11-01 撤掉（原版那份一字未改地留着），改前端不用再同步三处。
	pageURL := "http://" + addr + "/"

	guard.Go("HTTP 服务", func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal("服务退出：" + err.Error())
		}
	})

	// 后台预热：把首屏那三件慢活（环境自检 / 代理探测 / 空间统计）提前跑掉，
	// 结果填进各自的缓存。不预热的话，用户看到的是「窗口已经出来了，顶栏那几
	// 颗芯片和设置页的地址还要等 2.5 秒才冒出来」—— 冷探测实测就是这个数。
	guard.Go("环境预热", srv.Warmup)

	// 补登记是自动的。开机先把「队列里有成品、素材库却没记录」的那几条对上；放后台
	// 跑，不占首屏那 ~1.1 s，而且放到端口确认归自己之后再动手 —— 另一个实例在跑时
	// 不会抢着写记录。补完之后接着扫反向的那一半：成品已经被删掉的，队列卡片和素材库
	// 记录一起扔掉（只删记录，不删文件）。
	// ⚠ 这里原先写着「用户 10-30 定的口径：『刷新』只刷状态，不兼差事」——**已作废**：
	// 他当晚 23:45 改成「需要刷新也跑一次」，素材库那颗按钮现在走
	// POST /api/files/reconcile，调的就是下面这同一对函数。
	guard.Go("素材库对账", func() {
		if added, n := srv.Engine().ReconcileRecords(); len(added) > 0 {
			log.Printf("素材库对账：补登记 %d 条（扫过 %d 条任务）：%v", len(added), n, added)
		}
		srv.Engine().SweepStale()
	})

	log.Printf("nagi → %s", pageURL)
	if *noOpen {
		// 无界面模式：服务照跑，什么都不打开。
		select {}
	}
	// 独立窗口优先（P7）：WebView2 运行时缺失/创建失败时回落默认浏览器（W6）。
	// 窗口必须钉在主 OS 线程上——COM 与消息泵都不许 goroutine 迁移；服务在
	// 自己的 goroutine 里，与窗口线程无关。
	runtime.LockOSThread()
	if webview.Available() {
		// 窗口打不开就**重启整个进程**，而不是立刻回落浏览器。
		// ⚠ 为什么不能在进程内重试：Wails 的 application.New 是单例
		// （globalApplication != nil 就直接把旧的返回来），第二次 Open 拿到的是
		// 那个半初始化的 App，重试等于白试 —— 要重试就必须换一个新进程。
		for attempt := restartCount(); attempt <= maxWindowRestart; attempt++ {
			if attempt > 0 {
				log.Printf("重启后第 %d 次尝试打开窗口", attempt+1)
			} else {
				log.Printf("独立窗口模式（WebView2）")
			}
			if webview.Open(webview.Options{
				URL:       pageURL,
				Title:     "nagi",
				DataPath:  config.WebviewDir(),
				StatePath: filepath.Join(config.DataDir(), "window-state.json"),
				MinWidth:  960,
				MinHeight: 620,
				// × 确认框/托盘菜单选了「退出」：走与 /api/quit 完全相同的收尾，
				// 前后台一体——真退出，没有第二个出口。
				OnQuit: func(mode string) { srv.QuitNow(mode) },
			}) {
				// Open 正常退出由 × / 托盘 → startQuit → quitHook → QuitNow → os.Exit，
				// 不会返回到这里。能走到这里说明 WebView 消息泵意外结束了（宿主异常 /
				// 窗口被外部强关）。此时绝不能静默 return —— 那会让服务、在跑的任务、
				// 通道窗口没人收尾就随进程一起消失。走完整退出收尾（停任务→清碎片→
				// KillSpawned），复用与 × 相同的 quitNow，之后它自己 os.Exit。
				log.Printf("窗口意外关闭，走完整退出收尾（原路径会静默退出）")
				srv.QuitNow("keep")
				select {} // quitNow 异步执行 os.Exit；此处阻塞，别让 main 先返回
			}
			if attempt >= maxWindowRestart {
				break
			}
			relaunch(srv, attempt, pageURL) // 不返回：新进程接手，或拉不起来转回落
		}
		log.Printf("WebView2 窗口连续 %d 次打不开，回落默认浏览器", maxWindowRestart+1)
	}
	openBrowser(pageURL)
	select {}
}

// maxWindowRestart 窗口打不开时最多重启几次（总尝试次数 = 它 + 1）。
// 设 2：WebView2 的 Environment 创建在冷启动、或系统刚装完 Runtime 那一次会
// 偶发失败，再给它一两次机会通常就成了。**不做无限重试** —— 真缺 Runtime 的
// 机器上那只会让人干等十几秒，最后还是掉回浏览器。
const maxWindowRestart = 2

// restartCount 读已经重启过几次。用环境变量而不是命令行参数，是因为子进程
// 天然继承它，不必改参数解析；也不会被用户手敲的参数覆盖。
func restartCount() int {
	v := os.Getenv("NAGI_RESTART")
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	// ⚠ 必须钳到上限：万一这个值被人、或被某次残留设成了大于 maxWindowRestart 的
	// 数，main 里那个循环**一次都不会进**，独立窗口模式会静默消失、直接掉到
	// 浏览器，而且一行日志都不打 —— 那种故障极难查。钳住之后至少还会试最后一次。
	if n > maxWindowRestart {
		return maxWindowRestart
	}
	return n
}

// relaunch 关掉监听、拉起一个新的自己，然后让当前进程安静退场。
//
// ⚠ 顺序不能反：**必须先关监听再拉起新进程**。新进程要 bind 同一个 8765，
// 旧的监听不先关掉，新进程一 bind 就失败 —— 于是重启一次失败一次，最后还是
// 掉回浏览器，白折腾一圈。
//
// 不会返回：拉起来就交给新进程；拉不起来就转回落浏览器，然后退出。
func relaunch(srv *server.Server, attempt int, pageURL string) {
	next := attempt + 1
	log.Printf("窗口打不开，重启进程（第 %d 次）", next)

	srv.CloseListener() // 把端口让给新进程
	// 根互斥体也要让：新进程若抢在旧进程 os.Exit 之前 claimRoot，会判「已有实例」
	// 而监听已关 —— 空探几秒静默退出，重启链断在这里（11-29 功能审计）。
	releaseRoot()

	exe, err := os.Executable()
	if err != nil {
		log.Printf("重启失败：找不到自己（%v），回落浏览器", err)
		openBrowser(pageURL)
		os.Exit(0)
	}
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = append(os.Environ(), fmt.Sprintf("NAGI_RESTART=%d", next))
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		log.Printf("重启失败：拉不起新进程（%v），回落浏览器", err)
		openBrowser(pageURL)
		os.Exit(0)
	}
	// 走到这里还没有任何任务在跑，没有需要收尾的东西，所以直接退 ——
	// 不走 quitHook，那套收尾是为「用户主动真退出」准备的，重启不该触发它。
	os.Exit(0)
}

func setupLog() {
	dir := config.LogDir()
	path := filepath.Join(dir, "server.log")
	// 没人读这个文件，只有出问题时人去看一眼，所以给它一个上限：超过 4 MB 就整份
	// 挪去 server.log.old（只留一份），最大占用恒定 ~8 MB。不做"进程内滚动"——
	// 那个文件被自己开着，任何清理动作在 Windows 上都删不掉，所以体积只能靠这里管。
	if st, err := os.Stat(path); err == nil && st.Size() > 4<<20 {
		_ = os.Remove(filepath.Join(dir, "server.log.old"))
		_ = os.Rename(path, filepath.Join(dir, "server.log.old"))
	}
	f, err := os.OpenFile(path,
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	// File first: a GUI process has no stderr, and MultiWriter stops at the
	// first writer that errors.
	log.SetOutput(io.MultiWriter(f, os.Stderr))
	log.SetFlags(log.LstdFlags)
}

func fatal(msg string) {
	log.Println(msg)
	time.Sleep(4 * time.Second)
	os.Exit(1)
}

// listen tries up to 10 consecutive ports. A port held by this same folder is
// reported through alreadyURL so a double-click just focuses the live instance;
// any other occupant is skipped instead of being mistaken for ourselves.
func listen(start int) (net.Listener, int, string, error) {
	var lastErr error
	for p := start; p < start+10; p++ {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p))
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			return ln, p, "", nil
		}
		lastErr = err
		if found, ours := existingApp("http://" + addr + "/"); found && ours {
			return nil, p, "http://" + addr + "/", nil
		}
	}
	return nil, 0, "", lastErr
}

var existingAppClient = &http.Client{Timeout: 1500 * time.Millisecond}

// existingApp reports whether the URL answers over HTTP and, if it is a nagi
// instance, whether it serves this very folder.
func existingApp(pageURL string) (found, ours bool) {
	resp, err := existingAppClient.Get(pageURL + "api/env")
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return true, false
	}
	var env struct {
		Root string `json:"root"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env) != nil {
		return true, false
	}
	return true, env.Root != "" &&
		strings.EqualFold(filepath.Clean(env.Root), filepath.Clean(config.Root))
}

func openBrowser(pageURL string) {
	if err := launch(pageURL); err != nil {
		log.Printf("打开浏览器失败，请手动访问 %s（%v）", pageURL, err)
		notifyOpenFailure(pageURL, err)
		return
	}
	log.Printf("已交给浏览器打开：%s", pageURL)
}
