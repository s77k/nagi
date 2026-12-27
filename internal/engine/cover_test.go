package engine

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
	"nagi/internal/naming"
)

// 成品口径（10-30 用户定）：素材夹里留「视频 mp4 + 封面 jpg」，每一次直播的每一片
// 都自带一张封面。这两种来源共用同一份代码（ensureCover）：解析那一轮缓存下来的
// 封面图，或者子进程改名之前顺手写在旁边的那张旧图。两个都拿不到就**不作** ——
// 宁可没有封面，也不伪造一张。

// JPEG 头 12 字节：够 looksLikeImage 认，也不用真带图片数据。
var jpegHead = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x0D, 0x0A}

func mkFile(t *testing.T, path string, body []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// 真实场景：手动结束 B 站直播，yt-dlp 改名前留下的旧封面主干是「标题-p1.flv」，
// 成品叫「主播-标题-p1.mp4」。走完 finishSaved，夹子里该只剩这两份同名的东西。
func TestFinishSavedShipsProductWithCover(t *testing.T) {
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
	item := filepath.Join(outDir, "直播录制", "bilibili", "看鸟"+naming.Marker(extID))
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(item, "看鸟-p1.flv.part")
	cmd := exec.Command(exe, "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=12",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=12",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-f", "flv", part)
	if err := cmd.Run(); err != nil {
		t.Skipf("造 FLV 半成品失败：%v", err)
	}
	old := strings.TrimSuffix(part, ".part")
	mkFile(t, old+".jpg", jpegHead)                       // 子进程写的旧封面
	mkFile(t, filepath.Join(item, "无关人的.webp"), jpegHead) // 别的素材的图，不许动

	e := newEngine()
	e.mu.Lock()
	e.tasks["bili"] = &Task{ID: "bili", Status: "running", StageSpans: map[string]float64{},
		URL:  "https://live.bilibili.com/" + extID,
		Meta: model.Meta{Live: true, ExternalID: extID, Title: "看鸟", Creator: "鸟鸟"}}
	e.mu.Unlock()

	e.finishSaved("bili", s, []string{old})

	left := listNames(t, item)
	if len(left) != 3 {
		t.Fatalf("素材夹该只剩「成品 mp4 + 同名封面 jpg」+ 那张无关的图，实际 %v", left)
	}
	var dest, cover string
	for _, n := range left {
		switch {
		case strings.HasSuffix(n, ".mp4"):
			dest = n
		case strings.HasSuffix(n, ".jpg"):
			cover = n
		}
	}
	if dest == "" || cover == "" {
		t.Fatalf("成品或封面没落地：%v", left)
	}
	if strings.TrimSuffix(dest, ".mp4") != strings.TrimSuffix(cover, ".jpg") {
		t.Errorf("封面必须和成品同名（主干一致）：%q vs %q", dest, cover)
	}
	if !strings.HasPrefix(dest, "鸟鸟-看鸟") {
		t.Errorf("成品名该带主播名，实得 %q", dest)
	}
	head := make([]byte, 2)
	f, err := os.Open(filepath.Join(item, cover))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, _ = f.Read(head)
	if head[0] != 0xFF || head[1] != 0xD8 {
		t.Errorf("顶上的封面不是真图片：%v", head)
	}
}

// 实战事故（10-31 00:08，B 站直播 23805029）：素材夹里出现**两张一模一样的封面**
// （md5 都是 60d25991…，165,007 B）。根因是两套命名对标题里的冒号处理不同 ——
// yt-dlp 把 `00:08` 写成 `00_08`（换成下划线），我们的 naming 是
// `illegal.ReplaceAllString(text,"")` **直接删掉** ⇒ `0008`。coverKey 靠"主干后缀
// 相同"认旧图，这一个字符之差就认不出自己那份，于是新封面写下去、旧的留着。
// B 站直播标题常带时间戳，所以这不是偶发。
// 认旧图不能只靠模糊比主干：还要按**子进程宣告过的输出名**精确同名去找
// （`produced` 里就是 yt-dlp 那套写法），这与退役的 dropThumbSidecars 同一条铁律。
func TestCoverSurvivesTitleSanitizerMismatch(t *testing.T) {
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
	const extID = "23805029"
	const creator = "雾深Girimi"
	const title = "101第一集！定位黄铜五！ 2026-10-31 00:08"
	display := liveDisplayName(true, creator, title)
	item := filepath.Join(outDir, itemDir(DirLive, "bilibili", display, extID))
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	// yt-dlp 自己那套写法：冒号 → 下划线。半成品与它顺手写的封面都用这个名字。
	ytdlpStem := "101第一集！定位黄铜五！ 2026-10-31 00_08-p1"
	part := filepath.Join(item, ytdlpStem+".flv.part")
	cmd := exec.Command(exe, "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=30:duration=6",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-f", "flv", part)
	if err := cmd.Run(); err != nil {
		t.Skipf("造 FLV 半成品失败：%v", err)
	}
	oldCover := mkFile(t, filepath.Join(item, ytdlpStem+".jpg"), jpegHead)

	// 解析那一轮缓存下来的封面（实战里 ensureCover 就是用它另写了一份）。
	url := "https://example.com/bili-cover.jpg"
	mkFile(t, config.ThumbFileFor(url), jpegHead)

	e := newEngine()
	e.mu.Lock()
	e.tasks["bili"] = &Task{ID: "bili", Status: "running", StageSpans: map[string]float64{},
		URL:  "https://live.bilibili.com/" + extID,
		Meta: model.Meta{Live: true, ExternalID: extID, Title: title, Creator: creator, Thumbnail: url}}
	e.mu.Unlock()

	// produced 走的是 spawn 报回来的名字，也就是 yt-dlp 那套写法。
	e.finishSaved("bili", s, []string{strings.TrimSuffix(part, ".part")})

	left := listNames(t, item)
	if len(left) != 2 {
		t.Fatalf("素材夹该恰好「成品 mp4 + 一张同名 jpg」，实际 %d 个：%v", len(left), left)
	}
	if _, err := os.Stat(oldCover); !os.IsNotExist(err) {
		t.Errorf("yt-dlp 那张旧封面没被认出来清掉（冒号→下划线 vs 直接删）：%v", left)
	}
	var dest, cover string
	for _, n := range left {
		switch {
		case strings.HasSuffix(n, ".mp4"):
			dest = n
		case strings.HasSuffix(n, ".jpg"):
			cover = n
		}
	}
	if dest == "" || cover == "" {
		t.Fatalf("成品或封面没落地：%v", left)
	}
	if strings.TrimSuffix(dest, ".mp4") != strings.TrimSuffix(cover, ".jpg") {
		t.Errorf("封面必须和成品同名：%q vs %q", dest, cover)
	}
}

// 一条素材一张封面：p2 的旧封面不许被 p1 顶走，片号不同的图一个字都不动。
func TestEnsureCoverNeverCrossesParts(t *testing.T) {
	tempRoot(t)
	dir := filepath.Join(config.Root, "media", "直播录制", "bilibili", "看鸟 [1]")
	p1 := mkFile(t, filepath.Join(dir, "鸟鸟-看鸟-p1.mp4"), []byte("video"))
	p2jpg := mkFile(t, filepath.Join(dir, "鸟鸟-看鸟-p2.jpg"), jpegHead)
	// p1 旁边只有两张"看着像"的：p2 的封面、还有一张自己改过名的备份图。
	backup := mkFile(t, filepath.Join(dir, "鸟鸟-看鸟-p1.backup.jpg"), jpegHead)

	e := newEngine()
	if e.ensureCover("none", config.Defaults(), p1, nil) {
		t.Error("既没有图源、旁边也没有对得上的旧图，不该谎称落成了封面")
	}
	if _, err := os.Stat(p2jpg); err != nil {
		t.Error("p2 的封面被动了 —— 片号不同就不是同一份素材")
	}
	if _, err := os.Stat(backup); err != nil {
		t.Error("用户自己改过名的 .backup.jpg 被动了")
	}
	if _, err := os.Stat(swapExt(p1, ".jpg")); !os.IsNotExist(err) {
		t.Error("拿不到封面就不许造一份，更不许留个空文件")
	}
}

// 解析那一轮缓存下来的封面优先：即使旁边留着旧图，也该用站点给的那张，
// 旧图清掉，夹子里不会同时出现两张同名不同源的封面。
func TestEnsureCoverPrefersCachedThumbnail(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	url := "https://example.com/thumb.jpg"
	mkFile(t, config.ThumbFileFor(url), jpegHead)
	dir := filepath.Join(config.Root, "media", "直播录制", "bilibili", "看鸟 [2]")
	dest := mkFile(t, filepath.Join(dir, "鸟鸟-看鸟-p1.mp4"), []byte("video"))
	stale := mkFile(t, filepath.Join(dir, "看鸟-p1.flv.jpg"), []byte{0xFF, 0xD8, 0xFF, 0x01})

	e := newEngine()
	e.mu.Lock()
	e.tasks["c"] = &Task{ID: "c", StageSpans: map[string]float64{},
		Meta: model.Meta{Live: true, Thumbnail: url}}
	e.mu.Unlock()

	if !e.ensureCover("c", s, dest, nil) {
		t.Fatal("缓存里有封面，该落成同名 jpg")
	}
	data, err := os.ReadFile(swapExt(dest, ".jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, jpegHead) {
		t.Errorf("封面用的是旧图而不是缓存里那张：%v", data)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("被顶替的旧封面没清掉")
	}
}

// 图类成品自己就是那张图，不再给它配一张同名封面（否则等于把自己盖一遍）。
func TestEnsureCoverSkipsImageProducts(t *testing.T) {
	tempRoot(t)
	dir := filepath.Join(config.Root, "media", "图", "twitter", "推文 [3]")
	img := mkFile(t, filepath.Join(dir, "推文-1.jpg"), jpegHead)
	e := newEngine()
	e.mu.Lock()
	e.tasks["i"] = &Task{ID: "i", StageSpans: map[string]float64{},
		Meta: model.Meta{Thumbnail: "https://example.com/x.jpg"}}
	e.mu.Unlock()
	if e.ensureCover("i", config.Defaults(), img, nil) {
		t.Error("图片成品不该再配封面")
	}
	if n := len(listNames(t, dir)); n != 1 {
		t.Errorf("图类条目夹子被改了：%v", listNames(t, dir))
	}
}

func listNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, ent := range entries {
		out = append(out, ent.Name())
	}
	return out
}
