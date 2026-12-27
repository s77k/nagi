package envcheck

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/guard"
)

// 冷启动加速（§7.2）：起一次 yt-dlp / ffmpeg / bgutil-pot 各要几百毫秒，而它们的
// 答案只在「二进制被换掉」时才会变。所以把这三项连同它们的指纹落盘到
// data/env.json，下次进程一起来就直接回，不必再起子进程。
//
// 反过来，下面这些**必须每次现查**，缓存它们等于骗用户：
//   - 出口（代理通不通、egress 是谁）：会变，而且是拦截诊断的关键；
//   - 8 站 cookie 有效性：会过期，缓存它等于说"cookie 还在"；
//   - 磁盘余量：本来就便宜。
//
// 只有"版本 / 路径 / 边车布局"这类只在换 exe 时才变的项才允许落盘。
const cacheVersion = 2 // 旧版可能缓存了非实际使用的 FFmpeg 版本。

// envSnapshot 是落盘结构。Fingerprint 变了就整份作废，不做逐项比对 ——
// 半新的缓存比没有缓存更难排查。
type envSnapshot struct {
	Version     int    `json:"version"`
	Fingerprint string `json:"fingerprint"`
	Items       []Item `json:"items"`
}

// binPaths 列出决定"版本类"结论的那些可执行文件。yt-dlp 与 ffmpeg 都可能被
// 设置里的手填路径改写，所以取的是解析后的结果而不是写死的 bin/ 路径。
func binPaths(s config.Settings) []string {
	out := []string{}
	if cmd := config.YtdlpCmd(s); len(cmd) > 0 {
		out = append(out, cmd[0])
	}
	out = append(out, config.FfmpegCandidates(s)...)
	if exe := config.PotExe(); exe != "" {
		out = append(out, exe)
	}
	return out
}

// statSig 用 size + mtime 做指纹。换掉一个 exe 这两项必变其一；不读内容是因为
// 每次启动去 md5 几十 MB 反而比直接问 `--version` 还慢。
func statSig(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d/%d", st.Size(), st.ModTime().Unix())
}

// fingerprint 把"这些检查的答案会不会变"压成一个字符串。除了二进制本身，
// 影响结论的设置项也要进来 —— 否则用户改了 ffmpeg 路径却拿到旧缓存。
func fingerprint(s config.Settings) string {
	var b strings.Builder
	fmt.Fprintf(&b, "v%d\n", cacheVersion)
	for _, p := range binPaths(s) {
		fmt.Fprintf(&b, "%s|%s\n", p, statSig(p))
	}
	// 插件目录的可判定性只看这层结构在不在，所以记它的结论而不是逐个文件。
	fmt.Fprintf(&b, "plug=%s\n", config.PotPluginDir())
	fmt.Fprintf(&b, "po_token=%t\n", s.PoToken)
	fmt.Fprintf(&b, "ytdlp_cmd=%s\n", strings.Join(s.YtdlpCmd, " "))
	fmt.Fprintf(&b, "ffmpeg_path=%s\n", s.FfmpegPath)
	return b.String()
}

// loadCache 返回与当前指纹一致的落盘结果。文件坏了、版本不对、指纹变了，
// 一律当作没有缓存 —— 静默用坏数据比慢半秒糟得多。
func loadCache(s config.Settings) (envSnapshot, bool) {
	raw, err := os.ReadFile(config.EnvFile())
	if err != nil {
		return envSnapshot{}, false
	}
	var snap envSnapshot
	if json.Unmarshal(raw, &snap) != nil {
		return envSnapshot{}, false
	}
	if snap.Version != cacheVersion || len(snap.Items) == 0 {
		return envSnapshot{}, false
	}
	if snap.Fingerprint != fingerprint(s) {
		return envSnapshot{}, false
	}
	return snap, true
}

func saveCache(s config.Settings, items []Item) {
	snap := envSnapshot{
		Version:     cacheVersion,
		Fingerprint: fingerprint(s),
		Items:       items,
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}
	// 原子写：写到一半被关掉不会留下半个 env.json。写失败无所谓，
	// 最坏结果只是下次冷启动再起一次子进程。
	_ = config.WriteFileAtomic(config.EnvFile(), raw, 0o600)
}

// sameItems 只比用户看得见的字段。Detail 里带着路径与版本，够用了。
func sameItems(a, b []Item) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Status != b[i].Status ||
			a[i].Version != b[i].Version || a[i].Detail != b[i].Detail {
			return false
		}
	}
	return true
}

// reverify 的并发闸：冷启动时可能连着来好几个 /api/env，别为同一件事起好几轮
// 子进程。ResetCache 会放开它，这样"强制重查"永远能真的重查。
var (
	rvMu      sync.Mutex
	rvRunning bool
)

// reverifyHook 是测试缝：nil 时按线上行为丢到后台跑。测试里换成同步跑（才能
// 断言"重验后文件被改写"）或直接丢掉（才能数清首屏到底起了几个子进程）。
var reverifyHook func(func())

// maybeReverify 在后台重跑一遍版本类检查。指纹一致时答案几乎不会变，但 PATH 上
// 新装了 ffmpeg、或 exe 被替换而 size+mtime 恰好没变时它会变 —— 所以还是要查，
// 只是不让它挡着首屏。查出来不一样才落盘并作废聚合缓存。
func maybeReverify(s config.Settings, served envSnapshot) {
	work := func() { reverify(s, served) }
	if reverifyHook != nil {
		reverifyHook(work)
		return
	}
	rvMu.Lock()
	if rvRunning {
		rvMu.Unlock()
		return
	}
	rvRunning = true
	rvMu.Unlock()

	guard.Go("环境复检", func() {
		defer func() {
			rvMu.Lock()
			rvRunning = false
			rvMu.Unlock()
		}()
		work()
	})
}

func reverify(s config.Settings, served envSnapshot) {
	got := slowItems(s)
	if sameItems(got, served.Items) {
		return
	}
	saveCache(s, got)
	mu.Lock()
	agg, aggTS = nil, time.Time{}
	mu.Unlock()
}
