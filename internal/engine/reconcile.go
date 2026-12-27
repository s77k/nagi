package engine

// 素材库列的是**出处记录**，不是盘上扫出来的文件 —— 所以只要有一条记录没写成，
// 人看到的就是「文件明明在，库里没有」（10-30 那条 215 MB 的成品就是这么丢在中间的：
// `finish` 的 skipped 那一支过去不写记录）。刷新一下就得把两边对上：遍历队列里已经
// 收尾的任务，找得到成品又没记录的补一条，不用他去队列里点「重试」。

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"nagi/internal/config"
)

// reIDInPath 取路径里 `[...]` 那串标记。一条目一文件夹之后它挂在**目录名**上，
// 文件名只是标题，所以匹配要看目录（§12 #98）。id 本身是 ASCII，不会被码页打败。
var reIDInPath = regexp.MustCompile(`\[([^\[\]]+)\]`)

// ReconcileRecords 返回补登记了哪几条（标题）与扫过几条任务。反复调用不会补出第二条
// （hasRecordFor 比的是解析后的绝对路径，折大小写）。
func (e *Engine) ReconcileRecords() (added []string, scanned int) {
	e.reconcileMu.Lock()
	defer e.reconcileMu.Unlock()
	s := e.settings()
	outDir, err := config.OutputDir(s)
	if err != nil || outDir == "" {
		return nil, 0
	}
	byID := productIndex(outDir)

	type job struct{ id, extID, dest, title string }
	var jobs []job
	e.mu.Lock()
	for _, t := range e.tasks {
		if t == nil || t.Meta.ExternalID == "" {
			continue
		}
		switch t.Status {
		case "finished", "error", "interrupted", "canceled":
		default:
			// 排队/进行中的不算：那个文件可能正在被写。
			continue
		}
		jobs = append(jobs, job{t.ID, strings.ToLower(t.Meta.ExternalID), t.Dest, t.Meta.Title})
	}
	e.mu.Unlock()
	scanned = len(jobs)

	for _, j := range jobs {
		// 与 sweep.go 的 `staleTask` 同一个口径：先按 `ProductPath` 折一次再判存在。
		// 直接 stat 裸串等于把"整个文件夹搬走了"这件事交给进程的工作目录去猜。
		dest := config.ProductPath(j.dest)
		if pathState(dest, false) != pathPresent {
			dest = byID[j.extID]
		}
		if dest == "" || e.hasRecordFor(dest) {
			continue
		}
		e.provenance(j.id, dest)
		title := j.title
		if title == "" {
			title = filepath.Base(dest)
		}
		added = append(added, title)
	}
	return added, scanned
}

// productIndex 一次递归扫，得到"每个 id → 盘上最新的那份成品"。
func productIndex(outDir string) map[string]string {
	out := map[string]string{}
	newest := map[string]time.Time{}
	walkErrs := 0
	_ = filepath.WalkDir(outDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			walkErrs++
			if walkErrs == 1 {
				log.Printf("对账扫描目录异常（%s）：%v", p, err)
			}
			return nil
		}
		if d == nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		low := strings.ToLower(name)
		if strings.HasSuffix(low, ".part") || strings.HasSuffix(low, ".ytdl") {
			return nil
		}
		if !mediaExt[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		id := ""
		if m := reIDInPath.FindStringSubmatch(filepath.Base(filepath.Dir(p))); m != nil {
			id = strings.ToLower(m[1])
		} else if m := reIDInPath.FindStringSubmatch(strings.TrimSuffix(name, filepath.Ext(name))); m != nil {
			id = strings.ToLower(m[1]) // 搬家前的平铺命名：标记在文件名上
		}
		if id == "" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if prev, ok := newest[id]; !ok || info.ModTime().After(prev) {
			newest[id], out[id] = info.ModTime(), p
		}
		return nil
	})
	return out
}

// pathVerdict 是"这条路径到底算不算没了"的三态判定。删记录只能凭 pathMissing，
// 另两态一律不动 —— 出处记录是素材库唯一数据源，删错了没有第二个地方能补。
type pathVerdict int

const (
	pathPresent     pathVerdict = iota // 在盘上
	pathMissing                        // 明确不在了：可以删记录
	pathUnreachable                    // 暂时访问不到：必须保留
)

// pathState 判"这条记录/任务还指着盘上的东西"。普通成品必须是**文件**；图片集
// 的 output/Dest 是**目录**，目录还在就算在（11-03 图片集上线时补的 —— 否则
// 开机对账会把刚存好的图片集记录当"文件没了"删掉）。
//
// ⚠ 不能只看 os.Stat 的错误种类：拔掉的移动硬盘、整卷离线时 Stat 报的正是
// ERROR_PATH_NOT_FOUND，与"文件被删了"在 Go 里是同一个 fs.ErrNotExist（本机实测
// 两者 errors.Is(err, fs.ErrNotExist) 均为 true）。所以判"明确没了"之前必须再问
// 一句这个卷还在不在，否则拔一次盘就会把整盘记录删光。
func pathState(p string, allowDir bool) pathVerdict {
	if p == "" {
		return pathUnreachable // 空路径既不是"在"也不是"没了"，不参与删除
	}
	st, err := os.Stat(p)
	if err == nil {
		if allowDir || !st.IsDir() {
			return pathPresent
		}
		return pathMissing // 要的是文件却是个目录：这份成品确实不在了
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return pathUnreachable // 权限不足、I/O 错误、设备未就绪
	}
	if !volumeReachableFn(p) {
		return pathUnreachable // 整个卷不可达：文件大概率还在，只是现在看不见
	}
	return pathMissing
}

// volumeReachable 判断这条路径所在的卷是否可达。UNC 路径的"卷"是 \\server\share，
// 断网或服务器关机时它同样 Stat 不到，按不可达处理。
func volumeReachable(p string) bool {
	vol := filepath.VolumeName(p)
	if vol == "" {
		return true // 相对路径：调用方（ProductPath）已经折成绝对路径
	}
	st, err := os.Stat(vol + string(filepath.Separator))
	return err == nil && st.IsDir()
}

// volumeReachableFn 是给测试留的缝：真判卷可达要碰真实盘符，而"这台机器上有没有
// 一个不存在的盘符"不是测试该依赖的环境事实。生产里它就是 volumeReachable。
var volumeReachableFn = volumeReachable

// dirReachable 是对账动手前的整轮闸门：保存目录本身不可达时，一条记录都不许动。
func dirReachable(dir string) bool {
	if dir == "" || !volumeReachableFn(dir) {
		return false
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}
