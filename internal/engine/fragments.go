package engine

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"nagi/internal/cleanup"
	"nagi/internal/config"
	"nagi/internal/naming"
)

// cleanTaskFragments drops the .part / fragment files this one task left
// behind, so a cancelled download does not silently pile up on disk.
//
// The delete set is built from the destinations the downloader announced for
// *this* task (缺陷#5). The old version scanned the whole output directory for
// "[<extID>]", and extID is empty for a lot of real links — CDN hand-off pulls,
// playlist entries, anything yt-dlp could not name. Marker "[]" then matched
// every other running task's file, and removing their .part/.ytdl costs someone
// tens of minutes of recording (a deleted .ytdl makes the next --continue start
// from zero).
func (e *Engine) cleanTaskFragments(id string, s config.Settings, force bool) int {
	// force=false 是取消/失败后的自动清理，听 auto_clean_temp 开关；
	// force=true 是人亲手点的「停止，删掉半成品」，开关不该挡它。
	if !force && !s.AutoCleanTemp {
		return 0
	}
	outDir, err := config.OutputDir(s)
	if err != nil {
		return 0
	}
	extID := e.extIDOf(id)
	paths := e.taskOwnLeftovers(id)
	if len(paths) == 0 && extID != "" {
		// 很少见的兜底：下载器还没报出 Destination 就被取消。只有在这条链接
		// 确实只有一个在途任务时才敢按 id 扫目录，否则扫到的就是别人的素材。
		if !e.otherTaskShares(id, extID) && !e.otherTouchesMarker(id, extID) {
			paths = cleanup.TaskLeftovers(outDir, extID)
		}
	}
	paths = e.dropGuarded(paths)
	if len(paths) == 0 {
		return 0
	}
	removed, freed, errs := cleanup.Remove(paths, cleanup.Roots(s))
	if removed > 0 {
		log.Printf("清理任务 %s 的 %d 个残留碎片，回收 %.1f MB%s",
			id, removed, float64(freed)/1e6, errText(errs))
	}
	return removed
}

// dropGuarded removes anything a live salvage owns from a delete set.
func (e *Engine) dropGuarded(paths []string) []string {
	out := paths[:0:0]
	for _, p := range paths {
		if !e.guardedHit(p) {
			out = append(out, p)
		}
	}
	return out
}

// LiveFragments 列出此刻仍在下载的任务各自占着的半成品路径。
//
// 维护区的「一键清理」拿的是扫描器的清单，而扫描器只认文件名 —— 它分不出
// 「三天前崩在那儿的 .part」和「正在长个儿的 .part」。删错后者等于把跑了几十分钟
// 的录制直接端掉，所以在真删之前先按在跑的任务过一遍。
func (e *Engine) LiveFragments() []string {
	e.mu.Lock()
	ids := []string{}
	for id, t := range e.tasks {
		if t.Status == "running" {
			ids = append(ids, id)
		}
	}
	e.mu.Unlock()
	out := []string{}
	for _, id := range ids {
		out = append(out, e.taskOwnLeftovers(id)...)
	}
	return out
}

// GuardedHit 是 guardedHit 的跨包版本：正在被救的文件不算残留。
func (e *Engine) GuardedHit(path string) bool { return e.guardedHit(path) }

// KeepClear 把「正在写的」从删除清单里挑出去：正在跑的任务占着的半成品，加上还在
// 等合并的分片。维护区那份清单是扫描器按文件名认出来的，它分不清「三天前崩在这儿
// 的 .part」和「正在长个儿的 .part」，而删错后者等于扔掉几十分钟录制。
//
// 比对按大小写不敏感走：同一棵目录，注册表里的项目根可能是 D:\Work，yt-dlp 报回来
// 的 Destination 可能是 D:\work，字符串相等会漏。
func (e *Engine) KeepClear(paths []string) (kept []string, skipped int) {
	live := map[string]bool{}
	for _, p := range e.LiveFragments() {
		live[pathKey(p)] = true
	}
	kept = make([]string, 0, len(paths))
	for _, p := range paths {
		if live[pathKey(p)] || e.GuardedHit(p) {
			skipped++
			continue
		}
		kept = append(kept, p)
	}
	return kept, skipped
}

func pathKey(p string) string { return strings.ToLower(filepath.Clean(p)) }

// taskOwnLeftovers returns the temp forms of the paths this task wrote:
// "<dest>.part", "<dest>.f137.mp4.part", "<dest>.part-Frag3.part", "<dest>.ytdl".
// Matching is by destination stem inside the destination's own directory, so a
// sibling like "<dest> (2).mp4.part" — another task's file — is never touched.
func (e *Engine) taskOwnLeftovers(id string) []string {
	dests := e.tmpsOf(id)
	if len(dests) == 0 {
		return nil
	}
	out := []string{}
	seen := map[string]bool{}
	for _, d := range dests {
		if e.someoneElseRunning(d, id) {
			continue // 两个任务写着同一个文件时，谁都不许清
		}
		dir := filepath.Dir(d)
		base := filepath.Base(d)
		stem := strings.TrimSuffix(base, filepath.Ext(base))
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if name == base || !strings.HasPrefix(name, stem) {
				continue
			}
			rest := strings.ToLower(name[len(stem):])
			if !strings.HasPrefix(rest, ".") {
				continue
			}
			if strings.HasSuffix(rest, ".part") || strings.HasSuffix(rest, ".ytdl") ||
				strings.Contains(rest, ".part-frag") {
				p := filepath.Join(dir, name)
				if !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
		// 目的地本身不算残留：它要么是成品，要么已被改名走。
	}
	return out
}

// tmpsOf returns the destinations this task's downloader reported.
func (e *Engine) tmpsOf(id string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.tasks[id]
	if t == nil {
		return nil
	}
	return append([]string(nil), t.tmps...)
}

// noteProduced remembers output paths for the scoped cleanup. It is called as
// the downloader prints each "Destination:", so a cancel that lands mid-run
// still knows what to delete.
func (e *Engine) noteProduced(id string, paths ...string) {
	if len(paths) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.tasks[id]
	if t == nil {
		return
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		dup := false
		for _, old := range t.tmps {
			if strings.EqualFold(old, p) {
				dup = true
				break
			}
		}
		if !dup && len(t.tmps) < 64 {
			t.tmps = append(t.tmps, p)
		}
	}
}

// otherTmpHit 是两条「别的在录任务」闸共用的骨架：锁定任务表、只看 running、
// 跳过自己、扫每条任务的 tmp 路径，命中谓词即真（11-29 审查 D2 收拢）。
func (e *Engine) otherTmpHit(selfID string, match func(p string) bool) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for other, t := range e.tasks {
		if other == selfID || t.Status != "running" {
			continue
		}
		for _, p := range t.tmps {
			if match(p) {
				return true
			}
		}
	}
	return false
}

// someoneElseRunning reports whether another live task writes to the same path.
func (e *Engine) someoneElseRunning(dest, id string) bool {
	return e.otherTmpHit(id, func(p string) bool { return strings.EqualFold(p, dest) })
}

// otherTaskShares reports whether a second live task carries the same external id.
func (e *Engine) otherTaskShares(id, extID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for other, t := range e.tasks {
		if other == id {
			continue
		}
		if t.Meta.ExternalID == extID && (t.Status == "running" || t.Status == "queued") {
			return true
		}
	}
	return false
}

// otherTouchesMarker is the second half of the same gate: a running task that
// already announced a file carrying this "[extID]" owns fragments the marker
// scan would sweep up, even when its own external id field is still blank.
func (e *Engine) otherTouchesMarker(id, extID string) bool {
	marker := naming.Marker(extID)
	return e.otherTmpHit(id, func(p string) bool { return strings.Contains(p, marker) })
}
