package engine

import (
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/naming"
	"nagi/internal/provenance"
)

func (e *Engine) reportMissing(id string) {
	e.mu.Lock()
	t := e.tasks[id]
	extID := ""
	skipped := false
	if t != nil {
		extID = t.Meta.ExternalID
		skipped = t.skipped
	}
	e.mu.Unlock()

	cleared := 0
	if skipped {
		cleared = dropArchiveLines(extID)
	}
	advice := "检查输出目录是否被清理或改过路径"
	text := "成品没有定位到：输出目录里找不到带任务标记的文件"
	code := "missing_output"
	if cleared > 0 {
		code = "archive_stale"
		text = "这条之前已经下载过，本次没有重复下载"
		advice = "已清掉「已下载过」的标记，重新提交就能再下一遍；之前的成品多半还在保存目录里"
	} else if skipped {
		// 台账确实记着它，而且这一轮 yt-dlp 也确认了跳过：多半是之前下过。
		text = "这条之前已经下载过，本次没有重复下载"
		advice = "之前的成品应该还在保存目录；真要重下，先在素材库删掉对应记录再重新取一次"
	}
	e.update(id, func(t *Task) {
		t.Status = "error"
		t.Stage, t.StageKey = "", ""
		t.ErrorCode = code
		t.ErrorText = text
		t.Advice = advice
		t.FinishedAt = nowS()
	})
	e.save()
	e.emitTask("failed", id)
}

// archiveMu covers the read-modify-write of data/archive.txt. yt-dlp appends to
// that file itself while a download runs, and dropping a ledger line means
// rewriting the whole thing — without a lock (and with the error thrown away) a
// line the downloader appended in between simply vanished (缺陷#4).
var archiveMu sync.Mutex

func dropArchiveLines(extID string) int {
	if extID == "" {
		return 0
	}
	archiveMu.Lock()
	defer archiveMu.Unlock()
	path := config.ArchiveFile()

	// 每轮都重新读一遍再改：原子替换之间若被下载器 append 了一行，回读校验会
	// 发现内容不是我们写进去的那份，于是重做 —— 那一行不会被抹掉。
	for attempt := 0; attempt < 3; attempt++ {
		raw, err := os.ReadFile(path)
		if err != nil {
			return 0
		}
		out, dropped := withoutArchiveLine(string(raw), extID)
		if dropped == 0 {
			return 0
		}
		if err := config.WriteWhole(path, []byte(out), 0o644); err != nil {
			log.Printf("台账写入失败（%s）：%v", extID, err)
			return 0
		}
		back, err := os.ReadFile(path)
		if err != nil {
			log.Printf("台账回读失败：%v", err)
			return 0
		}
		if string(back) == out {
			return dropped
		}
		log.Printf("台账在改写之间被下载器追加过，重做一次（第 %d 轮）", attempt+1)
	}
	log.Printf("台账改写 %s 三次都没能稳定落盘，已停止；请手动检查 data/archive.txt", extID)
	return 0
}

// withoutArchiveLine returns the ledger with every line whose last field is
// extID removed, plus how many lines went. Surrounding blank lines other than
// trailing ones are kept so a comment or a weird entry is never collateral.
func withoutArchiveLine(body, extID string) (string, int) {
	lines := strings.Split(body, "\n")
	keep := make([]string, 0, len(lines))
	dropped := 0
	for _, ln := range lines {
		f := strings.Fields(ln)
		if len(f) > 0 && f[len(f)-1] == extID {
			dropped++
			continue
		}
		if ln != "" || len(keep) > 0 {
			keep = append(keep, ln)
		}
	}
	if dropped == 0 {
		return body, 0
	}
	out := strings.TrimRight(strings.Join(keep, "\n"), "\n")
	if out != "" {
		out += "\n"
	}
	return out, dropped
}

func (e *Engine) locate(id string, produced []string, s config.Settings) string {
	for i := len(produced) - 1; i >= 0; i-- {
		if st, err := os.Stat(produced[i]); err == nil && !st.IsDir() {
			return produced[i]
		}
	}
	e.mu.Lock()
	extID := ""
	if t := e.tasks[id]; t != nil {
		extID = t.Meta.ExternalID
	}
	e.mu.Unlock()
	if extID == "" {
		return ""
	}
	outDir, err := config.OutputDir(s)
	if err != nil {
		return ""
	}
	marker := naming.Marker(extID)
	type hit struct {
		path string
		mod  time.Time
	}
	// 递归扫，而且认的是 **ASCII 的 `[id]` 标记**，不是 yt-dlp 打在 stdout 里的那串路径。
	// 两个理由叠在一起（10-30 实测：一条 215 MB 的成品被误判 missing_output）：
	// ① 一条目一文件夹之后成品在 outDir 的**第二层**，只看第一层的旧写法一条都找不到；
	// ② 中日文标题经过子进程的 ANSI 码页后常常不再是 UTF-8，那串路径 stat 不上。
	// 视频 id 是纯 ASCII，不会被码页打败，所以拿它当锚。
	// ③ 关键：匹配要看**整条路径**，不能只看文件名 —— 一条目一文件夹之后 `[id]` 挂在
	// 目录名上，文件名只是 `%(title).80s`，压根不含 id（§12 #87 说过"标记搬到目录名，
	// 匹配就得按整条路径做"，那六处里漏的就是这里：10-30 一条 215 MB 的成品因此被
	// 判成 missing_output，素材库列不出、卡片上「打开所在文件夹」也报了错）。
	var hits []hit
	_ = filepath.WalkDir(outDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d == nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.Contains(filepath.ToSlash(p), marker) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if !mediaExt[ext] || strings.HasSuffix(strings.ToLower(name), ".part") {
			return nil
		}
		if info, err := d.Info(); err == nil {
			hits = append(hits, hit{p, info.ModTime()})
		}
		return nil
	})
	if len(hits) == 0 {
		return ""
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].mod.After(hits[j].mod) })
	return hits[0].path
}

// hasRecordFor 报告这份成品是不是已经有出处记录了 —— 「跳过 + 盘上有文件」那一支
// 补登记之前必须先问一遍，不然每次重试都会多出一条一模一样的记录，素材库分组里
// 就会出现两个同名的夹子。比较用解析后的绝对路径并折大小写（同一个根一会儿是
// `D:\Work\Nagi`、子进程报回来是 `D:\work\Nagi`，§12 #87 那颗雷）。
func (e *Engine) hasRecordFor(dest string) bool {
	want := strings.ToLower(filepath.Clean(dest))
	found := false
	provenance.Each(config.ProvenanceDir(), func(rec provenance.Entry) bool {
		out := provenance.Field(rec, "output")
		if out != "" && strings.ToLower(filepath.Clean(config.ProductPath(out))) == want {
			found = true
			return false // 命中即停，与原 return true 的短路一致
		}
		return true
	})
	return found
}
