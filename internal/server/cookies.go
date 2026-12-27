package server

import (
	"io"
	"net/http"
	"strings"

	"nagi/internal/cdp"
	"nagi/internal/cookies"
	"nagi/internal/envcheck"
)

// ---------- cookie export ----------

// ---------- cookie import / clearing / quit ----------

// handleCookieImport takes a Netscape cookies.txt exported by a browser
// extension, either as multipart file or as the raw request body.
func (s *Server) handleCookieImport(w http.ResponseWriter, r *http.Request) {
	extensionOrigin(w, r)
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	var raw []byte
	var err error
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err = r.ParseMultipartForm(8 << 20); err != nil {
			writeErr(w, http.StatusBadRequest, "上传内容读不出来："+err.Error())
			return
		}
		file, _, ferr := r.FormFile("file")
		if ferr != nil {
			writeErr(w, http.StatusBadRequest, "没收到文件字段 file")
			return
		}
		defer file.Close()
		raw, err = io.ReadAll(io.LimitReader(file, 8<<20))
	} else {
		raw, err = io.ReadAll(r.Body)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "读取上传内容失败："+err.Error())
		return
	}
	sites, err := cookies.Import(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	envcheck.ResetCache()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sites": sites})
}

func (s *Server) handleCookieImportPreflight(w http.ResponseWriter, r *http.Request) {
	corsPreflight(w, r)
}

// corsPreflight 是扩展跨域调用的统一预检：Chrome 靠 host_permissions 免预检，
// Firefox 的 host 权限要用户手动授予，授予之前 JSON+自定义头的 POST 会真发
// OPTIONS——没有这条就 405，扩展在 Firefox 上只剩 cookie 导入能用。
func corsPreflight(w http.ResponseWriter, r *http.Request) {
	if !extensionOrigin(w, r) {
		writeErr(w, http.StatusForbidden, "只允许浏览器扩展跨域调用")
		return
	}
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-nagi")
	w.Header().Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func isExtensionOrigin(origin string) bool {
	return strings.HasPrefix(origin, "chrome-extension://") ||
		strings.HasPrefix(origin, "moz-extension://")
}

// extensionOrigin grants CORS only to extension pages, which is how the bundled
// add-on pushes cookies straight into the app without a file on disk.
func extensionOrigin(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if !isExtensionOrigin(origin) {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
	return true
}

func (s *Server) handleCookieClear(w http.ResponseWriter, r *http.Request) {
	// Optional ?site=<key> (or {"site": "<key>"}) clears just that one login
	// instead of nuking every site; the default stays "clear everything".
	site := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("site")))
	var body struct {
		Site *string `json:"site"`
	}
	if !decodeLooseBody(w, r, &body, 2<<20) {
		return
	}
	if body.Site != nil {
		site = strings.ToLower(strings.TrimSpace(*body.Site))
	}

	files := 0
	var err error
	if site != "" {
		files, err = cookies.ClearSite(site)
	} else {
		files, err = cookies.Clear()
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "删除 cookie 文件失败："+err.Error())
		return
	}

	// The bundled browser profile is shared by every site, so only wipe it when
	// the user asked for a full reset.
	resp := map[string]any{"ok": true, "files": files, "site": site}
	if site == "" {
		profileErr := cdp.ClearProfile()
		resp["profile_cleared"] = profileErr == nil
		if profileErr != nil {
			resp["profile_note"] = profileErr.Error()
		}
	}
	envcheck.ResetCache()
	writeJSON(w, http.StatusOK, resp)
}
