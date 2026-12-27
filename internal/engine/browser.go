package engine

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nagi/internal/cdp"
	"nagi/internal/config"
	"nagi/internal/naming"
)

// runBrowser is the fallback channel: capture the media playlist with the real
// browser, then let ffmpeg pull it with the same cookies and proxy.
func (e *Engine) runBrowser(id string, s config.Settings) (int, []string, []string, []string) {
	e.mu.Lock()
	url := ""
	site := ""
	live := false
	meta := modelMeta{}
	if t := e.tasks[id]; t != nil {
		url = t.URL
		site = t.Site
		live = t.Meta.Live
		meta.title = t.Meta.Title
		meta.extID = t.Meta.ExternalID
		meta.creator = t.Meta.Creator
	}
	e.mu.Unlock()

	res := cdp.Resolve(url, s, 18*time.Second)
	if !res.OK {
		return 1, []string{"browser_channel: " + res.Error}, nil, nil
	}
	e.update(id, func(t *Task) { t.Via = "browser" })

	outDir, err := config.OutputDir(s)
	if err != nil {
		return 1, []string{"输出目录不可写：" + err.Error()}, nil, nil
	}
	title := meta.title
	if strings.TrimSpace(title) == "" {
		title = res.PageTitle
	}
	extID := meta.extID
	if extID == "" {
		extID = id
	}
	// 浏览器通道也落进同一条目目录：一条目一文件夹分的是**来源**，不是走哪条链路。
	// 直播的目录名同样带主播名（`主播-标题 [id]/`）。
	itemAbs := filepath.Join(outDir, itemDir(categoryOf(live), site, liveDisplayName(live, meta.creator, title), extID))
	if err := os.MkdirAll(itemAbs, 0o755); err != nil {
		return 1, []string{"无法创建条目目录：" + err.Error()}, nil, nil
	}
	// 直播的叶子名按"主播-标题"（条目目录仍是「标题 [id]」，分组与认场靠它）。
	leaf := naming.BuildFilename(liveDisplayName(live, meta.creator, title), "", "mp4", itemAbs)
	if live {
		leaf = withPart(leaf, nextPart(itemAbs))
	}
	target := filepath.Join(itemAbs, leaf)
	e.noteProduced(id, target)
	args := cdp.FFmpegArgs(res, target, config.FfmpegExe(s))
	rc, errs, tail := e.spawnFFmpeg(id, args)
	if rc == 0 {
		if st, err := os.Stat(target); err == nil && st.Size() > 0 {
			return 0, errs, tail, []string{target}
		}
		return 1, append(errs, "ffmpeg 结束但没有产出文件"), tail, nil
	}
	return rc, errs, tail, nil
}

type modelMeta struct {
	title   string
	extID   string
	creator string
}

func (e *Engine) spawnFFmpeg(id string, args []string) (int, []string, []string) {
	var errLines, tail []string
	e.mu.Lock()
	total := 0.0
	if t := e.tasks[id]; t != nil {
		total = t.Meta.DurationSec
	}
	e.mu.Unlock()

	c, err := e.startChild(id, args, config.ChildEnv())
	if err != nil {
		return 127, []string{err.Error()}, nil
	}

	tail = e.pumpChild(id, c, 300, func(line string) bool {
		// -progress pipe:1 每秒吐十几行 key=value，那是算进度的原料，不是日志。
		// 以前一律塞进 tail，分轨直播的卡片一展开满屏 out_time_us=（10-30 补）。
		return !isProgressKV(line)
	}, func(line string) {
		if strings.HasPrefix(line, "[") || strings.Contains(line, "Error") || strings.Contains(line, "error") {
			errLines = append(errLines, line)
		}
		if m := reFFOut.FindStringSubmatch(line); m != nil {
			us, _ := strconv.ParseInt(m[1], 10, 64)
			secs := float64(us) / 1e6
			e.setStage(id, "download")
			e.markFirstByte(id)
			e.update(id, func(t *Task) {
				t.LastProgress = nowF()
				t.RecordedSec = round1(secs)
				t.Stage = dlStage(t)
				if total > 0 {
					t.Progress = round1(math.Min(100, secs/total*100))
				}
			})
		}
		if m := reFFTotalSize.FindStringSubmatch(line); m != nil {
			// ffmpeg 的 -progress 每行一个键，字节数和时钟不在一行；原先只读
			// out_time_ms，分轨直播的卡片因此一直写「已录 X 秒 · 0 B」，而盘上
			// 已经十几 MB（10-30 实测 lv351695531 p2）。
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n >= 0 {
				e.update(id, func(t *Task) { t.LastProgress = nowF(); t.BytesDone = n })
			}
		}
		if m := reFFEnd.FindStringSubmatch(line); m != nil && m[1] == "end" {
			e.update(id, func(t *Task) { t.Progress = 99; t.Stage = "合并中" })
		}
	})
	return e.waitChild(id, c), errLines, tail
}
