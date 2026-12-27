package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
)

// 维护区「清理选中」拿到的是扫描器按文件名认出来的残留，它分不清「三天前崩在
// 这儿的 .part」和「正在长个儿的 .part」。删错后者等于把录了几十分钟的东西端掉，
// 所以真删之前要按在跑的任务过一遍。
func TestLiveFragmentsOnlyCoversRunningTasks(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	e := New(func() config.Settings { return s })
	media := mustOutDir(t, s)

	runningDest := filepath.Join(media, "正在录 [lv1].mp4")
	doneDest := filepath.Join(media, "上次崩的 [lv2].mp4")
	for _, p := range []string{
		runningDest + ".part", runningDest + ".f137.mp4.part", runningDest + ".ytdl",
		doneDest + ".part",
	} {
		if err := os.WriteFile(p, make([]byte, 1024), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.tasks["run"] = &Task{ID: "run", Status: "running", tmps: []string{runningDest}}
	e.tasks["done"] = &Task{ID: "done", Status: "canceled", tmps: []string{doneDest}}

	want := map[string]bool{}
	for _, p := range e.LiveFragments() {
		want[strings.ToLower(filepath.Clean(p))] = true
	}
	for _, p := range []string{runningDest + ".part", runningDest + ".f137.mp4.part", runningDest + ".ytdl"} {
		if !want[strings.ToLower(filepath.Clean(p))] {
			t.Errorf("在跑任务的 %s 该算成正在写入", filepath.Base(p))
		}
	}
	if want[strings.ToLower(filepath.Clean(doneDest+".part"))] {
		t.Errorf("已经停掉的任务的 .part 也被列成正在写入，那就永远清不掉了")
	}
}

func TestKeepClearSparesLiveAndGuarded(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	e := New(func() config.Settings { return s })
	media := mustOutDir(t, s)

	dest := filepath.Join(media, "本场 [b1].mp4")
	live := dest + ".part"
	merging := filepath.Join(media, "在合并 [b2].p1.mp4.part")
	stale := filepath.Join(media, "三天前的 [b3].mp4.part")
	scratch := filepath.Join(media, "旧临时夹")
	for _, p := range []string{live, merging, stale} {
		if err := os.WriteFile(p, make([]byte, 512), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e.tasks["run"] = &Task{ID: "run", Status: "running", tmps: []string{dest}}
	e.protectFragments([]string{"[b2]"}) // 收尾协程给这一条目上的临时形态挂的牌子

	kept, skipped := e.KeepClear([]string{live, merging, stale, scratch})
	if len(kept) != 2 || kept[0] != stale || kept[1] != scratch {
		t.Errorf("只该留下没人在写的两份，实际 %v", kept)
	}
	if skipped != 2 {
		t.Errorf("该跳过 2 份（正在下载 1 + 正在合并 1），实际 %d", skipped)
	}

	// 牌子撤掉以后必须能清掉，否则等于永久豁免
	e.releaseFragments([]string{"[b2]"})
	kept2, _ := e.KeepClear([]string{merging})
	if len(kept2) != 1 {
		t.Errorf("合并完成后该放行，实际 %v", kept2)
	}
}

// 同一棵目录可能来自两种写法：注册表里的项目根是 D:\Work，yt-dlp 报回来的
// Destination 是 D:\work。直接字符串相等会漏判，那就是没有闸门。
func TestKeepClearComparesPathsCaseInsensitively(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	e := New(func() config.Settings { return s })
	media := mustOutDir(t, s)
	dest := filepath.Join(media, "本场 [b4].mp4")
	live := dest + ".part"
	if err := os.WriteFile(live, make([]byte, 512), 0o644); err != nil {
		t.Fatal(err)
	}
	e.tasks["run"] = &Task{ID: "run", Status: "running", tmps: []string{dest}}

	flipped := strings.ToUpper(live[:1]) + live[1:]
	if flipped == live {
		flipped = strings.ToLower(live[:1]) + live[1:]
	}
	if flipped == live {
		t.Skip("这条临时目录的首字母大小写换不动")
	}
	kept, skipped := e.KeepClear([]string{flipped})
	if skipped != 1 || len(kept) != 0 {
		t.Errorf("换个大小写就放行：kept=%v skipped=%d", kept, skipped)
	}
}
