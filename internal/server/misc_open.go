package server

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"nagi/internal/browsers"
	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/proc"
	"nagi/internal/webview"
)

// handlePing is how the bundled extension finds the app when 8765 was busy.
// It carries no settings; CORS headers go only to extension origins.
func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	extensionOrigin(w, r)
	// 首屏用这一发（不跑任何探测）就把窗口专属控件同步到位。/api/env 要等
	// 环境/代理/空间三件慢活，挂在它后面会让顶栏在自检那几秒里只剩主题键。
	writeJSON(w, http.StatusOK, map[string]any{
		"app": "nagi", "ok": true, "in_window": webview.InWindow(),
	})
}

// handleOpenExtension reveals the bundled add-on folder in Explorer so the user
// can load it unpacked without hunting for the path.
func (s *Server) handleOpenExtension(w http.ResponseWriter, r *http.Request) {
	dir := filepath.Join(config.Root, "extension")
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		writeErr(w, http.StatusNotFound, "项目里没有 extension 文件夹")
		return
	}
	if err := proc.OpenExplorer(dir); err != nil {
		writeErr(w, http.StatusInternalServerError, "打不开资源管理器："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleOpenURL opens a whitelisted external URL (currently only the login
// pages of the supported sites) in the default browser. Allow-listing matters:
// without it the local endpoint would be an arbitrary command launcher.
// handlePickDir 弹系统的「选目录」框，把人选中的绝对路径回给界面填进「保存目录」。
// 这件事只能由 shell 做 —— 网页拿不到真实磁盘路径（`<input webkitdirectory>` 给的是
// 文件列表，而 Wails 的 runtime.js 在我们这种"加载外部 URL"的形态下不注入），
// 所以弹出来的框是系统样式、不跟主题走（与 §21.9「退出确认改网页自己画」相反的
// 取舍，那里能改是因为只是几句话，这里改不了）。
// ⚠ 这个调用会**阻塞到人选完为止**（模态框）：前端不许给它加超时，也不许重试。
// 取消与开不出框一律 ok:false，界面提示手填 —— 那条输入框一直都在。
func (s *Server) handlePickDir(w http.ResponseWriter, r *http.Request) {
	path, ok := webview.PickFolder()
	if !ok || path == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "why": "没选成（取消了，或者这台机器开不出系统选择框）",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path})
}

func (s *Server) handleOpenURL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !decodeLooseBody(w, r, &body, 2<<20) {
		return
	}
	if body.URL == "" {
		body.URL = r.URL.Query().Get("url")
	}
	u := strings.TrimSpace(body.URL)
	if u == "" {
		writeErr(w, http.StatusBadRequest, "缺少 url")
		return
	}
	ok := false
	for _, site := range cookies.Sites {
		if strings.EqualFold(u, site.LoginURL) {
			ok = true
			break
		}
	}
	if !ok {
		writeErr(w, http.StatusBadRequest, "只允许打开已支持站点的登录页")
		return
	}
	// 与商店页那条路共用 openExternal，别再各写一份 rundll32 启动/释放。
	// 它顺带再校验一次 http/https 前缀；白名单站点本来就全是 https，行为不变。
	if err := openExternal(u); err != nil {
		writeErr(w, http.StatusInternalServerError, "打不开浏览器："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleBrowserDetect lists the browsers installed on this machine so the
// settings page can show only relevant install buttons.
func (s *Server) handleBrowserDetect(w http.ResponseWriter, r *http.Request) {
	all := browsers.Detect()
	found := make([]browsers.Browser, 0, len(all))
	for _, b := range all {
		if b.Found {
			found = append(found, b)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"found":   found,
		"ext_dir": filepath.Join(config.Root, "extension"),
	})
}

// handleBrowserOpen opens either a browser's extension page or its add-on store
// search page.
//
// Both the key and the target are checked against the catalog — the endpoint
// must never become a way to launch arbitrary programs.
func (s *Server) handleBrowserOpen(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key    string `json:"key"`
		Target string `json:"target"`
	}
	if !decodeLooseBody(w, r, &body, 2<<20) {
		return
	}
	b := browsers.ByKey(body.Key)
	if b == nil {
		writeErr(w, http.StatusBadRequest, "未知浏览器")
		return
	}
	target := strings.ToLower(strings.TrimSpace(body.Target))

	switch target {
	case "store":
		if err := openExternal(b.StoreURL); err != nil {
			writeErr(w, http.StatusInternalServerError, "打不开商店页面："+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	case "extensions":
		// chrome:// 之类的内部页面不能交给 rundll32，必须让浏览器自己打开。
		if err := openInBrowser(*b); err != nil {
			writeErr(w, http.StatusInternalServerError, "打不开扩展管理页："+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	default:
		writeErr(w, http.StatusBadRequest, "target 只支持 extensions / store")
		return
	}
}

// openExternal hands an http(s) URL to the default browser.
func openExternal(u string) error {
	u = strings.TrimSpace(u)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return errors.New("只允许 http/https 链接")
	}
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", u)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// openInBrowser launches the specific browser with an internal page such as
// chrome://extensions. Internal URLs are never passed to rundll32.
func openInBrowser(b browsers.Browser) error {
	if !b.Found {
		return errors.New("没在这台电脑上找到 " + b.Label)
	}
	cmd := exec.Command(b.Path, "--new-window", b.ExtPage)
	cmd.Dir = config.Root
	cmd.Env = config.ChildEnv()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
