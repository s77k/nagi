package engine

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"nagi/internal/config"
	"nagi/internal/proc"
	"nagi/internal/ytdlp"
)

// child 是一条已经跑起来的子进程加它那根读得到的输出管道。
//
// 为什么要有这个类型：yt-dlp 通路（spawn）和 ffmpeg 直下通路（spawnFFmpeg）
// 以前各写一份"起进程 → 合流 → 登记 → 读行 → 收尾"，两边逐字一样的部分有 50 行。
// 一样的部分里最要命的是 **登记和摘除必须成对**：e.procs 漏登记，「结束并保存」
// 就找不到进程、只能等它自己退出；漏摘除，重开同一个 id 会把上次的进程指针盖掉。
// 这类配对最不该靠人记得抄两遍。
//
// 两份实现的差异都留在调用方：环境变量（yt-dlp 要 Python 那套编码）、tail 上限
// （yt-dlp 400 行、ffmpeg 300 行）、哪些行进日志（ffmpeg 的 key=value 是进度原料
// 不是日志）、以及逐行解析器。
type child struct {
	cmd *exec.Cmd
	pr  *os.File
}

// startChild 起进程并把 stdout/stderr 合成一根管道，成功即登记进 e.procs。
// env 由调用方给：两条通路取环境的方式不同（见 ChildEnvFor 与 ChildEnv 的差别）。
func (e *Engine) startChild(id string, args []string, env []string) (*child, error) {
	if len(args) == 0 {
		return nil, errors.New("空命令")
	}
	// 已经按了停止（取消 / 结束并保存）就别再起进程了。runTask 认领任务之后、
	// 组装命令、开进程之间有一段没有进程可杀的窗口（e.procs 里还没有它），
	// 停止信号落在这段里时，以前照样会把 ffmpeg 拉起来 —— 界面写着「已停止」，
	// 进程却要等它打出第一行才被 killTree 收掉；直播卡住不开流时能白录很久。
	// 闸放在这里而不是两条通路各写一次：spawn 与 spawnFFmpeg 都要经过它。
	if e.isCancelled(id) || e.isFinishing(id) {
		return nil, errors.New("已停止，不再启动新进程")
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = config.Root
	cmd.Env = env
	proc.Hide(cmd)
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		return nil, err
	}
	// 父进程这边必须立刻关掉写端，否则 ReadString 永远等不到 EOF。
	pw.Close()
	e.mu.Lock()
	e.procs[id] = cmd
	e.mu.Unlock()
	e.markSpawned(id)
	return &child{cmd: cmd, pr: pr}, nil
}

// pumpChild 读干这根管道，逐行交给 handle，返回期间攒下的日志尾。
//
// keep 决定这一行进不进日志；返回 false 的行照样交给 handle —— 分轨直播的
// out_time_ms 正是靠"不进日志但被解析"活着的。管道读到尽头或用户按了停止才返回；
// 返回后 pr 已关闭，cmd 还没 Wait。
func (e *Engine) pumpChild(id string, c *child, tailCap int, keep func(string) bool, handle func(string)) []string {
	var tail []string
	reader := bufio.NewReaderSize(c.pr, 1<<20)
	stopped := false
	for !stopped {
		chunk, readErr := reader.ReadString('\n')
		// ffmpeg and yt-dlp both redraw their progress line with carriage
		// returns, so one "\n"-delimited read can carry a dozen updates. Taking
		// the whole chunk meant parsing the *oldest* time= in it and showing a
		// clock that lagged further behind the recording with every second.
		for _, seg := range strings.Split(strings.TrimRight(chunk, "\r\n"), "\r") {
			seg = strings.TrimRight(seg, " ")
			if seg == "" {
				continue
			}
			seg = proc.DecodeText(seg)
			if keep(seg) {
				tail = append(tail, seg)
				if len(tail) > tailCap {
					tail = tail[len(tail)-tailCap:]
				}
			}
			if e.isCancelled(id) || e.isFinishing(id) {
				killTree(c.cmd)
				stopped = true
				break
			}
			handle(seg)
			e.setLog(id, tailLast(tail, 60))
		}
		if readErr != nil {
			break
		}
	}
	c.pr.Close()
	return tail
}

// waitChild 等进程退出并摘除登记。返回值是退出码，取不到按 127 算（与合并前两份
// 实现一致：不是 ExitError 的失败一律 127，那是"命令没法执行"的那个约定数）。
func (e *Engine) waitChild(id string, c *child) int {
	rc := 0
	if err := c.cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else {
			rc = 127
		}
	}
	e.mu.Lock()
	delete(e.procs, id)
	e.mu.Unlock()
	return rc
}

func (e *Engine) spawn(id string, args []string, s config.Settings) (int, []string, []string, []string) {
	// 用 errLines 而不是 errors：这是"错误日志行"的字符串切片，不是 error 值；
	// 同文件上方还 import 了 errors 包（startChild 用 errors.New），同名会在
	// 作用域内把包遮掉，写错一个字就得到费解的 "errors.New undefined"。
	var errLines, tail, current []string
	// 环境跟**选路后**的出口：境内直连时若用 ChildEnvFor(原始 settings)，会把
	// 配置代理注入环境，yt-dlp 本体被 --proxy "" 压住，但它拉起的 ffmpeg 子进程
	// 照读 http_proxy；宿主的 NO_PROXY 还可能让注入的代理被绕开（与 gallery-dl
	// 直连剥环境同族，11-17 事故的残余面，12-11 注释对齐实现）。
	scoped := s
	if t := e.TaskByID(id); t != nil {
		scoped = ytdlp.Resolved(s, t.URL)
	}
	c, err := e.startChild(id, args, config.ChildEnvFor(scoped))
	if err != nil {
		return 127, []string{err.Error()}, nil, nil
	}
	tail = e.pumpChild(id, c, 400, func(string) bool { return true }, func(seg string) {
		e.parseLine(id, seg, &current, &errLines)
	})
	return e.waitChild(id, c), errLines, tail, current
}

func (e *Engine) parseLine(id, line string, current *[]string, errLines *[]string) {
	if strings.HasPrefix(line, "ERROR:") || strings.Contains(line, "[download] ERROR") {
		*errLines = append(*errLines, line)
	}
	if m := reFmtCount.FindStringSubmatch(line); m != nil {
		n, _ := strconv.Atoi(m[1])
		e.update(id, func(t *Task) {
			t.FmtTotal = n
			t.FmtIndex = 0
			t.bytesBase = 0
		})
		e.setStage(id, "open")
		return
	}
	if m := rePct.FindStringSubmatch(line); m != nil {
		v, _ := strconv.ParseFloat(m[1], 64)
		e.setStage(id, "download")
		e.markFirstByte(id)
		e.update(id, func(t *Task) {
			t.LastProgress = nowF()
			t.Progress = overall(t, v/100)
			t.Stage = dlStage(t)
			if sp := reSpeed.FindStringSubmatch(line); sp != nil {
				t.Speed = strings.TrimSpace(sp[1]) + "/s"
			}
			if eta := reETA.FindStringSubmatch(line); eta != nil {
				t.ETA = eta[1]
			}
			if of := reOfSize.FindStringSubmatch(line); of != nil {
				size, _ := strconv.ParseFloat(of[1], 64)
				t.BytesDone = t.bytesBase + int64(size*sizeMultiplier(of[2])*v/100)
			}
		})
		return
	}
	if m := reLiveDl.FindStringSubmatch(line); m != nil {
		// 直播的进度行没有分母：字节数和已录时钟都来自这一句。以前它谁都不匹配，
		// 卡片上「已录 X 分 Y 秒 · Z MB」整块空着，只有标题在（10-30 用户报 B 站直播）。
		e.setStage(id, "download")
		e.markFirstByte(id)
		e.update(id, func(t *Task) {
			t.LastProgress = nowF()
			size, _ := strconv.ParseFloat(m[1], 64)
			t.BytesDone = t.bytesBase + int64(size*sizeMultiplier(m[2]))
			t.RecordedSec = clockSecs(m[3], m[4], m[5])
			// 有终点的回放（X Space 回放等）带着总时长，已录时钟就是真进度；
			// 还在播的直播 DurationSec=0，进度保持不动，不造百分比。
			if t.Meta.DurationSec > 0 {
				t.Progress = round1(math.Min(100, t.RecordedSec/t.Meta.DurationSec*100))
			}
			t.Stage = dlStage(t)
			if sp := reSpeed.FindStringSubmatch(line); sp != nil {
				t.Speed = strings.TrimSpace(sp[1]) + "/s"
			}
		})
		return
	}
	if m := reFFTime.FindStringSubmatch(line); m != nil {
		e.mu.Lock()
		t := e.tasks[id]
		total := 0.0
		cur := 0.0
		last := 0.0
		if t != nil {
			total = t.Meta.DurationSec
			cur = t.Progress
			last = t.ffTS
		}
		e.mu.Unlock()
		secs := clockSecs(m[1], m[2], m[3])
		pct := cur
		if total > 0 {
			pct = overallFor(id, e, secs/total)
		}
		now := nowF()
		// ⚠ 直播没有总时长（DurationSec 常为 0 → total=0），上面那条
		// 「进度变化不到 0.4% 就跳过」的节流因此**整条失效** —— 每来一个
		// time= 行都要 setStage + 写盘 + 推两次事件，一场直播几万行，等于
		// 一直在全速刷状态。所以 total=0 时退化成纯按时间节流（2 秒一次）。
		if total > 0 {
			if math.Abs(pct-cur) < 0.4 && now-last < 2.0 {
				return
			}
		} else if now-last < 2.0 {
			return
		}
		e.setStage(id, "download")
		e.markFirstByte(id)
		e.update(id, func(t *Task) {
			t.ffTS = now
			t.Progress = pct
			t.RecordedSec = secs
			t.Stage = dlStage(t)
			if m := reFFSize.FindStringSubmatch(line); m != nil {
				size, _ := strconv.ParseFloat(m[1], 64)
				t.BytesDone = int64(size * sizeMultiplier(m[2]))
			}
			if sp := reFFSpeed.FindStringSubmatch(line); sp != nil {
				v, _ := strconv.ParseFloat(sp[1], 64)
				t.Speed = fmt.Sprintf("%.1fx 实时", v)
			}
		})
		return
	}
	if m := reDest.FindStringSubmatch(line); m != nil {
		dest := strings.TrimSpace(m[1])
		*current = append(*current, dest)
		// 记在任务上，清理时才用得着（#5 的范围就来自这份名单）。
		e.noteProduced(id, dest)
		e.markDest(id)
		e.setStage(id, "download")
		e.update(id, func(t *Task) {
			// 上一条轨已经下完；把它封进基数，下一条轨从 0 重新累加。
			t.bytesBase = t.BytesDone
			t.FmtIndex = max(0, len(*current)-1)
			t.Stage = dlStage(t)
		})
		return
	}
	if m := reMerge.FindStringSubmatch(line); m != nil {
		dest := strings.TrimSpace(m[1])
		*current = append(*current, dest)
		e.noteProduced(id, dest)
		e.setStage(id, "merge")
		e.update(id, func(t *Task) {
			t.Stage = "合并中"
			t.Progress = overall(t, 1.0)
		})
		return
	}
	if strings.Contains(line, "[ExtractAudio]") || strings.Contains(line, "Done merging") ||
		strings.Contains(line, "[FixupM4a]") {
		e.setStage(id, "merge")
		return
	}
	if m := rePlaylist.FindStringSubmatch(line); m != nil {
		e.update(id, func(t *Task) { t.Stage = "播放列表 " + m[2] + "/" + m[3] })
		return
	}
	if reDone.MatchString(line) {
		e.update(id, func(t *Task) {
			t.skipped = true
			if m := reSkipID.FindStringSubmatch(line); m != nil && t.Meta.ExternalID == "" {
				t.Meta.ExternalID = m[1]
			}
			t.Progress = 100
			t.Stage = "已下载过"
		})
	}
}

func overall(t *Task, frac float64) float64 {
	total := max(1, t.FmtTotal)
	index := min(total-1, t.FmtIndex)
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	return round1((float64(index) + frac) / float64(total) * 100)
}

func overallFor(id string, e *Engine, frac float64) float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t := e.tasks[id]; t != nil {
		return overall(t, frac)
	}
	return 0
}

func dlStage(t *Task) string {
	// A live capture has no total, so calling it "下载中" invites a percentage
	// that can never appear. Naming the activity is what makes the row readable.
	if t.Meta.Live {
		return "录制中"
	}
	total := max(1, t.FmtTotal)
	if total > 1 {
		return fmt.Sprintf("下载中 %d/%d", t.FmtIndex+1, total)
	}
	return "下载中"
}
