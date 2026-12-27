package engine

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nagi/internal/config"
	"nagi/internal/naming"
)

// ---------- finish / verify / rename / sidecars ----------
// 成品定位与出处记录已分别搬到 archive.go 与 provenance.go，本文件只管收尾、
// 时长校验、改名与附属件清理。

func (e *Engine) finish(id string, s config.Settings, produced []string) {
	e.setStage(id, "archive")
	e.mu.Lock()
	t := e.tasks[id]
	skipped := t != nil && t.skipped
	live := t != nil && t.Meta.Live
	e.mu.Unlock()

	dest := e.locate(id, produced, s)
	if dest == "" {
		e.reportMissing(id)
		return
	}
	// 批量任务的目录生来叫 untitled（#79 的兜底），下载一完成真标题就在成品
	// 文件名里了——正名要赶在封面/校验/出处之前，它们全都引用 dest。
	dest = e.retitleUntitled(id, dest)
	fresh := len(produced) > 0 && !skipped
	rawDest := dest
	if fresh {
		dest = e.finalizeName(id, dest, s)
		// 直播没人按「结束并保存」时（主播关播、清单打出 ENDLIST），yt-dlp 自己收摊，
		// 产物就是站点原始容器 —— B 站直播给的是 .flv。素材口径要 mp4（§7.5），
		// 这里补一次无损换封装；salvage 那条路（手动结束）已经改过了。
		if live {
			if to, note := remuxLiveProduct(config.FfmpegExe(s), dest); to != "" {
				dest = to
				if note != "" {
					e.logDetail(id, "换封装成了 mp4，但原件没删掉："+note)
				} else {
					e.logDetail(id, "直播产物按素材口径转封装成 mp4")
				}
			} else if note != "" {
				e.logDetail(id, "没能转成 mp4："+note)
			}
		}
		// 只留成品：顺手写出来的附属件（缩略图、早先版本的 .info.json）删掉。
		// 字幕只有在已经内嵌进容器的前提下才删，否则那是唯一的字幕副本。
		if n := dropSidecars(dest, !s.EmbedSubs); n > 0 {
			e.logDetail(id, fmt.Sprintf("清掉 %d 个附属文件，素材夹里只留成品", n))
		}
		verified, delta, note := e.verify(id, dest, s)
		// note 空 = 校验根本没查（直播没有 DurationSec 可比、或 ffmpeg 量不出
		// Duration 的 VOD）：这时不许留下一个假装查过的 false，verified 归位
		// nil，界面才能如实显示"没校验过"（§7.4）。成功与失败都带 note。
		if note != "" {
			e.update(id, func(t *Task) {
				t.Verified = &verified
				t.VerifyDelta = delta
				t.VerifyNote = note
			})
		}
	}
	// 成品口径：素材夹里留「视频 mp4 + 封面 jpg」（10-30 用户定）。改名前的旧封面
	// 也要一起认（rawDest/produced 的主干），能改名顶上就顶，多余的全清掉。
	e.ensureCover(id, s, dest, append([]string{rawDest}, produced...))
	// 多格式下载（视频轨 + 音频轨）时，进度里的 BytesDone 只等于最后一条轨；
	// 结束后以成品实际大小为准，否则卡片写「34.7 MB」而文件是 396 MB。
	if st, err := os.Stat(dest); err == nil {
		size := st.Size()
		e.update(id, func(t *Task) { t.BytesDone = size })
	}
	e.update(id, func(t *Task) {
		e.noteSuccess() // 成功收尾清零连败计数（backoffFor 的注释承诺了这一条）
		t.Status = "finished"
		t.Progress = 100
		t.Dest = dest
		t.FinishedAt = nowS()
		if fresh {
			t.Stage = ""
		} else {
			t.Stage = "已下载过"
		}
	})
	e.save()
	if fresh {
		e.provenance(id, dest)
	} else if !e.hasRecordFor(dest) {
		// 台账命中（这场/这条已经记过）但盘上确实有这份成品 —— 这一支以前从来不写
		// 出处记录，于是素材库看不见它：10-30 那条 215 MB 的成品就是这么"文件在、
		// 库里没有"。补一条，比让人去重下或者手改 JSON 都干净。
		e.logDetail(id, "台账里已记过，但盘上有这份成品：补一条出处记录，素材库这下能看见它")
		e.provenance(id, dest)
	}
	e.emitTask("finished", id)
}

// reFFDuration captures ffmpeg's "Duration: 00:01:23.45" banner. 秒位的小数
// 可选 —— ffmpeg 对某些容器只打整数秒（`Duration: 00:01:23`），按必须带小数
// 写就会整条 banner 失配，成品时长校验于是静默跳过（finish.go 的成品探测与
// run.go 的 verify 读的是同一行，两边共用这一条）。
var reFFDuration = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+(?:\.\d+)?)`)

// verify reads the real duration of the finished file and compares it with
// what the probe promised. yt-dlp can exit 0 after a truncated segment, and
// without this check the first sign of trouble is a broken file at edit time.
//
// Returns (verified, deltaSeconds, note). An empty note means the check could
// not be performed, which is not the same as failing it.
func (e *Engine) verify(id, dest string, s config.Settings) (bool, float64, string) {
	e.mu.Lock()
	want := 0.0
	if t := e.tasks[id]; t != nil {
		want = t.Meta.DurationSec
	}
	e.mu.Unlock()
	if want <= 0 {
		return false, 0, ""
	}
	exe := config.FfmpegExe(s)
	// 起进程→Hide→合流 buffer→25s 超时这串与 finish.go 的 runFFmpeg 是同一件事，
	// 复用它。Duration 行是 ASCII，DecodeText 对它无操作；错误照旧丢弃 —— 行为等价。
	out, _ := runFFmpeg(exe, 25*time.Second, "-i", dest)
	m := reFFDuration.FindStringSubmatch(out)
	if m == nil {
		return false, 0, ""
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec, _ := strconv.ParseFloat(m[3], 64)
	got := float64(h*3600+mi*60) + sec
	delta := math.Abs(got - want)
	// 5% 或 10 秒，取更宽松的一个 —— 不同容器的时间戳精度不一样。
	verified := delta <= math.Max(10, want*0.05)
	if verified {
		return true, round1(delta), "时长校验通过"
	}
	return false, round1(delta),
		fmt.Sprintf("成品时长对不上：清单报 %.1f 秒，文件实测 %.1f 秒，差 %.1f 秒", want, got, delta)
}

// freePath returns a path in dir that does not exist yet, following the app's
// " (2)", " (3)" suffix convention. Both the normal completion rename and the
// stop-and-save salvage go through it: a second recording of the same live
// stream produces the same title and id, and a plain rename would silently
// replace the first one.
func freePath(dir, want, ext string) string {
	target := filepath.Join(dir, want)
	stem := strings.TrimSuffix(filepath.Base(want), filepath.Ext(want))
	for n := 2; ; n++ {
		if _, err := os.Stat(target); err != nil {
			return target
		}
		target = filepath.Join(dir, fmt.Sprintf("%s (%d).%s", stem, n, ext))
	}
}

func (e *Engine) finalizeName(id, dest string, s config.Settings) string {
	st, err := os.Stat(dest)
	if err != nil || st.IsDir() {
		return dest
	}
	dir := filepath.Dir(dest)
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(dest), "."))
	if ext == "" {
		ext = "mp4"
	}
	base := filepath.Base(dest)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	partSrc := stem

	e.mu.Lock()
	title := ""
	extID := ""
	creator := ""
	live := false
	if t := e.tasks[id]; t != nil {
		title = t.Meta.Title
		extID = t.Meta.ExternalID
		live = t.Meta.Live
		creator = t.Meta.Creator
	}
	e.mu.Unlock()

	if extID == "" {
		if x, rest, ok := naming.ExtractTrailingID(stem); ok {
			extID, stem = x, rest
			e.update(id, func(t *Task) { t.Meta.ExternalID = x })
		}
	}
	if title == "" {
		title = stem
	}
	if extID == "" {
		extID = id
	}
	// 叶子名不再带 [id]：一条目一文件夹之后，id 在目录名上，文件就叫 标题(-pN)。
	// 直播按"主播-标题"（10-30 用户定）。
	// 直播必须把片号续上 —— 否则 p1 会被改名成不带片号的 标题.mp4，下一段就数不出
	// 自己是第几段，切口处的文件也会互相顶掉。
	want := naming.BuildFilename(liveDisplayName(live, creator, title), "", ext, dir)
	if live {
		n := partOf(partSrc)
		if n == 0 {
			n = 1
		}
		want = withPart(want, n)
	}
	target := filepath.Join(dir, want)
	if target == dest || strings.EqualFold(target, dest) {
		return dest
	}
	target = freePath(dir, want, ext)
	if err := os.Rename(dest, target); err != nil {
		return dest
	}
	// 附属件不跟着改名：信息件/字幕本来就该被删掉（见 dropSidecars），图片留给
	// ensureCover 按主干认回来（改名前那张旧封面就是它的第二图源，10-30 补）。
	return target
}

// sidecarSuffixes 是下载顺手写出来、但成品里已经有一份的附属件。`.info.json`
// 现在已经不再生成（yt-dlp.conf 里去掉了 --write-info-json），列在这里是为了清掉
// 更早几次的残留。容器类后缀（.m4a/.webm/.flv）故意不列 —— 那是可能装着独有素材
// 的东西，不是附属件。
//
// 图片后缀 10-30 从这里**移出去了**：素材口径改成「成品 mp4 + 封面 jpg」，封面归
// ensureCover 一家管（图源优先、没有源可取时改名顶上、多余的清掉）。这里再抢一次
// 删除，等于把盘上唯一那张封面先删掉、再赌网络能不能重取。
var sidecarSuffixes = []string{".info.json"}

// subtitleSuffixes 是字幕的外挂形态。
var subtitleSuffixes = []string{".vtt", ".srt", ".ass", ".ssa", ".ttml"}

// dropSidecars 删掉这条成品名下的附属件，素材夹里最终只留成品。
//
// 判据是**主干之后那一截必须正好等于某个附属件后缀**，不是"前缀看着像"就删：
// 这样 `标题.mp4` 绝不会因为旁边有个 `标题 [abc].jpg` 或 `标题-p2.mp4` 而被牵连。
// 和碎片清理同一条铁律 —— 只碰本任务自己宣告过的输出名（缺陷#19/#52 同族）。
//
// 字幕只在"确实内嵌进成品"时才删（EmbedSubs 开着）；只写外挂而不内嵌时，那是
// 唯一的字幕副本，删掉等于把用户要的东西扔了。
func dropSidecars(dest string, keepSubtitles bool) int {
	dir := filepath.Dir(dest)
	self := filepath.Base(dest)
	base := strings.TrimSuffix(self, filepath.Ext(self))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	dropped := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if strings.EqualFold(name, self) || !strings.HasPrefix(name, base) {
			continue
		}
		rest := strings.ToLower(name[len(base):])
		kill := false
		for _, s := range sidecarSuffixes {
			if rest == s {
				kill = true
				break
			}
		}
		if !kill && !keepSubtitles {
			for _, s := range subtitleSuffixes {
				if rest == s {
					kill = true
					break
				}
			}
		}
		if !kill {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err == nil {
			dropped++
		}
	}
	return dropped
}
