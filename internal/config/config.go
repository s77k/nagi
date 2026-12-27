// Package config keeps every path relative to the folder that holds the exe so
// the whole directory stays portable.
package config

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"nagi/internal/proc"
)

// Root is the portable project root (folder containing the executable).
var Root = computeRoot()

// SetRoot is used by tests to sandbox all file writes.
func SetRoot(p string) { Root = p }

func computeRoot() string {
	if p := os.Getenv("NAGI_ROOT"); p != "" {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		low := strings.ToLower(dir)
		if !strings.Contains(low, "go-build") && !strings.Contains(low, "\\temp\\") {
			return dir
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// Paths derived from Root.
func DataDir() string    { return filepath.Join(Root, "data") }
func CookiesDir() string { return filepath.Join(DataDir(), "cookies") }
func ProfileDir() string { return filepath.Join(DataDir(), "browser-profile") }

// WebviewDir 是独立窗口（Wails / WebView2）自己的用户数据根。main.go 把它交给
// webview.Options.DataPath，两边必须同一个算法 —— 各写一遍的话，清理找的地方和
// 窗口真正在写的地方就不是同一个（11-03 实测那一层 134 MB）。
func WebviewDir() string { return filepath.Join(DataDir(), "webview") }

// WebviewProfileDir 是 WebView2 在它下面自己建的 EBWebView 那一层，
// 缓存类目录（Default/Cache、GrShaderCache…）都在这里面。
func WebviewProfileDir() string       { return filepath.Join(WebviewDir(), "EBWebView") }
func ProvenanceDir() string           { return filepath.Join(DataDir(), "provenance") }
func ProvenanceFile(id string) string { return filepath.Join(ProvenanceDir(), id+".json") }
func ThumbDir() string                { return filepath.Join(DataDir(), "thumbs") }

// ThumbFileFor 是一封地址在缩略图缓存里的落盘路径。键算法只有这一份：
// 界面（`/api/thumb`）与引擎补静帧画面时找的是同一个文件，各自算一份迟早对不上。
func ThumbFileFor(rawurl string) string {
	sum := sha1.Sum([]byte(rawurl))
	return filepath.Join(ThumbDir(), hex.EncodeToString(sum[:])+".jpg")
}

// ImageScanDir holds picture-picker preview caches, one folder per scan, so a
// finished run can drop its previews in a single step instead of leaking them.
func ImageScanDir() string             { return filepath.Join(DataDir(), "imgscan") }
func ScanSessionDir(sid string) string { return filepath.Join(ImageScanDir(), sid) }
func TmpDir() string                   { return filepath.Join(DataDir(), "tmp") }

// CacheDir 是第三方工具自己的缓存该待的地方。bgutil PO 边车没有"缓存目录"这个
// 命令行开关（`bgutil-pot --help` 里只有 --bypass-cache），但它认 XDG_CACHE_HOME；
// 不管的话它把设备指纹写进 ~\.cache\bgutil-ytdlp-pot-provider\cache.json ——
// 那是"整个文件夹拷走"拷不走、也不该跟着走的东西。
func CacheDir() string      { return filepath.Join(DataDir(), "cache") }
func LogDir() string        { return filepath.Join(Root, "logs") }
func SettingsFile() string  { return filepath.Join(DataDir(), "settings.json") }
func TasksFile() string     { return filepath.Join(DataDir(), "tasks.json") }
func ArchiveFile() string   { return filepath.Join(DataDir(), "archive.txt") }
func PotSkipFile() string   { return filepath.Join(DataDir(), "pot_skip.json") }
func EnvFile() string       { return filepath.Join(DataDir(), "env.json") }
func YtdlpConf() string     { return filepath.Join(Root, "yt-dlp.conf") }
func YtdlpCacheDir() string { return filepath.Join(Root, "bin", "yt-dlp", "cache") }

// DefaultNameTemplate is the built-in **leaf** template. Since 一条目一文件夹,
// the video id no longer belongs in the file name: it lives in the item folder
// (标题 [id]/), where the six "[id]" matchers still find it — they now match on
// the whole path. The archive is unaffected by the file name anyway: yt-dlp
// writes "<extractor> <video id>" lines, not paths.
//
// Live recordings get a part number inserted before the extension (标题-p1.mp4)
// by the engine; the template itself stays the same for every category.
const DefaultNameTemplate = "%(title).80s.%(ext)s"

// Settings mirrors data/settings.json. Field names and defaults match the
// Python implementation one-for-one.
type Settings struct {
	Proxy           string   `json:"proxy"`
	AutoProxy       bool     `json:"auto_proxy"`
	FfmpegProxy     string   `json:"ffmpeg_proxy"`
	BrowserFallback string   `json:"browser_fallback"`
	OutputDir       string   `json:"output_dir"`
	CookieMode      string   `json:"cookie_mode"`
	Concurrent      int      `json:"concurrent"`
	YtdlpCmd        []string `json:"ytdlp_cmd"`
	FfmpegPath      string   `json:"ffmpeg_path"`
	// 绑定地址没有可配字段：硬约束钉死 127.0.0.1（§2 #1，不对外开端口），
	// Port 是唯一的网络可配项。旧 settings.json 里的 "host" 键会被静默忽略。
	Port int `json:"port"`

	// NameTemplate is a yt-dlp -o template (file part only, no directory).
	NameTemplate string `json:"name_template"`
	// RetryLimit caps --retries/--fragment-retries. Blank means "do not pass the
	// flag"; a number bounds how long a doomed link can hold a worker before it
	// is reported as failed. "infinite" is folded onto MaxRetryLimit rather than
	// reaching the command line (see SanitizeRetries).
	RetryLimit string `json:"retry_limit"`
	// AutoRetry is how many whole attempts a failed task gets before it is
	// given up on. 0 disables it; the retry button always works by hand.
	AutoRetry int `json:"auto_retry"`
	// LimitRate is passed to --limit-rate ("" = unlimited).
	LimitRate string `json:"limit_rate"`
	// LiveSplitMin 是直播自动切片的分钟数：录满就自动"保存这一段 + 开下一段"，
	// 落盘成 标题-p1.mp4 / 标题-p2.mp4。0 = 关（默认）。
	//
	// 他明确说**不设下限**。代价要认：每多一片就多付一次解析（B站实测 3.6 秒、
	// YouTube 2.4–6.7 秒）+ 一次转封装，切口处约 5–25 秒不在录。
	LiveSplitMin int `json:"live_split_min"`
	// DiskBudgetGB 是"这个项目文件夹 + 下载目录一共允许吃掉多少 GB"，顶栏那颗空间
	// 胶囊按它算：剩余不足 5 GB 变红。0 = 不显示胶囊。默认 20。
	DiskBudgetGB int `json:"disk_budget_gb"`
	// AfterFinish is what happens once the queue drains: none, sleep or
	// shutdown.
	AfterFinish string `json:"after_finish"`
	// AutoCleanTemp wipes .part/.ytdl/leftover fragments when a task ends
	// (cancelled, failed or the app quitting).
	AutoCleanTemp bool `json:"auto_clean_temp"`
	// Sidecar switches mirror yt-dlp's embed/write flags so the UI can offer
	// them without hand-editing the config.
	WriteSubs     bool   `json:"write_subs"`
	AutoSubs      bool   `json:"auto_subs"`
	EmbedSubs     bool   `json:"embed_subs"`
	EmbedThumb    bool   `json:"embed_thumbnail"`
	EmbedMeta     bool   `json:"embed_metadata"`
	EmbedChapters bool   `json:"embed_chapters"`
	SubLangs      string `json:"sub_langs"`
	// PoToken turns the bundled PO-token helper on for YouTube. It is the only
	// thing that can talk a flagged datacentre IP past "Sign in to confirm
	// you're not a bot", at the cost of a few extra seconds per parse.
	PoToken bool `json:"po_token"`
}

// afterFinishAllowed 队列排空后允许的动作。
// ⚠ 没有 "quit"：11-01 删掉了。他说的很实在 —— 前后台一体，录完一批就把程序
// 退掉，接着还想录别的还得手动重启一遍，得不偿失。真要结束，点 × 就行。
var afterFinishAllowed = map[string]bool{
	"none": true, "sleep": true, "shutdown": true,
}

// DefaultSubLangs lists the mainstream languages most people want. It is only
// a filter: yt-dlp can hand back a subtitle language only if the uploader
// supplied it (or the site exposes an auto-generated track for it). Checking a
// language here does not make one appear out of thin air.
const DefaultSubLangs = "zh-Hans,zh-Hant,ja,en,ko"

// DefaultDiskBudgetGB 是"项目 + 下载目录"的空间预算默认值（GB）。给默认值是因为
// 没设预算的时候，人对自己的素材库会吃多少完全没有感觉 —— 顶栏那颗胶囊就是要把它
// 变成一个能看见的数。填 0 就回到"不显示"。
const DefaultDiskBudgetGB = 20

// Defaults returns the baseline settings.
func Defaults() Settings {
	return Settings{
		Proxy:           "", // 默认不预设：由 auto_proxy 自动探测，需要固定出口时在设置页手填
		AutoProxy:       true,
		BrowserFallback: "on",
		OutputDir:       "media",
		CookieMode:      "file",
		Concurrent:      2,
		YtdlpCmd:        []string{},
		Port:            8765,

		NameTemplate:  DefaultNameTemplate,
		RetryLimit:    "20",
		AutoRetry:     1,
		LimitRate:     "",
		LiveSplitMin:  0,
		DiskBudgetGB:  DefaultDiskBudgetGB,
		AfterFinish:   "none",
		AutoCleanTemp: true,
		WriteSubs:     false,
		AutoSubs:      false,
		EmbedSubs:     false,
		EmbedThumb:    true,
		EmbedMeta:     true,
		EmbedChapters: true,
		SubLangs:      DefaultSubLangs,
		PoToken:       true,
	}
}

// EnsureDirs creates the writable skeleton.
func EnsureDirs() {
	for _, d := range []string{DataDir(), CookiesDir(), ProfileDir(), ProvenanceDir(), ThumbDir(), ImageScanDir(), CacheDir(), LogDir()} {
		_ = os.MkdirAll(d, 0o755)
	}
}

// writeMu serialises the JSON ledgers this package owns. Two writers on one
// path is how a settings file ends up as the concatenation of two documents.
var writeMu sync.Mutex

// WriteFileAtomic writes through a sibling temp file and renames it over the
// target. os.WriteFile truncates first, so a crash (or a second goroutine) in
// that window leaves a 0-byte or half-written file — and every reader below
// treats an unparseable file as "no data", which is how a whole ledger gets
// silently replaced by defaults.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	// 落盘再 rename：不 Sync 的话断电可能留下 0 字节台账/设置，原子写就白了。
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, perm); err != nil && !os.IsNotExist(err) {
		// Windows 上 chmod 只是改只读位，失败不值得为此放弃整次写入。
		log.Printf("设置文件权限设置失败（%s）：%v", name, err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// WriteWhole is WriteFileAtomic for files another process may still be holding
// open. data/archive.txt is exactly that: yt-dlp keeps it open in append mode
// for the whole download, and Windows then refuses the replace ("Access is
// denied"). Failing there would mean a ledger line can never be dropped, so a
// few tries at the clean path are followed by an in-place rewrite rather than
// by giving up.
func WriteWhole(path string, data []byte, perm os.FileMode) error {
	var last error
	for i := 0; i < 3; i++ {
		if last = WriteFileAtomic(path, data, perm); last == nil {
			return nil
		}
		time.Sleep(80 * time.Millisecond)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("就地重写失败：%v（原子替换也失败：%v）", err, last)
	}
	if _, werr := f.Write(data); werr != nil {
		_ = f.Close()
		return werr
	}
	log.Printf("%s 被其他进程占着，已就地重写（原子替换失败：%v）", filepath.Base(path), last)
	return f.Close()
}

// Load reads settings.json over the defaults; unknown keys are ignored.
// A file that does not parse falls back to Defaults — the caller cannot see
// that, so use LoadErr when the difference matters.
func Load() Settings {
	s, err := LoadErr()
	if err != nil {
		log.Printf("设置读取失败，已按默认值运行：%v", err)
	}
	return s
}

// LoadErr is Load with the failure made visible. Swallowing the json error used
// to mean the user's proxy, output directory and concurrency vanished with no
// message at all, and the next Save would write those defaults back over the
// only copy of their real settings. On failure the unreadable file is copied
// aside so nothing is lost even if a Save does go through.
func LoadErr() (Settings, error) {
	s := Defaults()
	raw, err := os.ReadFile(SettingsFile())
	if err != nil {
		return s, nil
	}
	// **解进 Defaults() 那份，而不是先解到别的变量再整份替换**：json 只覆盖文件里
	// 出现的键，缺的键保持默认值。以前是 `var doc Settings` 解完 `s = doc`，于是
	// 老文件里没写的键全部变成零值 —— `po_token` 缺键就静默变成 false，
	// PO token 救援回合"装了但一次都没跑过"，界面上只写一句"设置里已关闭"。
	if err := json.Unmarshal(raw, &s); err != nil {
		kept := preserveDamaged(SettingsFile())
		return Defaults(), fmt.Errorf("%s 解析失败（%v），已按默认值运行；原文件保留在 %s",
			SettingsFile(), err, kept)
	}
	if s.Concurrent < 1 {
		s.Concurrent = 1
	}
	if s.Concurrent > 4 {
		s.Concurrent = 4
	}
	// Old settings files leave the newer keys absent; a present-but-blank
	// value means "reset to default" rather than "empty template".
	if strings.TrimSpace(s.NameTemplate) == "" {
		s.NameTemplate = DefaultNameTemplate
	}
	s.NameTemplate = SanitizeTemplate(s.NameTemplate)
	s.LimitRate = SanitizeRate(s.LimitRate)
	v, note := SanitizeRetries(s.RetryLimit)
	s.RetryLimit = v
	if note != "" {
		log.Printf("设置：重试次数 %v", note)
	}
	if !afterFinishAllowed[s.AfterFinish] {
		s.AfterFinish = "none"
	}
	if s.LiveSplitMin < 0 {
		s.LiveSplitMin = 0
	}
	if s.LiveSplitMin > 1440 {
		s.LiveSplitMin = 1440
	}
	if s.DiskBudgetGB < 0 {
		s.DiskBudgetGB = 0
	}
	if s.DiskBudgetGB > 100000 {
		s.DiskBudgetGB = 100000
	}
	if strings.TrimSpace(s.SubLangs) == "" {
		s.SubLangs = DefaultSubLangs
	}
	return s, nil
}

// preserveDamaged copies an unparseable file next to itself as *.bad-<stamp>
// and returns that name. It never overwrites an earlier copy, so repeated
// startups against the same broken file keep exactly one pristine original.
func preserveDamaged(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "(读取失败，无备份)"
	}
	matches, _ := filepath.Glob(path + ".bad-*")
	if len(matches) > 0 {
		return matches[0]
	}
	kept := fmt.Sprintf("%s.bad-%d", path, time.Now().Unix())
	if err := os.WriteFile(kept, raw, 0o644); err != nil {
		return "(备份失败)"
	}
	return kept
}

// Save writes the settings file with 2-space indentation, atomically.
func Save(s Settings) error {
	EnsureDirs()
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(SettingsFile(), raw, 0o644)
}

// EnsureSettingsFile puts the effective settings on disk the first time the app
// runs, and reports whether it had to create the file.
//
// 11-29 全修 P2：排查时盘上实测 data/settings.json **不存在**，程序一直按
// Defaults() 运行，界面显示的 26 个值全是默认值，用户改过什么、文档里写的
// 「26 个键」都对不上；一旦出故障就无从判断代理 / PO token 到底是开着还是
// 关着。现在启动时补齐一份，之后用户每次改动仍由 POST /api/settings 落盘。
// 只在文件确实不存在时写，绝不覆盖用户已有的配置（包括坏掉的那份，那份由
// LoadErr 保留副本并明确报错）。
func EnsureSettingsFile(s Settings) (bool, error) {
	path := SettingsFile()
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	EnsureDirs()
	if err := Save(s); err != nil {
		return false, err
	}
	return true, nil
}

// Patch is the JSON body of POST /api/settings. Pointer fields distinguish
// "absent" from "explicit empty" (empty proxy / ffmpeg_path means clear).
type Patch struct {
	Proxy           *string   `json:"proxy"`
	AutoProxy       *bool     `json:"auto_proxy"`
	BrowserFallback *string   `json:"browser_fallback"`
	OutputDir       *string   `json:"output_dir"`
	CookieMode      *string   `json:"cookie_mode"`
	Concurrent      *int      `json:"concurrent"`
	FfmpegPath      *string   `json:"ffmpeg_path"`
	YtdlpCmd        *[]string `json:"ytdlp_cmd"`

	NameTemplate  *string `json:"name_template"`
	RetryLimit    *string `json:"retry_limit"`
	AutoRetry     *int    `json:"auto_retry"`
	LimitRate     *string `json:"limit_rate"`
	LiveSplitMin  *int    `json:"live_split_min"`
	DiskBudgetGB  *int    `json:"disk_budget_gb"`
	AfterFinish   *string `json:"after_finish"`
	AutoCleanTemp *bool   `json:"auto_clean_temp"`
	WriteSubs     *bool   `json:"write_subs"`
	AutoSubs      *bool   `json:"auto_subs"`
	EmbedSubs     *bool   `json:"embed_subs"`
	EmbedThumb    *bool   `json:"embed_thumbnail"`
	EmbedMeta     *bool   `json:"embed_metadata"`
	EmbedChapters *bool   `json:"embed_chapters"`
	SubLangs      *string `json:"sub_langs"`
	PoToken       *bool   `json:"po_token"`
}

// Apply merges a patch into s.
func (p Patch) Apply(s Settings) Settings {
	if p.Proxy != nil {
		s.Proxy = strings.TrimSpace(*p.Proxy)
	}
	if p.AutoProxy != nil {
		s.AutoProxy = *p.AutoProxy
	}
	if p.BrowserFallback != nil {
		s.BrowserFallback = *p.BrowserFallback
	}
	if p.OutputDir != nil && *p.OutputDir != "" {
		s.OutputDir = *p.OutputDir
	}
	if p.CookieMode != nil {
		s.CookieMode = *p.CookieMode
	}
	if p.Concurrent != nil {
		n := *p.Concurrent
		if n < 1 {
			n = 1
		}
		if n > 4 {
			n = 4
		}
		s.Concurrent = n
	}
	if p.FfmpegPath != nil {
		s.FfmpegPath = strings.TrimSpace(*p.FfmpegPath)
	}
	if p.YtdlpCmd != nil {
		s.YtdlpCmd = *p.YtdlpCmd
	}
	if p.NameTemplate != nil {
		s.NameTemplate = SanitizeTemplate(*p.NameTemplate)
	}
	if p.RetryLimit != nil {
		v, note := SanitizeRetries(*p.RetryLimit)
		s.RetryLimit = v
		if note != "" {
			log.Printf("设置：重试次数 %v", note)
		}
	}
	if p.AutoRetry != nil {
		n := *p.AutoRetry
		if n < 0 {
			n = 0
		}
		if n > 10 {
			n = 10
		}
		s.AutoRetry = n
	}
	if p.LimitRate != nil {
		s.LimitRate = SanitizeRate(*p.LimitRate)
	}
	if p.LiveSplitMin != nil {
		n := *p.LiveSplitMin
		if n < 0 {
			n = 0
		}
		if n > 1440 {
			n = 1440
		}
		s.LiveSplitMin = n
	}
	if p.DiskBudgetGB != nil {
		n := *p.DiskBudgetGB
		if n < 0 {
			n = 0
		}
		if n > 100000 {
			n = 100000 // 超出这个数不是预算，是填错了（10 万 GB）
		}
		s.DiskBudgetGB = n
	}
	if p.AfterFinish != nil {
		v := strings.ToLower(strings.TrimSpace(*p.AfterFinish))
		if afterFinishAllowed[v] {
			s.AfterFinish = v
		}
	}
	if p.AutoCleanTemp != nil {
		s.AutoCleanTemp = *p.AutoCleanTemp
	}
	if p.WriteSubs != nil {
		s.WriteSubs = *p.WriteSubs
	}
	if p.AutoSubs != nil {
		s.AutoSubs = *p.AutoSubs
	}
	if p.EmbedSubs != nil {
		s.EmbedSubs = *p.EmbedSubs
	}
	if p.EmbedThumb != nil {
		s.EmbedThumb = *p.EmbedThumb
	}
	if p.EmbedMeta != nil {
		s.EmbedMeta = *p.EmbedMeta
	}
	if p.EmbedChapters != nil {
		s.EmbedChapters = *p.EmbedChapters
	}
	if p.SubLangs != nil {
		s.SubLangs = strings.TrimSpace(*p.SubLangs)
	}
	if p.PoToken != nil {
		s.PoToken = *p.PoToken
	}
	return s
}

// SanitizeTemplate keeps a user-supplied -o template from escaping the output
// directory: absolute paths and ".." are dropped in favour of the default.
func SanitizeTemplate(t string) string {
	t = strings.TrimSpace(t)
	if t == "" {
		return DefaultNameTemplate
	}
	if filepath.IsAbs(t) || filepath.VolumeName(t) != "" || strings.Contains(t, "..") ||
		strings.HasPrefix(t, "/") || strings.HasPrefix(t, "\\") {
		return DefaultNameTemplate
	}
	return t
}

// SanitizeRate accepts "" or digits with an optional K/M suffix. Anything else
// is discarded so a typo can never reach the yt-dlp command line. The unit is
// normalised to upper case, which is how yt-dlp documents it (50K / 4.2M) and
// how the UI hint shows it.
//
// "infinite" used to be passed through here as well, which is not a rate: it
// reached --limit-rate and made every download die on a parse error.
func SanitizeRate(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || v == "0" {
		return v
	}
	// 字符集闸不够：50kk / 1.2.3M / "." 都只含合法字符却根本不是速率，
	// 放过去就是每条下载死在 --limit-rate 解析上。形状必须是 数[.数][K|M]。
	if !rateShape.MatchString(v) {
		return ""
	}
	return strings.ToUpper(v)
}

var rateShape = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)[km]?$`)

// MaxRetryLimit caps --retries / --fragment-retries. A live recording over a
// flaky CDN genuinely needs a big number (one drop re-fetches dozens of
// fragments), but it must stay finite: with "infinite" a permanently dead link
// retries forever, and at concurrency 1 that pins the only worker — the queue
// never drains and the idle exit never fires either.
const MaxRetryLimit = 100

// SanitizeRetries normalises the retry budget and says out loud when the user's
// written value was changed. Empty means "do not pass the flag at all", which
// leaves yt-dlp.conf's own numbers in charge.
func SanitizeRetries(v string) (string, string) {
	s := strings.ToLower(strings.TrimSpace(v))
	switch s {
	case "":
		return "", ""
	case "infinite", "inf", "-1":
		return strconv.Itoa(MaxRetryLimit),
			fmt.Sprintf("infinite 会让死链永久占住工作线程，已夹到上限 %d；真要长时间重试请把并发调到 2 以上并盯着日志", MaxRetryLimit)
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return "", fmt.Sprintf("重试次数只接受 1—%d 的数字，%q 已忽略（改为不下发 --retries，走 yt-dlp 自带默认）", MaxRetryLimit, v)
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return "", fmt.Sprintf("重试次数 %q 读不出来，已忽略", v)
	}
	if n > MaxRetryLimit {
		return strconv.Itoa(MaxRetryLimit),
			fmt.Sprintf("重试次数 %d 超过上限，已夹到 %d", n, MaxRetryLimit)
	}
	return strconv.Itoa(n), ""
}

// OutputDir resolves (and creates) the download folder.
func OutputDir(s Settings) (string, error) {
	raw := strings.TrimSpace(s.OutputDir)
	if raw == "" {
		raw = "media"
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(Root, raw)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return "", err
	}
	return abs, nil
}

// Writable proves the directory accepts files (os.access is unreliable on Windows).
func Writable(dir string) bool {
	f, err := os.CreateTemp(dir, ".writecheck-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// YtdlpCmd resolves the yt-dlp invocation: explicit > bundled bin\yt-dlp.exe > PATH.
func YtdlpCmd(s Settings) []string {
	var custom []string
	for _, x := range s.YtdlpCmd {
		if strings.TrimSpace(x) != "" {
			custom = append(custom, x)
		}
	}
	if len(custom) > 0 {
		return custom
	}
	candidates := []string{
		filepath.Join(Root, "bin", "yt-dlp", "yt-dlp.exe"),
		filepath.Join(Root, "bin", "yt-dlp", "yt-dlp"),
		filepath.Join(Root, "bin", "yt-dlp.exe"),
		filepath.Join(Root, "bin", "yt-dlp"),
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return []string{p}
		}
	}
	return []string{"yt-dlp"}
}

// FfmpegCandidates lists ffmpeg executables in priority order.
func FfmpegCandidates(s Settings) []string {
	out := []string{}
	if strings.TrimSpace(s.FfmpegPath) != "" {
		out = append(out, strings.TrimSpace(s.FfmpegPath))
	}
	for _, name := range []string{"ffmpeg.exe", "ffmpeg"} {
		p := filepath.Join(Root, "bin", name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			out = append(out, p)
			break
		}
	}
	return append(out, "ffmpeg")
}

// FfmpegExe returns the first existing candidate, else the bare name.
func FfmpegExe(s Settings) string {
	for _, c := range FfmpegCandidates(s) {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return "ffmpeg"
}

// FfmpegLocation is the directory handed to yt-dlp via --ffmpeg-location.
func FfmpegLocation(s Settings) string {
	exe := FfmpegExe(s)
	if st, err := os.Stat(exe); err == nil && !st.IsDir() {
		return filepath.Dir(exe)
	}
	return ""
}

// NodeCandidates lists node executables in priority order. A copy bundled in
// bin/ comes first so YouTube signature solving works even when node is not on
// PATH (e.g. when the app was launched by double-clicking the exe); a node
// found on PATH is the fallback.
func NodeCandidates() []string {
	out := []string{}
	for _, name := range []string{"node.exe", "node"} {
		p := filepath.Join(Root, "bin", name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			out = append(out, p)
			break
		}
	}
	if p, err := exec.LookPath("node"); err == nil {
		out = append(out, p)
	}
	return out
}

// NodeExe returns the first node candidate that exists, else "" when no node is
// available at all. "" lets the caller skip --js-runtimes instead of pointing
// yt-dlp at a missing runtime.
func NodeExe(s Settings) string {
	for _, c := range NodeCandidates() {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// FfmpegProxyArgs exists because yt-dlp passes the same SOCKS proxy to ffmpeg,
// which only understands HTTP. The key must be ffmpeg_i1 so the flag lands
// before -i as an input option.
func FfmpegProxyArgs(s Settings) []string {
	httpProxy := strings.TrimSpace(s.FfmpegProxy)
	proxy := strings.TrimSpace(s.Proxy)
	if httpProxy == "" && strings.HasPrefix(proxy, "socks") {
		if i := strings.Index(proxy, "://"); i >= 0 {
			httpProxy = "http://" + proxy[i+3:]
		}
	}
	if httpProxy == "" {
		return nil
	}
	return []string{"--downloader-args", "ffmpeg_i1:-http_proxy " + httpProxy}
}

// GalleryDLExe is the bundled gallery-dl executable (bin/gallery-dl.exe).
// Empty means it is missing — the image scanner reports that directly and the
// update page can install it into this same path.
func GalleryDLExe() string {
	for _, name := range []string{"gallery-dl.exe", "gallery-dl"} {
		p := filepath.Join(Root, "bin", name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// PotExe is the bundled PO-token helper. Empty means it was not shipped, and
// callers must then pass no PO-token flags at all.
func PotExe() string {
	p := filepath.Join(Root, "bin", "bgutil-pot.exe")
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p
	}
	return ""
}

// PotPluginDir is the yt-dlp plugin folder kept inside the app folder. Putting
// it here rather than %APPDATA% is what keeps "copy the folder to another
// machine" working.
//
// yt-dlp reads the path as a container: each *subdirectory* of it is one plugin
// package, and that package must itself hold a yt_dlp_plugins folder. Handing it
// a flattened tree instead makes the loader find nothing, and it only admits
// that in --verbose output. So the shape is checked here and reported as absent
// when wrong, rather than shipping a flag that silently does nothing.
func PotPluginDir() string {
	root := filepath.Join(Root, "plugins")
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return ""
	}
	pkgs, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, pkg := range pkgs {
		if !pkg.IsDir() {
			continue
		}
		inner, err := os.Stat(filepath.Join(root, pkg.Name(), "yt_dlp_plugins"))
		if err == nil && inner.IsDir() {
			return root
		}
	}
	return ""
}

// PotArgs builds the yt-dlp switches that make the PO-token helper actually
// run, and only in rescue mode — i.e. after a plain parse came back with one
// of the codes in ytdlp.rescueApplies (bot wall, no_format, solver/token
// evidence). A failure carrying rate-limit or rotated-cookie evidence is
// excluded there, so no automatic retry is emitted for those. On a healthy IP
// everything keeps taking the fast path and none of these flags are emitted.
//
// Two details that decided the shape of this:
//
//   - --extractor-args separates *keys* with ";" and *values* inside one key
//     with ",". Writing "player_client=web,fetch_pot=always" hands
//     player_client the single value list ["web", "fetch_pot=always"]; the
//     second one is not a client, so yt-dlp logs
//     'Skipping unsupported client "fetch_pot=always"' and the flag is
//     silently dropped. That is why this helper exists instead of the args
//     being inlined.
//   - yt-dlp's default PO-token policy is "auto", which fetches a token only
//     when the chosen player client says it must. The clients it falls back to
//     (tv / visionos / ...) never ask, so a token is never minted and the
//     helper we ship is never called — the provider shows up in the debug list
//     and then does nothing. "fetch_pot=always" is what forces it.
func PotArgs(s Settings, skipWebpage bool) []string {
	if !skipWebpage || !PotAvailable(s) {
		return nil
	}
	// --extractor-args separates keys with ';' and values within one key with
	// ','. Mixing them up silently drops the flag, which is why this helper
	// exists instead of the args being inlined at the call site.
	// ⚠ 这里绝不能加回 player_skip=webpage（11-29 全修 P1）：
	// 带账号 cookies 时，跳过观看页就拿不到 Data Sync ID，yt-dlp 会报
	// "Unable to fetch GVS PO Token ... Missing required Data Sync ID"。
	// 11-29 同一出口同一链接的对照实验：带该旗标 GVS token 铸不出；
	// 去掉后 debug 日志出现 "Retrieved a gvs PO Token"。观看页不是空的，
	// 它是登录态下 Data Sync ID 的唯一来源。
	parts := []string{"player_client=web", "fetch_pot=always"}
	return []string{
		"--plugin-dirs", PotPluginDir(),
		"--extractor-args", "youtube:" + strings.Join(parts, ";"),
		"--extractor-args", "youtubepot-bgutilcli:cli_path=" + filepath.ToSlash(PotExe()),
	}
}

// PotAvailable reports whether the PO-token helper can be wired up at all.
// Both halves are needed: pointing --plugin-dirs or cli_path at something that
// is not there makes every parse wait for a provider that can never answer.
func PotAvailable(s Settings) bool {
	return s.PoToken && PotExe() != "" && PotPluginDir() != ""
}

// potProxy picks the proxy URL to hand to child processes.
//
// This used to prefer ffmpeg_proxy, on the theory that the helper only speaks
// HTTP. It does not: the CLI provider receives the proxy as "-p <url>" taken
// from yt-dlp's own --proxy, so borrowing the ffmpeg port here would mint the
// token on a different egress than the one that later presents it — a mismatch
// YouTube rejects. One egress for both, therefore.
func potProxy(s Settings) string {
	return NormalizeProxy(strings.TrimSpace(s.Proxy))
}

// NormalizeProxy adds a scheme when one is missing and fills in the default
// port a SOCKS URL is allowed to omit.
//
// 这份实现以前在 internal/proxy 与这里各存一份，而且**这里的弱化版不补 SOCKS
// 端口**：用户手填 socks5://127.0.0.1（不带端口）时，potProxy 会把这条原样交给
// bgutil 边车，报出来的错和"代理坏了"长得一模一样。循环依赖是真的（proxy 依赖
// config），所以正确的方向是把实现放到叶子包 config 里，让 proxy 来调它。
func NormalizeProxy(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	i := strings.Index(raw, "://")
	if i < 0 {
		raw = "http://" + raw
	} else {
		scheme := strings.ToLower(raw[:i])
		rest := raw[i+3:]
		if (scheme == "socks" || scheme == "socks5" || scheme == "socks5h") && noPort(rest) {
			// Keep the caller's own spelling; only the port is added.
			raw = raw[:i] + "://" + rest + ":1080"
		}
	}
	return raw
}

// noPort reports whether the host part of "host" or "host/user:pass@host" has
// no explicit port. A userinfo section may itself contain a colon, so only the
// text after the last '@' counts.
func noPort(rest string) bool {
	host := rest
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	// Bracketed IPv6 literals keep their own colons.
	if strings.HasPrefix(host, "[") {
		if j := strings.Index(host, "]"); j >= 0 {
			return len(host) == j+1
		}
	}
	return !strings.Contains(host, ":")
}

// proxyEnvVars exports the egress for spawned helpers. It is a fallback
// channel, not the main one: yt-dlp takes --proxy and forwards it to the PO
// token helper itself.
//
// The scheme decides which variables are safe to write. HTTP(S)_PROXY are read
// by Python's urllib as well, and a "socks5://" value there makes urllib choke
// — so a SOCKS egress goes into ALL_PROXY, which is the variable that is
// allowed to carry it. Both spellings are written because helpers differ in
// which one they look at.
func proxyEnvVars(s Settings) []string {
	p := potProxy(s)
	if p == "" {
		return nil
	}
	low := strings.ToLower(p)
	switch {
	case strings.HasPrefix(low, "http://"), strings.HasPrefix(low, "https://"):
		return []string{
			"HTTP_PROXY=" + p, "http_proxy=" + p,
			"HTTPS_PROXY=" + p, "https_proxy=" + p,
			"ALL_PROXY=" + p, "all_proxy=" + p,
		}
	// socks 家族全部只进 ALL_PROXY。裸 "socks://" 也算在内 —— 以前它落到 default
	// 被当成"没有代理"悄悄丢掉，于是设置了代理而子进程一个代理变量都没有。
	case strings.HasPrefix(low, "socks://"), strings.HasPrefix(low, "socks5://"),
		strings.HasPrefix(low, "socks5h://"):
		return []string{"ALL_PROXY=" + p, "all_proxy=" + p}
	case strings.HasPrefix(low, "socks4://"):
		// 明确拒绝而不是当成没配：socks4 在本程序里本来就不支持（ClientFor 也会拒），
		// 静默走直连会让人以为代理生效了。
		return nil
	default:
		// 走到这里说明出现了不认识的写法。以前直接返回 nil，排查时完全看不出来
		// "设置了代理但子进程一个代理变量都没有"，所以至少留一句话在日志里。
		log.Printf("出口写法无法识别，子进程将不带代理运行：%s", p)
		return nil
	}
}

// ChildEnv forces UTF-8 for anything that still reads Python-style env vars and
// keeps the parent environment otherwise intact.
func ChildEnv() []string {
	return ChildEnvFor(Settings{})
}

// ChildEnvFor is the environment handed to spawned downloaders. Beyond the
// shared cleanup it exports the proxy as env vars (for the PO-token helper) and
// puts bin/ on PATH so the helper is findable by its bare name.
func ChildEnvFor(s Settings) []string {
	// 代理语义是「配置了就用配置的、没配置就是真直连」：宿主的 HTTP(S)_PROXY/
	// ALL_PROXY 一律不让子进程继承——否则境内站判直连后，ffmpeg/yt-dlp 仍会
	// 被宿主残留变量塞进代理（11-17 B站 WinError 10061 事故的同族根因）。
	// 配置了代理的场景不受影响：proxyEnvVars 会按既有规则注入配置值。
	pot := PotExe() != ""
	env := make([]string, 0, len(os.Environ())+4)
	for _, kv := range os.Environ() {
		up := strings.ToUpper(kv)
		if strings.HasPrefix(up, "PYTHONIOENCODING=") || strings.HasPrefix(up, "PYTHONUTF8=") {
			continue
		}
		// 宿主 shell 常往 NODE_OPTIONS 里塞 --require 钩子或权限开关。
		// yt-dlp 拉起 node 只为解一个 n 挑战，继承这些只会让它连自己的
		// 脚本都读不了（Access to this API has been restricted）。
		if strings.HasPrefix(up, "NODE_OPTIONS=") {
			continue
		}
		// 缺陷#14：TMP/TEMP 在下面被整组换掉，宿主的旧值必须先让位。
		// 不换的话，子进程（以及 yt-dlp 内嵌的 Python）会在 %TEMP% 里建临时目录 ——
		// 有些机器上那目录被策略禁写，Python 的 mkdtemp 直接 EPERM，表现出来就是
		// "解析莫名其妙失败"，而报错里一个字都不会提临时目录。
		if strings.HasPrefix(up, "TMP=") || strings.HasPrefix(up, "TEMP=") ||
			strings.HasPrefix(up, "TMPDIR=") {
			continue
		}
		// 缺陷#14 的同族：缓存位置也在下面被整组换掉，宿主的旧值必须先让位。
		if strings.HasPrefix(up, "XDG_CACHE_HOME=") {
			continue
		}
		// 下面会按设置页的值重写，宿主的旧值必须先让位，否则盖掉新设置。
		// NO_PROXY 是 12-11 补的：宿主里残留的 NO_PROXY=* 或按域名排除项，
		// 会让刚注入的代理被 Python/urllib 悄悄绕开（表现与"代理没生效"一致）。
		// 本程序按目标域名分流是靠 Resolved/ForTarget 显式选路，不需要宿主来
		// 替我们决定哪些域名该直连。Upper 已把 no_proxy 两种拼写统一。
		if strings.HasPrefix(up, "HTTP_PROXY=") || strings.HasPrefix(up, "HTTPS_PROXY=") ||
			strings.HasPrefix(up, "ALL_PROXY=") || strings.HasPrefix(up, "NO_PROXY=") {
			continue
		}
		if pot && strings.HasPrefix(up, "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PYTHONIOENCODING=utf-8", "PYTHONUTF8=1")

	// 临时目录统一指到便携目录里 data\tmp：那是我们自己建的，一定能写。
	// 建不出来就别写这几个变量 —— 让子进程退回系统默认，总比指向一个不存在的
	// 目录强（指向不存在的 TEMP 会让 Python 直接起不来）。
	if tmp := TmpDir(); os.MkdirAll(tmp, 0o755) == nil {
		env = append(env, "TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp)
	}

	// 边车的缓存收进 data\cache。bgutil PO 边车没有缓存目录开关（--help 里只有
	// --bypass-cache），只认这个变量；不管它就把设备指纹写进 ~\.cache，
	// "整个文件夹拷走"拷不走，也不该跟着走。建不出来就不设（同 TMP 那条纪律）。
	if cache := CacheDir(); os.MkdirAll(cache, 0o755) == nil {
		env = append(env, "XDG_CACHE_HOME="+cache)
	}

	if pot {
		// bin/ 里躺着 bgutil-pot，插件是按裸名在 PATH 里找它的。
		path := filepath.Join(Root, "bin")
		if old := os.Getenv("PATH"); old != "" {
			path += string(os.PathListSeparator) + old
		}
		env = append(env, "PATH="+path)
	}
	return append(env, proxyEnvVars(s)...)
}

// RunQuiet is a short timeout helper for probes. 探测要对便携性负责：显式传
// ChildEnvFor（含指向便携目录的 TMP/TEMP），宿主环境被剥干净时 onefile 的
// yt-dlp 也解得开包（10-31 便携拷贝实测：继承宿主裸环境直接 PYI 报错）。
func RunQuiet(name string, args []string, timeout time.Duration) (int, string) {
	return proc.RunQuiet(name, args, timeout, ChildEnvFor(Settings{}))
}
