package ytdlp

import (
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

func tempPotRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	ResetRescueMemory()
	t.Cleanup(func() {
		ResetRescueMemory()
		config.SetRoot(old)
	})
	return dir
}

func TestVideoKeyFromURLShapes(t *testing.T) {
	cases := map[string]string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ":            "dQw4w9WgXcQ",
		"https://youtu.be/dQw4w9WgXcQ?t=3":                       "dQw4w9WgXcQ",
		"https://www.youtube.com/shorts/abc123DEF45":             "abc123DEF45",
		"https://www.youtube.com/live/abcdefghijk?feature=share": "abcdefghijk",
		"https://www.youtube.com/embed/xyz789ABC01":              "xyz789ABC01",
		"https://www.bilibili.com/video/BV1xx411c7mD":            "",
	}
	for in, want := range cases {
		if got := videoKey(in); got != want {
			t.Errorf("videoKey(%q) = %q, want %q", in, got, want)
		}
	}
}

// The verdict is stored against the egress that produced it: a node switch must
// not leave a link permanently skipping the fast path.
func TestRescueVerdictIsEgressScoped(t *testing.T) {
	tempPotRoot(t)
	url := "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	if needsRescue(url, "socks5://a") {
		t.Fatal("新链接不该已知需要救援")
	}
	rememberRescue(url, "socks5://a")
	if !needsRescue(url, "socks5://a") {
		t.Fatal("记过的链接在同一条出口上应需要救援")
	}
	if needsRescue(url, "socks5://b") {
		t.Fatal("换出口后不该沿用旧结论")
	}

	// Reload from disk in a fresh process state, as a restart would.
	ResetRescueMemory()
	if !needsRescue(url, "socks5://a") {
		t.Fatal("重启后应仍记得这条出口上的结论")
	}
	forgetRescue(url, "socks5://a")
	if needsRescue(url, "socks5://a") {
		t.Fatal("忘记之后不该再跳过快速通道")
	}
	if _, err := os.Stat(config.PotSkipFile()); err != nil {
		t.Errorf("结论应落盘以便重启后复用：%v", err)
	}
}

func TestRescueDeadIsSessionOnly(t *testing.T) {
	tempPotRoot(t)
	if rescueDead("socks5://a") {
		t.Fatal("开始时不该已判定无用")
	}
	markRescueDead("socks5://a")
	if !rescueDead("socks5://a") || rescueDead("socks5://b") {
		t.Fatal("无用判定必须按出口分开")
	}
	ResetRescueMemory()
	if rescueDead("socks5://a") {
		t.Fatal("换出口/改设置后必须重新给一次机会")
	}
}

// rescueApplies（11-29 全修）：旧的两张脸 + 删掉 --no-warnings 之后 errorsx
// 新认出来的求解器 / token / 无格式码，都值得再跑一轮带 PO token 的解析；
// 私密视频、死链、地区锁这些明确不是 token 能救的，一律不白等 45 秒。
// ⚠ 触发救援不再等于「判定为出口 IP 风控」——话术由 server 按证据分流。
func TestRescueAppliesCoversBothYouTubeFaces(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	// PotAvailable 三件套：开关 + bin/bgutil-pot.exe + plugins/ 容器——后两件在
	// 临时根里现造（tempPotRoot 那种空根会让 PotAvailable 恒 false）。
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "bgutil-pot.exe"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "plugins", "bgutil", "yt_dlp_plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := config.Settings{PoToken: true}

	yt := "https://www.youtube.com/watch?v=6ohXFxSPQiU"
	if !rescueApplies(s, yt, &model.ProbeError{Code: "need_login"}) {
		t.Error("youtube need_login（旧脸）该触发救援")
	}
	if !rescueApplies(s, yt, &model.ProbeError{Code: "no_format"}) {
		t.Error("youtube no_format（新脸：扣媒体流）该触发救援")
	}
	for _, code := range []string{
		"js_solver_outdated", "pot_data_sync", "no_media_formats", "sabr_only", "need_js_runtime",
	} {
		if !rescueApplies(s, yt, &model.ProbeError{Code: code}) {
			t.Errorf("youtube %s 该触发救援（求解链路故障也走 PO 参数）", code)
		}
	}
	for _, code := range []string{"video_private", "not_found", "geo_block", "drm", "rate_limited"} {
		if rescueApplies(s, yt, &model.ProbeError{Code: code}) {
			t.Errorf("%s 不是 token 能救的，不该白跑救援轮", code)
		}
	}
	// 12-12 修正：上一版把限流 / cookies 轮换证据当根因，据此一票否决救援。
	// 一手复测推翻：当前无 429 仍 LOGIN_REQUIRED，429 只是 IP 信誉风控的伴随
	// 回法；拦掉救援反而让边车的 BotGuard WARNING 永远进不了 Raw，真正的故障
	// 在界面上不可见。所以这些伴随证据不再禁止救援。
	for _, raw := range []string{
		"WARNING: Unable to download webpage: HTTP Error 429: Too Many Requests\nERROR: Sign in to confirm you're not a bot",
		"ERROR: Sign in to confirm you're not a bot\nWARNING: The provided YouTube account cookies are no longer valid. They have likely been rotated",
		"WARNING: Only images are available for download\nWARNING: HTTP Error 429: Too Many Requests\nERROR: Requested format is not available",
	} {
		if !rescueApplies(s, yt, &model.ProbeError{Code: "need_login", Raw: raw}) {
			t.Errorf("限流/cookies 只是伴随迹象，不该据此禁掉救援：%q", raw)
		}
	}
	// 唯一还该拦的是边车自己已确诊失败：再跑一轮必然撞同一次超时，白等。
	if rescueApplies(s, yt, &model.ProbeError{Code: "need_login",
		Raw: `WARNING: [youtube] [pot] Error fetching PO Token from "bgutil:cli" provider: PoTokenProviderError('_get_pot_via_cli failed with returncode 1')`}) {
		t.Error("边车 BotGuard 已挂，不该再自动发一轮救援")
	}
	if !rescueApplies(s, yt, &model.ProbeError{Code: "need_login",
		Raw: "ERROR: Sign in to confirm you're not a bot"}) {
		t.Error("干净的登录墙仍要照常救援")
	}
	// 非 youtube 不救：PO 链路只接 youtube 的病。
	for _, u := range []string{
		"https://www.bilibili.com/video/BV1fXsn69EFe/",
		"https://www.instagram.com/p/DRejTnnk6Yn/",
	} {
		if rescueApplies(s, u, &model.ProbeError{Code: "no_format"}) {
			t.Errorf("非 youtube 的 no_format 不该触发 PO 救援：%s", u)
		}
	}
	// PO 关了不救。
	if rescueApplies(config.Settings{PoToken: false}, yt, &model.ProbeError{Code: "need_login"}) {
		t.Error("PoToken=false 不该触发救援")
	}
}
