package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"nagi/internal/cdp"
	"nagi/internal/cleanup"
	"nagi/internal/config"
	"nagi/internal/proc"
	"nagi/internal/provenance"
)

// handleFileDelete removes one provenance record. The media file itself is
// left alone: the library is a record book, not a file manager.
func (s *Server) handleFileDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// id 会拼成文件名，所以遮掉路径分隔符、点与 Windows 保留字符 —— 没有 `/` `\` `:`
	// 和 `.` 就爬不出 records 目录，`..` 也就拼不出来。**不是**"只收纯 hex"：
	// 早期迁移写进来的 `migrated-lv351628819` 这类 id 带连字符，收成白名单会让它
	// 永远删不掉（本机 records 目录里就有一条）。
	if id == "" || strings.ContainsAny(id, `/\.:*?"<>|`) {
		writeErr(w, http.StatusBadRequest, "记录编号不合法")
		return
	}
	p := config.ProvenanceFile(id)
	// 台账键取记录里的 external_id（yt-dlp 视频号），不是记录编号 id —— archive.txt
	// 的行尾是视频号，传 id 永远匹配不上，台账就清不掉（前端"删除后可以重新取"
	// 的承诺落空）。读要在 Remove 之前：文件删了就读不到了。读失败不拦删除
	// （记录损坏也该让人删得掉），只是台账那行清不到。图片记录没有 external_id，
	// 图片本来就不写台账，跳过即可。
	extID := ""
	if raw, err := os.ReadFile(p); err == nil {
		var rec struct {
			ExternalID string `json:"external_id"`
		}
		if uerr := json.Unmarshal(raw, &rec); uerr != nil {
			log.Printf("删除记录 %s：记录 JSON 坏（%v），台账行没清；重提同链接可能仍被台账拦", p, uerr)
		} else {
			extID = strings.TrimSpace(rec.ExternalID)
		}
	}
	if err := os.Remove(p); err != nil {
		if os.IsNotExist(err) {
			writeErr(w, http.StatusNotFound, "没有这条记录")
			return
		}
		writeErr(w, http.StatusInternalServerError, "删除记录失败："+err.Error())
		return
	}
	s.eng.ForgetArchive(extID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": 1})
}

// ---------- cleanup ----------

// handleCleanupScan lists what a cancelled or crashed download left behind, so
// the confirmation dialog can name real paths and real sizes.
func (s *Server) handleCleanupScan(w http.ResponseWriter, r *http.Request) {
	settings := s.Settings()
	outDir, err := config.OutputDir(settings)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "输出目录不可用："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "report": cleanup.Scan(outDir), "output_dir": outDir,
	})
}

// handleCleanupTemp deletes the listed leftovers, or everything a fresh scan
// turns up when no list is given.
func (s *Server) handleCleanupTemp(w http.ResponseWriter, r *http.Request) {
	settings := s.Settings()
	var body struct {
		Paths []string `json:"paths"`
	}
	if !decodeLooseBody(w, r, &body, 2<<20) {
		return
	}
	paths := body.Paths
	outDir, err := config.OutputDir(settings)
	if err == nil && len(paths) == 0 {
		for _, it := range cleanup.Scan(outDir).Items {
			paths = append(paths, it.Path)
		}
	}
	// 形状闸：paths 来自请求体，Allowed 只比前缀，而 Roots() 里含整个 DataDir
	// —— 登录态、设置、台账、出处记录都在那个前缀底下，一条 {"paths":[
	// "<root>/data"]} 就能连锅端。只认扫描器真会列出的三类残留，其余原样拒掉
	// 并回一句为什么（§7.9：会话只有「清空登录态（全部）」能动）。
	var errs []string
	allowed := make([]string, 0, len(paths))
	for _, p := range paths {
		if cleanup.Cleanable(p, settings) {
			allowed = append(allowed, p)
		} else {
			errs = append(errs, "不在可清理范围内："+p)
		}
	}
	// 扫描器只看文件名，分不出「崩在三天前的 .part」和「正在长个儿的 .part」。
	// 第二道闸门放在动手的这一层：谁都可能打到这个接口（包括不带 paths 直接全清），
	// 靠界面那侧勾选项拦不住。
	keep, skipped := s.eng.KeepClear(allowed)
	removed, freed, rmErrs := cleanup.Remove(keep, cleanup.Roots(settings))
	errs = append(errs, rmErrs...)
	if skipped > 0 {
		errs = append(errs, fmt.Sprintf("有任务在下载或合并，跳过 %d 个正在写入的文件", skipped))
	}
	// 升级暂存目录（data/tmp/updates）被 cleanup 列为受保护，整目录清理不碰它 ——
	// 升级途中被删就白下一遍。这次请求确实要清 data/tmp 时补一次「没在升级的才清」，
	// 否则进程被硬杀留下的包会一直压着几十 MB；只勾了别的项时不顺手删它。
	cleanScratch := len(body.Paths) == 0
	for _, p := range body.Paths {
		if cleanup.InTmpDir(p) {
			cleanScratch = true
			break
		}
	}
	if cleanScratch {
		if n, b := sweepStaleStages(); n > 0 {
			removed += n
			freed += b
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "removed": removed, "freed": freed, "errors": errs,
	})
}

// handleBrowserList shows the browser windows this app started and that are
// still alive. The user's own browser is never listed.
func (s *Server) handleBrowserList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "procs": cdp.ActivePIDs()})
}

// handleBrowserKill ends those windows. Ending a browser also releases the
// profile lock, which is what usually makes a stuck "取流" recoverable.
func (s *Server) handleBrowserKill(w http.ResponseWriter, r *http.Request) {
	killed := cdp.KillSpawned()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "killed": killed})
}

// mimeOf 把扩展名换成 image/* 的后半段：jpg 的正式类型是 jpeg（image/jpg 不是
// 注册类型），浏览器虽然照收，但缓存/CDN 有时会挑这个毛病。
func mimeOf(ext string) string {
	switch strings.ToLower(strings.TrimPrefix(ext, ".")) {
	case "jpg":
		return "jpeg"
	case "svg":
		return "svg+xml"
	default:
		return strings.ToLower(strings.TrimPrefix(ext, "."))
	}
}

// openRoots 是「打开文件夹」允许的范围：产物目录 + data/tmp（cleanup.Roots）
// **再加项目根**。
//
// 项目根不在 cleanup.Roots 里是有意的 —— 那份名单同时是**删除**白名单，
// 把整个项目根放进去等于允许清理删代码。打开只是"看一眼"，范围可以宽：
// 库里早先的成品都在项目内的 media\ 下，而设置里的产物目录可以是别的盘
// （他的就是 D:\素材），只认产物目录时，点「打开所在文件夹」会得到一句
// "只能打开项目内的目录" —— 话不对、事也做不成（11-03 他问的正是这句）。
func openRoots(s config.Settings) []string {
	return append(cleanup.Roots(s), config.Root)
}

// handleOpenFolder reveals a downloaded file (or the output folder) in
// Explorer. The path is checked against the project roots first.
func (s *Server) handleOpenFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if !decodeLooseBody(w, r, &body, 2<<20) {
		return
	}
	settings := s.Settings()
	target := strings.TrimSpace(body.Path)
	if target == "" {
		if d, err := config.OutputDir(settings); err == nil {
			target = d
		}
	}
	if target == "" {
		writeErr(w, http.StatusBadRequest, "路径为空")
		return
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "路径不合法")
		return
	}
	roots := openRoots(settings)
	if !cleanup.Allowed(abs, roots) {
		writeErr(w, http.StatusBadRequest, "只能打开项目文件夹或产物目录里的位置："+abs)
		return
	}
	// 存在性只查"在不在"；文件也放行——proc.OpenExplorer 对文件走 explorer /select
	//（在资源管理器里定位它），队列卡片「打开所在文件夹」传的就是成品文件本身。
	// ⚠ 审计轮曾在这里加 IsDir 拒绝，把整条打开动线掐断（10-31 用户实报
	// "这是一个文件不是目录"）——文件不是错误，是设计内的输入。
	if _, err := os.Stat(abs); err != nil {
		writeErr(w, http.StatusNotFound, "路径不存在："+abs)
		return
	}
	// proc.OpenExplorer 而不是直接起 explorer.exe：后台进程拉起的窗口会落在浏览器
	// 后面，用户点了"查看目录"却什么也看不到。
	if err := proc.OpenExplorer(abs); err != nil {
		writeErr(w, http.StatusInternalServerError, "打不开资源管理器："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------- library ----------

// handleFilesClear drops the provenance records shown in the library. The
// downloaded media files are left alone on purpose: the library is a record
// book, not a file manager.
func (s *Server) handleFilesClear(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(config.ProvenanceDir())
	if err != nil && !os.IsNotExist(err) {
		writeErr(w, http.StatusInternalServerError, "读不了记录目录："+err.Error())
		return
	}
	removed := 0
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
			continue
		}
		if os.Remove(filepath.Join(config.ProvenanceDir(), ent.Name())) == nil {
			removed++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

// handleFilesReconcile 是「刷新」那颗按钮的对账出口（用户 10-30「需要刷新也跑
// 一次」）。与开机那一次走**同一套** ReconcileRecords + SweepStale，不另写一份
// 判定：先补「文件在、记录没写上」的，再扔「记录在、文件没了」的。删的只有两本
// 账里的记录，媒体文件与 data/archive.txt 一根不碰（那套铁律在 sweep.go 顶上）。
// 五个数字都回给前端，好让 toast 写清到底动了几条；skipped 非空表示整轮跳过
// （保存目录不可达），此时一条都没动，前端必须照实说，不许报「已刷新」。
func (s *Server) handleFilesReconcile(w http.ResponseWriter, r *http.Request) {
	added, _ := s.eng.ReconcileRecords()
	rep := s.eng.SweepStale()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "added": len(added),
		"repaired": rep.Repaired, "records": rep.Records, "tasks": rep.Tasks,
		"unreachable": rep.Unreachable, "skipped": rep.Skipped,
	})
}

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	records := make([]map[string]any, 0, 64)
	// 「什么算一条记录」的口径收在 provenance.Each 里，与引擎的 repairDests /
	// hasRecordFor 共用一份（同按文件名升序、跳过子目录 / 非 .json / 读失败 /
	// 解析失败）。它还额外跳过内容为 null 的 .json —— 旧版在这里对 nil map
	// 写 rec["id"] 会 panic，整块 /api/files 直接 500，正好一并断掉。
	provenance.Each(config.ProvenanceDir(), func(e provenance.Entry) bool {
		rec := e.Data
		// 记录里存的是相对项目根的路径（老记录是绝对路径）。这里统一解析成
		// **当前的绝对路径**再交给前端：界面那侧的分组成、打开文件夹、删除
		// 记录全都按这条路径走，所以它不该知道搬家这回事。
		dest, _ := rec["output"].(string)
		dest = config.ProductPath(dest)
		rec["output"] = dest
		// 记录编号 = 文件名。封面（/api/cover）与删除记录（/api/file）都按它取。
		rec["id"] = e.ID
		exists := false
		if dest != "" {
			// output 可能是文件，也可能是目录（图片集）：任一还在就算这条在。
			// 字节数用记录里写下的 bytes，不去重扫一遍目录。响应里不再区分
			// 这两种形态 —— is_dir / bytes_on_disk 前端与测试都不读，已删。
			if _, err := os.Stat(dest); err == nil {
				exists = true
			}
		}
		rec["exists"] = exists
		records = append(records, rec)
		return true
	})
	// 稳定排序 + 记录编号做次级键：批量下载会在同一秒里写下一堆记录，只按秒级
	// recorded_at 排的话，同秒那几条的先后在刷新一次之后可能换位（sort.Slice
	// 不保证稳定），用户会看到列表自己抖了一下。
	sort.SliceStable(records, func(i, j int) bool {
		a, _ := records[i]["recorded_at"].(string)
		b, _ := records[j]["recorded_at"].(string)
		if a != b {
			return a > b
		}
		ida, _ := records[i]["id"].(string)
		idb, _ := records[j]["id"].(string)
		return ida < idb
	})
	// total 是"一共多少条"，必须在截断之前取：截断后 len(records) 最多就是
	// 300，名字叫 total 却是本次返回条数，前端哪天拿它算"还有多少没显示"就错了。
	total := len(records)
	if len(records) > 300 {
		records = records[:300]
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records, "total": total})
}
