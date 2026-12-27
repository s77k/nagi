package cleanup

import (
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
)

func tempRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	config.EnsureDirs()
	return dir
}

func TestIsFragmentRecognisesLeftovers(t *testing.T) {
	yes := []string{
		"中島由貴 [sm123].mp4.part",
		"video.ytdl",
		"video.f137.mp4",
		"video.f137-part3.mp4",
		"clip.part-Frag12",
		"a.PART",
	}
	for _, n := range yes {
		if !isFragment(n) {
			t.Fatalf("应识别为残留：%q", n)
		}
	}
}

func TestIsFragmentLeavesFinishedFilesAlone(t *testing.T) {
	no := []string{
		"中島由貴 [sm123].mp4",
		"audio.m4a",
		"cover.jpg",
		"video.info.json",
		"notes.txt",
	}
	for _, n := range no {
		if isFragment(n) {
			t.Fatalf("成品/边车不该被当成残留：%q", n)
		}
	}
}

func TestScanFindsFragments(t *testing.T) {
	root := tempRoot(t)
	outDir := filepath.Join(root, "media")
	_ = os.MkdirAll(outDir, 0o755)
	write(t, filepath.Join(outDir, "keep.mp4"), 100)
	write(t, filepath.Join(outDir, "half [sm1].mp4.part"), 50)

	rep := Scan(outDir)
	if rep.Total != 1 {
		t.Fatalf("应扫到 1 项残留，实际 %d：%+v", rep.Total, rep.Items)
	}
	if rep.Items[0].Name != "half [sm1].mp4.part" {
		t.Fatalf("扫到的名字不对：%q", rep.Items[0].Name)
	}
	if rep.TotalBytes != 50 {
		t.Fatalf("占用统计不对：%d", rep.TotalBytes)
	}
}

func TestScanEmptyDirIsClean(t *testing.T) {
	root := tempRoot(t)
	outDir := filepath.Join(root, "media")
	_ = os.MkdirAll(outDir, 0o755)
	if rep := Scan(outDir); rep.Total != 0 {
		t.Fatalf("空目录不该有残留：%+v", rep.Items)
	}
}

func TestRemoveDeletesOnlyListed(t *testing.T) {
	root := tempRoot(t)
	outDir := filepath.Join(root, "media")
	_ = os.MkdirAll(outDir, 0o755)
	keep := filepath.Join(outDir, "keep.mp4")
	kill := filepath.Join(outDir, "kill [sm1].mkv.part")
	write(t, keep, 10)
	write(t, kill, 20)

	removed, freed, errs := Remove([]string{kill}, cleanupRoots())
	if len(errs) != 0 {
		t.Fatalf("不该报错：%v", errs)
	}
	if removed != 1 || freed != 20 {
		t.Fatalf("删除统计不对：removed=%d freed=%d", removed, freed)
	}
	if _, err := os.Stat(kill); !os.IsNotExist(err) {
		t.Fatal("残留文件没删掉")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("成品文件被误删")
	}
}

func TestRemoveRefusesOutsideRoots(t *testing.T) {
	root := tempRoot(t)
	outside := filepath.Join(root, "..", "outside-target.txt")
	removed, _, errs := Remove([]string{outside}, cleanupRoots())
	if removed != 0 || len(errs) == 0 {
		t.Fatal("项目外的路径必须拒绝删除")
	}
}

func TestAllowedGuardsRoots(t *testing.T) {
	root := tempRoot(t)
	if !Allowed(filepath.Join(root, "media", "x.mp4.part"), cleanupRoots()) {
		t.Fatal("输出目录内应允许清理")
	}
	if Allowed(filepath.Join(os.TempDir(), "whatever"), cleanupRoots()) {
		t.Fatal("输出目录外必须拒绝")
	}
}

func TestTaskLeftoversMatchesByID(t *testing.T) {
	root := tempRoot(t)
	outDir := filepath.Join(root, "media")
	_ = os.MkdirAll(outDir, 0o755)
	write(t, filepath.Join(outDir, "one [sm9].mp4.part"), 5)
	write(t, filepath.Join(outDir, "two [sm8].mp4.part"), 5)

	got := TaskLeftovers(outDir, "sm9")
	if len(got) != 1 || filepath.Base(got[0]) != "one [sm9].mp4.part" {
		t.Fatalf("按编号筛选不对：%+v", got)
	}
}

// 12-12 一手复测：Scan 把整个 data/tmp 报成一项，Remove 原先对它直接
// RemoveAll，于是 bgutil PO 边车的 BotGuard 快照被连锅端；重铸要打
// jnn/Create（实测三次约 10 秒超时全失败），救援轮从此必挂且界面看不出原因。
// data/tmp 整项删除时必须逐子项删并跳过 data/tmp/bgutil-pot/。
func TestRemoveSparesPotBotguardSnapshot(t *testing.T) {
	tempRoot(t)
	tmp := config.TmpDir()
	if err := os.MkdirAll(PotSnapshotDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(PotSnapshotDir(), "botguard_snapshot.bin")
	write(t, snapshot, 1024)
	junk := filepath.Join(tmp, "orphan.bin")
	write(t, junk, 32)
	// 受保护目录下别的东西也不能被绕着删掉（比如边车自己新建的临时件）。
	side := filepath.Join(PotSnapshotDir(), "worker.tmp")
	write(t, side, 16)

	removed, freed, errs := Remove([]string{tmp}, cleanupRoots())
	if len(errs) != 0 {
		t.Fatalf("不该报错：%v", errs)
	}
	if removed != 1 || freed != 32 {
		t.Fatalf("只该清掉普通临时文件：removed=%d freed=%d", removed, freed)
	}
	for _, p := range []string{snapshot, side} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("BotGuard 运行时资产被删了：%s（%v）", p, err)
		}
	}
	if _, err := os.Stat(junk); !os.IsNotExist(err) {
		t.Error("普通临时文件没被清掉，保护范围过宽")
	}
	if _, err := os.Stat(tmp); err != nil {
		t.Error("data/tmp 本身要留着，容器不该被整目录删")
	}
}

// 对照组：受保护目录不在场时，data/tmp 整项删除照常把东西清干净。
func TestRemoveSweepsTmpWhenNoSnapshot(t *testing.T) {
	tempRoot(t)
	tmp := config.TmpDir()
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(tmp, "orphan.bin"), 8)
	removed, freed, errs := Remove([]string{tmp}, cleanupRoots())
	if len(errs) != 0 || removed != 1 || freed != 8 {
		t.Fatalf("干净时该照常清理：removed=%d freed=%d errs=%v", removed, freed, errs)
	}
}

// 精确传 data/tmp/updates/<组件> 或 data/tmp/bgutil-pot 时，不能绕过整目录清理
// 的逐子项保护直接 RemoveAll（升级包 / BotGuard 快照都是运行时资产）。
func TestProtectedScratchSubpathsCannotBeCleaned(t *testing.T) {
	tempRoot(t)
	tmp := config.TmpDir()
	updateStage := filepath.Join(tmp, "updates", "yt-dlp", "yt-dlp.exe")
	potSnapshot := filepath.Join(PotSnapshotDir(), "botguard_snapshot.bin")
	if err := os.MkdirAll(filepath.Dir(updateStage), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(PotSnapshotDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, updateStage, 2048)
	write(t, potSnapshot, 1024)
	for _, p := range []string{
		filepath.Join(tmp, "updates"),
		filepath.Join(tmp, "updates", "yt-dlp"),
		updateStage,
		PotSnapshotDir(),
		potSnapshot,
	} {
		if Cleanable(p, config.Settings{}) {
			t.Errorf("受保护子路径不该被清理器认领：%s", p)
		}
	}
	removed, _, errs := Remove([]string{
		filepath.Join(tmp, "updates", "yt-dlp"),
		PotSnapshotDir(),
	}, cleanupRoots())
	if removed != 0 || len(errs) != 2 {
		t.Fatalf("受保护子路径必须拒绝：removed=%d errs=%v", removed, errs)
	}
	for _, p := range []string{updateStage, potSnapshot} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("运行时资产被删了：%s（%v）", p, err)
		}
	}
}

// 受保护资产的**文件**子路径同样不能被 Remove 直接删掉（只在目录分支拦会漏）。
func TestProtectedScratchFilesCannotBeRemoved(t *testing.T) {
	tempRoot(t)
	stageFile := filepath.Join(config.TmpDir(), "updates", "yt-dlp", "yt-dlp.exe")
	potFile := filepath.Join(PotSnapshotDir(), "botguard_snapshot.bin")
	for _, p := range []string{stageFile, potFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, p, 512)
	}
	removed, _, errs := Remove([]string{stageFile, potFile}, cleanupRoots())
	if removed != 0 || len(errs) != 2 {
		t.Fatalf("受保护的文件子路径必须拒绝：removed=%d errs=%v", removed, errs)
	}
	for _, p := range []string{stageFile, potFile} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("受保护文件被删了：%s（%v）", p, err)
		}
	}
}

func cleanupRoots() []string { return Roots(config.Settings{}) }

func write(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.WriteFile(path, make([]byte, n), 0o644); err != nil {
		t.Fatalf("写测试文件失败：%v", err)
	}
}
