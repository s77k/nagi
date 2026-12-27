package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
)

// 方案 B 的核心：工具缺失时落到项目 bin/ 的固定位置，且下游（YtdlpCmd /
// FfmpegCandidates / NodeCandidates / GalleryDLExe）必须认得这些位置，
// 否则装完自检还是"未安装"、扫描还是用不了。
func TestInstallTargetsAreRecognizedByRuntime(t *testing.T) {
	old := config.Root
	root := t.TempDir()
	config.SetRoot(root)
	t.Cleanup(func() { config.SetRoot(old) })

	st := config.Defaults()
	for _, name := range []string{"yt-dlp", "ffmpeg", "gallery-dl", "node"} {
		targets := installTargets(name, st)
		if len(targets) == 0 {
			t.Fatalf("%s 没有默认安装落点", name)
		}
		for _, p := range targets {
			rel, err := filepath.Rel(root, p)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				t.Fatalf("%s 的安装落点跑出项目目录：%s", name, p)
			}
		}
	}

	// 逐个把文件放上去，再核对各运行时解析函数确实会选中它们。
	for _, p := range installTargets("yt-dlp", st) {
		writeTestFile(t, p)
	}
	for _, p := range installTargets("ffmpeg", st) {
		writeTestFile(t, p)
	}
	writeTestFile(t, installTargets("gallery-dl", st)[0])
	writeTestFile(t, installTargets("node", st)[0])

	if cmd := config.YtdlpCmd(st); len(cmd) != 1 || cmd[0] != installTargets("yt-dlp", st)[0] {
		t.Errorf("yt-dlp 没选中新装的文件：%v", cmd)
	}
	if got := config.FfmpegExe(st); got != installTargets("ffmpeg", st)[0] {
		t.Errorf("ffmpeg 没选中新装的文件：%q", got)
	}
	if got := config.GalleryDLExe(); got != installTargets("gallery-dl", st)[0] {
		t.Errorf("gallery-dl 没选中新装的文件：%q", got)
	}
	if got := config.NodeExe(st); got != installTargets("node", st)[0] {
		t.Errorf("node 没选中新装的文件：%q", got)
	}
}

func writeTestFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 替换与首次安装必须走同一套目标规划，但不能把"项目内的在用文件"误判成新装，
// 也不能把"项目外的 PATH 程序"替换掉；pot 这种没有默认安装落点的组件仍要能升级。
func TestPlanUpdateTargetsReplaceInstallAndRefuse(t *testing.T) {
	old := config.Root
	root := t.TempDir()
	config.SetRoot(root)
	t.Cleanup(func() { config.SetRoot(old) })
	st := config.Defaults()

	// 全部缺失：新装到 bin/。yt-dlp 用自定义路径避免受本机 PATH 影响。
	customYtdlp := filepath.Join(root, "bin", "yt-dlp", "yt-dlp.exe")
	st.YtdlpCmd = []string{customYtdlp}
	for _, tc := range []struct{ name string }{{"yt-dlp"}, {"gallery-dl"}} {
		live, install, why := planUpdateTargets(tc.name, st)
		if why != "" || !install || len(live) != 1 {
			t.Errorf("%s 缺失时应新装：live=%v install=%v why=%q", tc.name, live, install, why)
		}
	}

	// 项目内已有 gallery-dl：走替换路径，且路径是绝对路径。
	gdl := installTargets("gallery-dl", st)[0]
	writeTestFile(t, gdl)
	live, install, why := planUpdateTargets("gallery-dl", st)
	if why != "" || install || len(live) != 1 || live[0] != gdl {
		t.Errorf("已有的 gallery-dl 应替换：live=%v install=%v why=%q", live, install, why)
	}

	// pot 没有默认安装落点，已有文件仍应能升级（曾经的 len 比对会把它误判成找不到）。
	pot := filepath.Join(root, "bin", "bgutil-pot.exe")
	writeTestFile(t, pot)
	live, install, why = planUpdateTargets("pot", st)
	if why != "" || install || len(live) != 1 || live[0] != pot {
		t.Errorf("pot 已有文件应可替换：live=%v install=%v why=%q", live, install, why)
	}

	// 交互式启动命令（python -m yt_dlp）不能擅自改投 bin/。
	st.YtdlpCmd = []string{"python", "-m", "yt_dlp"}
	if _, _, why := planUpdateTargets("yt-dlp", st); why == "" {
		t.Error("自定义解释器命令不该被改投 bin/")
	}

	// 项目外的在用程序一律拒绝替换。
	outside := filepath.Join(t.TempDir(), "ffmpeg.exe")
	writeTestFile(t, outside)
	st2 := config.Defaults()
	st2.FfmpegPath = outside
	if _, _, why := planUpdateTargets("ffmpeg", st2); !strings.Contains(why, "不在项目目录内") {
		t.Errorf("项目外 ffmpeg 应拒绝替换，实际 why=%q", why)
	}
}

// 首次安装没有 .bak，任一步失败都不许留下半套文件；已有文件失败必须原样换回。
func TestPlaceFilesRollsBackPartialInstall(t *testing.T) {
	dir := t.TempDir()
	live := []string{filepath.Join(dir, "ffmpeg.exe"), filepath.Join(dir, "ffprobe.exe")}
	writeTestFile(t, live[0])
	writeTestFile(t, live[1])
	old0, old1 := []byte("old-ffmpeg"), []byte("old-ffprobe")
	if err := os.WriteFile(live[0], old0, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live[1], old1, 0o644); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(dir, "new-ffmpeg.exe")
	if err := os.WriteFile(good, []byte("new-ffmpeg"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 第二个目标不存在 → copyFile 失败，第一个目标必须回滚。
	if _, err := placeFiles(live, []string{good, filepath.Join(dir, "missing.zip")}); err == nil {
		t.Fatal("第二个目标缺失时应报错")
	}
	for i, want := range [][]byte{old0, old1} {
		got, err := os.ReadFile(live[i])
		if err != nil || string(got) != string(want) {
			t.Errorf("回滚后 %s 应为 %q，实际 %q (%v)", live[i], want, got, err)
		}
		if _, err := os.Stat(live[i] + ".bak"); err == nil {
			t.Errorf("回滚后不该残留 .bak：%s", live[i]+".bak")
		}
	}
}

// Codeberg 的 releases/latest 返回 303 + 相对 Location；gallery-dl 的独立 exe
// 只发在 Codeberg，这条跳转和版本格式（tag 带 v、--version 不带）必须认对。
func TestReleaseTagAndGalleryDLSource(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/mikf/gallery-dl/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/mikf/gallery-dl/releases/tag/v1.32.23")
		w.WriteHeader(http.StatusSeeOther)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	tag, err := releaseTag(ts.Client(), ts.URL, "mikf/gallery-dl")
	if err != nil || tag != "v1.32.23" {
		t.Fatalf("相对 Location 没解析出 tag：tag=%q err=%v", tag, err)
	}
	var src *updateSource
	for i := range updateSources {
		if updateSources[i].name == "gallery-dl" {
			src = &updateSources[i]
		}
	}
	if src == nil {
		t.Fatal("缺少 gallery-dl 更新源")
	}
	if got := src.latest(tag); got != "1.32.23" {
		t.Errorf("展示版本应去掉 tag 的 v 前缀：%q", got)
	}
	if got := src.asset(tag); got != "https://codeberg.org/mikf/gallery-dl/releases/download/v1.32.23/gallery-dl.exe" {
		t.Errorf("gallery-dl 下载地址不对：%q", got)
	}
	if got := checksumURL("gallery-dl", src.asset(tag)); got != "" {
		t.Errorf("gallery-dl 没有官方校验清单，不该伪造校验地址：%q", got)
	}
}

// 缺失组件不必先点「检查更新」：点「下载」时后端现查同版本地址，再走同一套
// 下载 → 落位 → 复验流程；装完 config.GalleryDLExe 立刻能找到它。
func TestApplyInstallsMissingGalleryDLWithoutPriorCheck(t *testing.T) {
	_, ts := contractServer(t) // 先把项目根绑到测试临时目录
	root := config.Root

	const name = "gallery-dl"
	restoreUpdateState(t, name)
	oldResolve := resolveLatest
	oldProbe := probeVersion
	t.Cleanup(func() { resolveLatest, probeVersion = oldResolve, oldProbe })

	asset := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fake gallery-dl.exe"))
	}))
	defer asset.Close()

	resolveLatest = func(_ *Server, n string) (string, string, string, error) {
		if n != name {
			t.Errorf("意外的组件名：%s", n)
		}
		return "1.32.23", asset.URL + "/gallery-dl.exe", "", nil
	}
	probeVersion = func(exe string, args []string) string { return "1.32.23" }

	updates.set(name, func(c *updateComp) {
		c.State, c.Latest, c.URL, c.Version = "idle", "", "", ""
	})
	code, _, _ := call(t, ts, "POST", "/api/updates/apply", `{"name":"gallery-dl"}`, map[string]string{"X-nagi": "test"})
	if code != http.StatusOK {
		t.Fatalf("apply 接口应回 200，实际 %d", code)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c := updates.get(name)
		if c.State == "ok" {
			break
		}
		if c.State == "failed" {
			t.Fatalf("安装失败：%s", c.Note)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c := updates.get(name); c.State != "ok" || c.Version != "1.32.23" {
		t.Fatalf("安装未成功：state=%q version=%q note=%q", c.State, c.Version, c.Note)
	}
	want := filepath.Join(root, "bin", "gallery-dl.exe")
	if got := config.GalleryDLExe(); got != want {
		t.Errorf("运行时没认出新装的 gallery-dl：%q（期望 %q）", got, want)
	}
	data, err := os.ReadFile(want)
	if err != nil || string(data) != "fake gallery-dl.exe" {
		t.Errorf("落位文件内容不对：%q (%v)", data, err)
	}
}
