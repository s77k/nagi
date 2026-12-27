package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 一条目一文件夹的四条钉子：路径形状、片号推导、半成品能不能在子目录里被找到、
// 收尾改名会不会把片号弄丢。

// 点播那条路径的形状，也用**真的 buildArgs** 验。原来这条测的是 planOutput ——
// 一个没人调的副本，改了生产代码它照样绿，10-29 把那个副本删了，断言挪到这里。
func TestBuildArgsPutsVodInsideItemFolder(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	e := New(func() config.Settings { return s })
	url := "https://www.youtube.com/watch?v=abc123"
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", URL: url, Site: "youtube",
		Meta: model.Meta{ExternalID: "abc123", Title: "节目"}}
	e.mu.Unlock()

	var out string
	args := e.buildArgs("t", url, "best", false, false, s)
	for i, a := range args {
		if a == "-o" && i+1 < len(args) {
			out = args[i+1]
		}
	}
	if out == "" {
		t.Fatalf("参数里没有 -o：%v", args)
	}
	if want := filepath.Join(outDir, "纯视频", "youtube", "节目 [abc123]"); filepath.Dir(out) != want {
		t.Errorf("点播目录不对：\n got %s\nwant %s", out, want)
	}
	if base := filepath.Base(out); base != "%(title).80s.%(ext)s" {
		t.Errorf("点播的叶子不该带片号：got %q", base)
	}
}

// 条目目录名必须带上 [id]：盘上有 6 处靠这个标记认半成品/碎片/出处，标记一旦
// 从文件名搬到目录名，匹配就必须按整条路径做，否则"结束并保存"会说明明在盘上的
// 素材"没有找到已写下的片段"。
func TestItemDirCarriesID(t *testing.T) {
	dir := itemDir(DirLive, "bilibili", "节目标题", "12345")
	if !containsMarker(filepath.Join("/out", dir, "节目标题-p1.mp4"), "[12345]") {
		t.Errorf("整条路径没能认出 [id]：%s", dir)
	}
	if containsMarker(filepath.Join("/out", "纯视频", "x", "无关文件.mp4"), "[12345]") {
		t.Error("不该误认别人的文件")
	}
}

// 没有 external id 的条目不该长出 [untitled] 尾巴：SafeComponent 对空串回的是
// "untitled"，所以判据必须看原始 id 空不空（批量直入队和取流任务都走这条路）。
func TestItemDirWithoutIDHasNoTail(t *testing.T) {
	got := itemDir(DirImages, "twitter", "千春 生配信 皆懺悔褒要望受止精進", "")
	if want := filepath.Join(DirImages, "twitter", "千春 生配信 皆懺悔褒要望受止精進"); got != want {
		t.Errorf("无 id 的目录不该有尾巴：\n got %s\nwant %s", got, want)
	}
	if got := itemDir(DirLive, "nicovideo", "节目", "lv1"); got != filepath.Join(DirLive, "nicovideo", "节目 [lv1]") {
		t.Errorf("有 id 时该带上：%s", got)
	}
}

func TestNextPartCountsFinishedOnly(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"节目-p1.mp4", "节目-p2.mp4", "节目-p10.mp4"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 正在录的那一路会留下 .part，它不是"已经完成的片"，不能把下一段推到 p11。
	if err := os.WriteFile(filepath.Join(dir, "节目-p11.mp4.part"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := nextPart(dir); got != 11 {
		t.Errorf("p10 之后该是 p11（.part 不参与计数），实际 %d", got)
	}

	empty := t.TempDir()
	if got := nextPart(empty); got != 1 {
		t.Errorf("空目录该从 p1 开始，实际 %d", got)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "节目 [999].mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := nextPart(other); got != 1 {
		t.Errorf("没有片号的文件不该被数进去，实际 %d", got)
	}
}

// buildArgs 的整条路径 + 片号，从任务真跑一遍。
func TestBuildArgsPutsLiveInsideItemFolder(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	e := New(func() config.Settings { return s })
	url := "https://live.nicovideo.jp/watch/lv777"
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", URL: url, Site: "nicovideo",
		Meta: model.Meta{ExternalID: "lv777", Live: true, Title: "电台节目"}}
	e.mu.Unlock()

	args := e.buildArgs("t", url, "best", false, false, s)
	wantLeaf := "%(title).80s-p1.%(ext)s"
	wantDir := filepath.Join(outDir, "直播录制", "nicovideo", "电台节目 [lv777]")
	var out string
	for i, a := range args {
		if a == "-o" && i+1 < len(args) {
			out = args[i+1]
		}
	}
	if out == "" {
		t.Fatalf("参数里没有 -o：%v", args)
	}
	if got := filepath.Dir(out); got != wantDir {
		t.Errorf("输出目录不对：\n got %s\nwant %s", got, wantDir)
	}
	if base := filepath.Base(out); base != wantLeaf {
		t.Errorf("叶子模板不对：got %q want %q", base, wantLeaf)
	}
}

// 直播的条目目录也要带主播名（用户 10-30 要求：mp4 的上一层就能看出是谁的场）。
// 点播即使探测给了 creator，也不许加前缀。
func TestLiveItemFolderCarriesCreator(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	e := New(func() config.Settings { return s })
	url := "https://live.bilibili.com/1741666338"
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", URL: url, Site: "bilibili",
		Meta: model.Meta{ExternalID: "1741666338", Live: true, Title: "周末到了该来看鸟了", Creator: "此去昭昭"}}
	e.mu.Unlock()

	args := e.buildArgs("t", url, "best", false, false, s)
	wantDir := filepath.Join(outDir, "直播录制", "bilibili", "此去昭昭-周末到了该来看鸟了 [1741666338]")
	var out string
	for i, a := range args {
		if a == "-o" && i+1 < len(args) {
			out = args[i+1]
		}
	}
	if out == "" {
		t.Fatalf("参数里没有 -o：%v", args)
	}
	if got := filepath.Dir(out); got != wantDir {
		t.Errorf("直播条目目录该带主播名：\n got %s\nwant %s", got, wantDir)
	}

	if got := itemDir(DirVideo, "bilibili", liveDisplayName(false, "某up", "番剧"), "BV1"); strings.Contains(got, "某up") {
		t.Errorf("点播不该带主播名前缀：%s", got)
	}
}

// 最关键的一条：半成品躺在条目目录里，salvage 还必须找得到它。改回"只扫输出根
// 一层"的旧写法，这条立刻红。
func TestPartialFilesFoundInsideItemFolder(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	item := filepath.Join(outDir, "直播录制", "nicovideo", "节目 [lv888]")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(item, "节目-p1.mp4.part")
	if err := os.WriteFile(part, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 别人家的目录也要造出来：递归不等于乱认。
	foreign := filepath.Join(outDir, "直播录制", "bilibili", "别人的 [olddd]")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "别人-p1.mp4.part"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := partialFiles(s, "lv888", nil)
	if len(got) != 1 || got[0] != part {
		t.Errorf("只该找到自己那条半成品，实际 %v", got)
	}

	// 旧的平铺成品（文件名上带 [id]）也必须仍然认得 —— 存量素材还在那个形状上。
	flat := filepath.Join(outDir, "旧成品 [lv888].mp4.part")
	if err := os.WriteFile(flat, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got = partialFiles(s, "lv888", nil); len(got) != 2 {
		t.Errorf("平铺的旧半成品该继续认得，实际 %v", got)
	}
}

// 收尾改名：叶子不许再把 [id] 添回来，但片号必须留住。
func TestFinalizeNameKeepsPartDropsID(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	item := filepath.Join(outDir, "直播录制", "youtube", "节目 [abc]")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(item, "yt-dlp 吐出来的名字-p2.webm")
	if err := os.WriteFile(dest, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := New(func() config.Settings { return s })
	e.mu.Lock()
	e.tasks["n"] = &Task{ID: "n", Site: "youtube",
		Meta: model.Meta{ExternalID: "abc", Live: true, Title: "节目"}}
	e.mu.Unlock()

	got := e.finalizeName("n", dest, s)
	if want := filepath.Join(item, "节目-p2.webm"); got != want {
		t.Errorf("改名结果不对：got %s want %s", got, want)
	}
	if _, err := os.Stat(got); err != nil {
		t.Errorf("新名字的文件不在盘上：%v", err)
	}
}

// 附属件清理必须"正好等于那个后缀"才动手。
//
// 这里刻意放了三个"看着像但绝不能碰"的邻居：下一片 p2、编号撞前缀的 p10、以及
// 他自己改过名的 .backup.jpg。改成 HasSuffix 之类的宽松匹配，这条会立刻红 ——
// 宽松匹配删掉的是别人的成品，比不清理贵得多。
//
// 同名的 .jpg 10-30 起**不归这里管**：素材口径是「成品 mp4 + 封面 jpg」，图片由
// ensureCover 一家管（见 cover_test.go），这里抢删等于先把唯一那张封面删掉再赌网络。
func TestDropSidecarsExactMatchOnly(t *testing.T) {
	dir := t.TempDir()
	mk := func(n string) string {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dest := mk("节目-p1.mp4")
	thumb := mk("节目-p1.jpg")
	info := mk("节目-p1.info.json")
	sub := mk("节目-p1.srt")
	backup := mk("节目-p1.backup.jpg")
	nextPartFile := mk("节目-p10.mp4")
	otherPart := mk("节目-p2.mp4")

	if n := dropSidecars(dest, false); n != 2 {
		t.Errorf("该删掉信息件与已内嵌的字幕共 2 个，实际 %d", n)
	}
	for _, gone := range []string{info, sub} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s 该被删掉", filepath.Base(gone))
		}
	}
	for _, keep := range []string{dest, thumb, backup, nextPartFile, otherPart} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("%s 不该被碰：%v", filepath.Base(keep), err)
		}
	}

	// 没内嵌字幕时，外挂字幕是唯一的副本，必须留着。
	d2 := mk("节目-p2.mp4")
	s2 := mk("节目-p2.srt")
	if n := dropSidecars(d2, true); n != 0 {
		t.Errorf("keepSubtitles 时一个都不该删，实际 %d", n)
	}
	if _, err := os.Stat(s2); err != nil {
		t.Error("外挂字幕被删了 —— 那是唯一的字幕副本")
	}
}
