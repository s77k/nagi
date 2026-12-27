// 浏览器缓存回收的接口层。放在独立文件里，是为了不给 server.go 加行数——
// 那边同时有好几个人在改。
package server

import (
	"net/http"

	"nagi/internal/cleanup"
)

// handleBrowserCache 处理 POST /api/cleanup/browser-cache。
//
// 不带 {"confirm":true} 时只扫描、只回报还能释放多少，一个文件都不动；前端
// "扫描"按钮走的就是这条只读路径，不需要另开一条 GET 路由。
//
// X-nagi 头由 localWriteGuard 统一拦（server.go 里包住整张 mux），这里不再
// 重复检查，免得两处逻辑漂移。要删的路径也完全由 internal/cleanup 的白名单
// 派生自项目根，请求体里没有任何能指定路径的字段。
func (s *Server) handleBrowserCache(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if !decodeLooseBody(w, r, &body, 1<<20) {
		return
	}

	scan := cleanup.ScanBrowserCache()
	if !body.Confirm {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"confirm":     false,
			"report":      scan,
			"total_bytes": scan.TotalBytes,
			"total_files": scan.TotalFiles,
		})
		return
	}

	res := cleanup.CleanBrowserCache()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"confirm":      true,
		"report":       res.After,
		"total_bytes":  res.After.TotalBytes,
		"total_files":  res.After.TotalFiles,
		"before_bytes": res.Before.TotalBytes,
		"freed":        res.Freed,
		"removed":      res.Removed,
		"skipped":      res.Skipped,
		"notes":        res.Notes,
	})
}
