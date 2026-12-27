package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
	"nagi/internal/naming"
)

// B 站直播（10-30 实测 room 1741666338）留下的成品是 raw FLV：yt-dlp 的目标名就叫
// `标题.flv`，而 salvage 的容器表不认识 flv —— 一句「不认识的目标容器：.flv」之后
// 交付了没人认识的 `.bin`。这三条钉住：flv 认得、优先要 mp4、真的能无损换进 mp4。

func TestFLVContainerKnown(t *testing.T) {
	if !containerMatches("flv", "a/b.flv") {
		t.Error("flv 数据配 .flv 目标本来就是匹配的，不该走「转封装」那一支")
	}
	if got := tsExtFor("flv"); got != ".flv" {
		t.Errorf("退回真实容器时该写回 .flv，实得 %s（用户要的是看得懂的后缀）", got)
	}
	if got := ffmpegMuxer("a/b.flv"); got != "flv" {
		t.Errorf("ffmpegMuxer 该认得 flv，实得 %q", got)
	}
	if remuxableIntoMP4("matroska,webm") {
		t.Error("matroska 不许被塞进 mp4（VP8/VP9/Opus 进 mp4 是要重编码的）")
	}
}

func TestPrefersMP4ForLiveFragments(t *testing.T) {
	yes := [][2]string{{"a/b.flv", "flv"}, {"a/b.ts", "mpegts"}, {"a/b.bin", "flv"}, {"a/b.f4v", "flv"}}
	for _, c := range yes {
		if !prefersMP4(c[0], c[1]) {
			t.Errorf("%s（容器 %s）该先按 mp4 试转封装", c[0], c[1])
		}
	}
	no := [][2]string{
		{"a/b.mp4", "flv"},           // 已经是 mp4 家族，不用改
		{"a/b.mov", "mov,mp4,m4a"},   // 同上
		{"a/b.mkv", "matroska,webm"}, // 装不进 mp4 的就别承诺
		{"a/b.flv", ""},              // 探不出容器就不动它
	}
	for _, c := range no {
		if prefersMP4(c[0], c[1]) {
			t.Errorf("%s（容器 %q）不该被改成 mp4", c[0], c[1])
		}
	}
}

// 用随仓 ffmpeg 真造一个 B 站形状的 FLV（h264+aac），走完 remuxLiveProduct。
func TestRemuxLiveProductTurnsFLVIntoMP4(t *testing.T) {
	exe := config.FfmpegExe(config.Defaults())
	if exe == "" {
		t.Skip("没有 ffmpeg")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "周末到了该来看鸟了-p1.flv")
	cmd := exec.Command(exe, "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=12",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=12",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-f", "flv", src)
	if err := cmd.Run(); err != nil {
		t.Skipf("造 FLV 样本失败：%v", err)
	}

	to, note := remuxLiveProduct(exe, src)
	if to == "" {
		t.Fatalf("该转成 mp4，却没转：%q", note)
	}
	if !strings.HasSuffix(to, ".mp4") {
		t.Fatalf("新路径应是 .mp4，实得 %s", to)
	}
	if _, err := os.Stat(to); err != nil {
		t.Fatalf("mp4 没落盘：%v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("原始 .flv 还留在素材夹里 —— 只留成品")
	}
	format, dur := probeWithFFmpeg(exe, to)
	if !strings.Contains(format, "mp4") {
		t.Errorf("换封装后容器应是 mp4 家族，实得 %q", format)
	}
	if dur < 11 {
		t.Errorf("时长被剪短了：%.1f 秒", dur)
	}

	// 已经是 mp4 的成品一个字都不许动（这条函数只该管直播留下的原始容器）。
	same, sameNote := remuxLiveProduct(exe, to)
	if same != "" || sameNote != "" {
		t.Errorf("mp4 成品不该被再处理一次：%q / %q", same, sameNote)
	}
}

// 用户点「结束并保存」的那一条路（salvage）也要把 B 站的 FLV 收成 mp4 —— 现场就是
// 这条路先打了「不认识的目标容器：.flv」，再把文件改名成没人认识的 .bin。
func TestSalvageTurnsBilibiliFLVPartIntoMP4(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	exe := config.FfmpegExe(s)
	if exe == "" {
		t.Skip("没有 ffmpeg")
	}
	const extID = "1741666338"
	item := filepath.Join(outDir, "直播录制", "bilibili", "周末到了该来看鸟了"+naming.Marker(extID))
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(item, "周末到了该来看鸟了 2026-10-30 18_22-p1.flv.part")
	cmd := exec.Command(exe, "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=12",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=12",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-f", "flv", part)
	if err := cmd.Run(); err != nil {
		t.Skipf("造 FLV 半成品失败：%v", err)
	}
	// 手动结束的现场常会多一张缩略图（10-30 实测 2217 那条的 -p1.jpg）。
	// 这里只管 salvage 交付的是 mp4；那张图怎么变成同名封面、多余的怎么清掉，
	// 归 ensureCover（见 cover_test.go 的 finishSaved 级测试）。

	e := newEngine()
	e.mu.Lock()
	e.tasks["bili"] = &Task{ID: "bili", Status: "running", StageSpans: map[string]float64{},
		URL:  "https://live.bilibili.com/" + extID,
		Meta: model.Meta{Live: true, ExternalID: extID, Title: "周末到了该来看鸟了", Creator: "鸟鸟看板"}}
	e.mu.Unlock()

	rep := e.salvage("bili", s, []string{strings.TrimSuffix(part, ".part")})
	if !rep.OK {
		t.Fatalf("收尾失败：%s / %s / %s", rep.Code, rep.ErrorText, rep.Note)
	}
	if !strings.HasSuffix(rep.Dest, ".mp4") {
		t.Errorf("B 站直播的手动结束该交付 mp4，实得 %s", rep.Dest)
	}
	// 直播的叶子名按"主播-标题(-pN)"（10-30 用户定），片号接着 .part 上的走。
	// 不断言整串：路径预算会截短主干（和以前一样），只要求前缀与片号都对。
	if base := filepath.Base(rep.Dest); !strings.HasPrefix(base, "鸟鸟看板-周末") || !strings.HasSuffix(base, "-p1.mp4") {
		t.Errorf("文件名该以主播名开头、以 -p1.mp4 结尾，实得 %q", base)
	}
	if strings.Contains(rep.Dest, ".bin") {
		t.Errorf("交付了没人认识的 .bin：%s", rep.Dest)
	}
	if !rep.Remuxed {
		t.Error("report 该说明确实做过转封装")
	}
	left, err := os.ReadDir(item)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 {
		names := []string{}
		for _, f := range left {
			names = append(names, f.Name())
		}
		t.Errorf("素材夹里该只有那一份成品，实际 %v", names)
	}
	format, dur := probeWithFFmpeg(exe, rep.Dest)
	if !strings.Contains(format, "mp4") {
		t.Errorf("交付文件的容器不是 mp4：%q", format)
	}
	if dur < 11 {
		t.Errorf("时长被剪短了：%.1f 秒", dur)
	}
}

// 直播落地名的拼接规则：片号与扩展名都跟着原来的 .part 走，只换主干。
func TestLiveSalvageTargetKeepsPartAndExt(t *testing.T) {
	dir := filepath.Join(tempRoot(t), "media", "直播录制", "bilibili", "周末 [1741666338]")
	part := filepath.Join(dir, "周末到了该来看鸟了 2026-10-30 18_22-p3.flv.part")

	if got := filepath.Base(liveSalvageTarget(part, "鸟鸟看板-周末到了该来看鸟了", "mp4")); got != "鸟鸟看板-周末到了该来看鸟了-p3.mp4" {
		t.Errorf("带片号那支不对：%q", got)
	}
	if got := filepath.Base(liveSalvageTarget(part, "鸟鸟看板-周末到了该来看鸟了", "")); got != "鸟鸟看板-周末到了该来看鸟了-p3.flv" {
		t.Errorf("ext 传空该沿用 yt-dlp 原本的扩展名：%q", got)
	}
	noPart := filepath.Join(dir, "周末到了该来看鸟了.flv.part")
	if got := filepath.Base(liveSalvageTarget(noPart, "鸟鸟看板-周末到了该来看鸟了", "mp4")); got != "鸟鸟看板-周末到了该来看鸟了.mp4" {
		t.Errorf("没有片号时不该凭空造一个 -p1：%q", got)
	}
	// 同名已存在（同一场录过两次）时不能覆盖，得让位。
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "鸟鸟看板-周末到了该来看鸟了-p3.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := filepath.Base(liveSalvageTarget(part, "鸟鸟看板-周末到了该来看鸟了", "mp4"))
	if second == "鸟鸟看板-周末到了该来看鸟了-p3.mp4" || !strings.HasSuffix(second, ".mp4") {
		t.Errorf("撞名时该另起一个名字，实得 %q", second)
	}
}

// 主播关播、yt-dlp 自己收摊那一条路（finish → finalizeName）也要带主播名字。
func TestFinalizeNameAddsCreatorForLiveOnly(t *testing.T) {
	root := tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	item := filepath.Join(outDir, "直播录制", "nicovideo", "生放送 [lv1]")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	mk := func(name string) string {
		p := filepath.Join(item, name)
		if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	e := newEngine()
	e.mu.Lock()
	e.tasks["live"] = &Task{ID: "live", Status: "running", StageSpans: map[string]float64{},
		Site: "niconico", Meta: model.Meta{Live: true, ExternalID: "lv1", Title: "生放送", Creator: "倉知玲鳳"}}
	e.tasks["vod"] = &Task{ID: "vod", Status: "running", StageSpans: map[string]float64{},
		Site: "bilibili", Meta: model.Meta{Live: false, ExternalID: "BV1", Title: "番剧", Creator: "某up"}}
	e.mu.Unlock()

	liveDest := e.finalizeName("live", mk("生放送.mp4"), s)
	// 直播的成品一律带片号（下一段靠它数自己是第几段），所以是 -p1。
	if base := filepath.Base(liveDest); base != "倉知玲鳳-生放送-p1.mp4" {
		t.Errorf("直播改名该带主播名，实得 %q", base)
	}
	vodDest := e.finalizeName("vod", mk("番剧.mp4"), s)
	if base := filepath.Base(vodDest); base != "番剧.mp4" {
		t.Errorf("点播不该被加前缀，实得 %q", base)
	}
	_ = root
}
