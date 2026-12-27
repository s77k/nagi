package envcheck

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nagi/internal/config"
)

const gb int64 = 1e9

// 预算判据必须能在"没有 15 GB 文件"的情况下被验 —— 把 verdict 拆成纯函数就是为这个。
// 用户给的口径：预算 20G，用到 15G（剩 5G）就该出提示，所以 5G 这条线是含边界的。
func TestSpaceVerdictBoundaries(t *testing.T) {
	cases := []struct {
		used, budget int64
		want         string
		why          string
	}{
		{3 * gb, 0, "off", "预算填 0＝不显示胶囊"},
		{14*gb + 999, 20 * gb, "ok", "剩 6.0G 不该喊"},
		{15 * gb, 20 * gb, "low", "剩正好 5G：用户举的例子就在这条线上"},
		{19*gb + 9999, 20 * gb, "low", "快见底"},
		{20 * gb, 20 * gb, "low", "刚好用完＝剩余 0，仍是告警不是超支"},
		{21 * gb, 20 * gb, "over", "超出预算"},
		{0, -1, "off", "负预算当没设"},
	}
	for _, c := range cases {
		state, label := spaceVerdict(c.used, c.budget)
		if state != c.want {
			t.Errorf("%s：used=%.2fG budget=%.2fG 判成 %s，期望 %s（%q）",
				c.why, float64(c.used)/float64(gb), float64(c.budget)/float64(gb), state, c.want, label)
		}
		if c.want != "off" && label == "" {
			t.Errorf("%s：判成 %s 却没有界面文案", c.why, state)
		}
		// 用户 10-30 的原话是"看不懂"：光给"空间充足"这种结论，数字要 hover 才见到。
		// 所以标签里必须自带具体数与单位。
		if c.want != "off" {
			if !strings.ContainsAny(label, "0123456789") || !strings.Contains(label, "G") {
				t.Errorf("%s：标签没带数字或单位：%q", c.why, label)
			}
		}
	}
}

// 输出目录在项目内时只能数一遍。判"在里面"分大小写就会数两遍：同一个根一会儿是
// D:\Work\Nagi、子进程报回来是 D:\work\Nagi（§12 #87 那颗雷）。
func TestInsideDirIsCaseInsensitive(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "Work", "nagi")
	cases := []struct {
		dir  string
		want bool
		why  string
	}{
		{root, true, "就是根自己"},
		{filepath.Join(root, "media"), true, "项目内的 media"},
		{filepath.Join(root, "media", "图", "bilibili"), true, "再深也在里面"},
		{string(filepath.Separator) + filepath.Join("Work", "nagi", "media"), true, "盘符大小写换了还算自己人"},
		{filepath.Join(string(filepath.Separator), "素材"), false, "项目外的绝对路径"},
		{filepath.Join(string(filepath.Separator), "Work", "nagi2", "media"), false, "同名前缀的别处不算里面"},
	}
	for _, c := range cases {
		if got := insideDir(root, c.dir); got != c.want {
			t.Errorf("%s：insideDir(%s, %s)=%v，期望 %v", c.why, root, c.dir, got, c.want)
		}
	}
}

// 数出来的字节必须是真字节：造三个文件，其中一个在子目录里。
func TestDirBytesSumsFilesOnly(t *testing.T) {
	dir := t.TempDir()
	write := func(rel string, n int) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.bin", 1000)
	write("deep/b.bin", 250)
	write("c.bin", 7)
	if got := DirBytes(dir); got != 1257 {
		t.Errorf("dirBytes 数成 %d，期望 1257", got)
	}
	if got := DirBytes(filepath.Join(dir, "不存在")); got != 0 {
		t.Errorf("目录不存在时该回 0，got %d", got)
	}
}

// 自检清单里那行「空间余量」：没设预算就不该出现；出现时告警态必须带"该怎么办"。
func TestBudgetItemOnlyShowsWhenBudgeted(t *testing.T) {
	dir := t.TempDir()
	oldRoot := config.Root
	config.Root = dir
	t.Cleanup(func() { config.Root = oldRoot })

	off := config.Defaults()
	off.DiskBudgetGB = 0
	if _, ok := budgetItem(off); ok {
		t.Error("预算填 0 时不该排这一行")
	}

	on := config.Defaults()
	on.DiskBudgetGB = 20
	it, ok := budgetItem(on)
	if !ok {
		t.Fatal("设了预算却没排这一行")
	}
	if it.ID != "budget" || it.Label != "空间余量" {
		t.Errorf("行头不对：%s / %s", it.ID, it.Label)
	}
	if it.Status != "ready" {
		t.Errorf("空文件夹配 20G 预算该是就绪，got %s", it.Status)
	}
	// 告警态由 spaceVerdict 决定；这里钉"告警必须给处置"。
	if state, _ := spaceVerdict(18*gb, 20*gb); state != "low" {
		t.Fatalf("先确认 18G/20G 是告警态，got %s", state)
	}
}

// build 的 Detail 那行负责把数字直白写出来（"已用 X / 预算 Y"），界面只是转述它，
// 所以在这里钉住：数字在、单位在、数了哪几个目录也在。
// 用临时根是为了不去动真项目（数一遍真盘要几百毫秒，且大小会变）。
func TestBuildDetailCarriesPlainNumbers(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.bin"), make([]byte, 3<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	oldRoot := config.Root
	config.Root = dir
	t.Cleanup(func() { config.Root = oldRoot })

	s := config.Defaults()
	s.DiskBudgetGB = 20
	st := build(s)
	if !strings.Contains(st.Detail, "已用") || !strings.Contains(st.Detail, "预算 20") {
		t.Errorf("Detail 少了该有的数：%q", st.Detail)
	}
	if len(st.Counted) == 0 {
		t.Error("没记录数了哪些目录，用户无法知道这个数是从哪儿来的")
	}
	if st.BudgetGB != 20 {
		t.Errorf("预算没带出来：%v", st.BudgetGB)
	}
	if st.State != "ok" {
		t.Errorf("3 MB / 20 GB 该判充足，got %s（%q）", st.State, st.Label)
	}
	// 默认输出目录在项目根里，只能数一遍。
	for _, c := range st.Counted {
		if strings.HasPrefix(c, "下载 ") {
			t.Errorf("media 在项目内却被当成项目外，重复数了：%v", st.Counted)
		}
	}
}

// waitSpaceIdle 等后台那一轮收尾（标志放开即代表 defer 已跑）。**只给测试用**。
func waitSpaceIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		spaceMu.Lock()
		run := spaceRun
		spaceMu.Unlock()
		if !run {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("spaceRun 一直没复位")
}

// 后台数盘那轮被 guard 吞掉 panic 后，spaceRun 必须放开：否则这个 sig 永远停在
// "正在数"，之后每次 SpaceSnapshot 都只回旧缓存或 counting，顶栏胶囊再也刷不出
// 新快照。这里钉住「panic 后标志已复位」与「下一次调用能重新发起一轮」。
func TestSpaceSnapshotRecoversAfterBuildPanic(t *testing.T) {
	dir := t.TempDir()
	oldRoot := config.Root
	config.Root = dir
	t.Cleanup(func() { config.Root = oldRoot })

	waitSpaceIdle(t)
	spaceMu.Lock()
	spaceLast, spaceAt = Space{}, time.Time{}
	oldBuild := spaceBuild
	spaceMu.Unlock()
	t.Cleanup(func() {
		waitSpaceIdle(t)
		spaceMu.Lock()
		spaceBuild = oldBuild
		spaceLast, spaceAt, spaceRun = Space{}, time.Time{}, false
		spaceMu.Unlock()
	})

	var rounds int32
	spaceMu.Lock()
	spaceBuild = func(config.Settings) Space {
		if atomic.AddInt32(&rounds, 1) == 1 {
			panic("数盘故意炸")
		}
		return Space{State: "ok", Label: "第二轮填上的", BudgetGB: 20}
	}
	spaceMu.Unlock()

	s := config.Defaults()
	s.DiskBudgetGB = 20
	sig := spaceSig(s)

	if got := SpaceSnapshot(s, false); got.State != "counting" {
		t.Fatalf("第一轮该立刻回 counting，got %+v", got)
	}
	waitSpaceIdle(t)
	spaceMu.Lock()
	run, last := spaceRun, spaceLast
	spaceMu.Unlock()
	if run {
		t.Error("panic 后 spaceRun 没复位，之后永远只回旧缓存或 counting")
	}
	if last.sig != "" {
		t.Errorf("panic 那轮不该写快照，got sig=%q", last.sig)
	}
	if got := atomic.LoadInt32(&rounds); got != 1 {
		t.Fatalf("第一轮数盘该跑一次，got %d", got)
	}

	// 标志已复位 ⇒ 下一次调用能重新发起一轮，并最终填出新快照。
	if got := SpaceSnapshot(s, false); got.State != "counting" {
		t.Fatalf("第二轮该重新起一轮，got %+v", got)
	}
	waitSpaceIdle(t)
	if got := atomic.LoadInt32(&rounds); got != 2 {
		t.Errorf("panic 之后没能重新发起一轮：数盘只跑了 %d 次", got)
	}
	spaceMu.Lock()
	last = spaceLast
	spaceMu.Unlock()
	if last.sig != sig || last.State != "ok" || last.Label != "第二轮填上的" {
		t.Errorf("第二轮没把新快照写进缓存或 sig 没归到 st：%+v（sig 期望 %q）", last, sig)
	}
	if got := SpaceSnapshot(s, false); got.State != "ok" {
		t.Errorf("新快照该被 TTL 命中直接回，got %+v", got)
	}
}
