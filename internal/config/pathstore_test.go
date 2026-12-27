package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func moveRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	old := Root
	SetRoot(root)
	t.Cleanup(func() { SetRoot(old) })
	return root
}

// 记录里存绝对路径，等于把"这个项目住在哪儿"烧进了数据：整个文件夹改名、换盘
// 搬走以后，文件明明跟着一起走了，素材库却把它报成"已不在原位置"。
func TestStorePathKeepsProjectPathsRelativeToRoot(t *testing.T) {
	root := moveRoot(t)
	media := filepath.Join(root, "media", "纯视频", "youtube", "标题 [abc]")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(media, "标题-p1.mp4")

	got := StorePath(good)
	if filepath.IsAbs(got) {
		t.Fatalf("项目内的成品该存成相对路径，实际 %q", got)
	}
	wantRel := filepath.Join("media", "纯视频", "youtube", "标题 [abc]", "标题-p1.mp4")
	if filepath.Clean(got) != wantRel {
		t.Errorf("相对形式不对：期望 %q，实际 %q", wantRel, got)
	}
	// 相对形式必须能按当前根原样拼回去
	if back := ProductPath(got); back != filepath.Clean(good) {
		t.Errorf("拼回当前根失败了：期望 %q，实际 %q", filepath.Clean(good), back)
	}

	// 项目外的路径不许被"相对化"：那是用户自己把输出目录设到别处，
	// 猜它跟着哪个根走一定是错的。
	out := filepath.Join(filepath.Dir(root), "别人的目录", "x.mp4")
	if got := StorePath(out); !filepath.IsAbs(got) {
		t.Errorf("项目外的路径该原样存绝对，实际 %q", got)
	}
	if got := StorePath(""); got != "" {
		t.Errorf("空路径该回空，实际 %q", got)
	}
}

// 老记录（绝对路径）的三种下场：还在原地→原样用；跟着文件夹搬走了→按尾巴接到
// 当前根下；哪儿都没有→照实返回，让界面说"不在"，不猜一个可能错的位置。
func TestProductPathHandlesLegacyAbsoluteRecords(t *testing.T) {
	root := moveRoot(t)
	rel := filepath.Join("media", "图", "twitter", "某推 [t1]", "001-a.jpg")
	real := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// ① 搬家前的样子：绝对路径本身就在盘上 → 一个字都不改
	if got := ProductPath(real); got != filepath.Clean(real) {
		t.Errorf("路径还在就该原样用：期望 %q，实际 %q", filepath.Clean(real), got)
	}

	// ② 文件夹被改名/换盘：记录里那个根已经不存在了，尾巴能在当前根下找到
	oldRoot := filepath.Join(filepath.Dir(root), "OldRoot")
	stale := filepath.Join(oldRoot, rel)
	got := ProductPath(stale)
	if got != filepath.Clean(real) {
		t.Errorf("搬家后该接到当前根：%q → 期望 %q，实际 %q", stale, filepath.Clean(real), got)
	}

	// ③ 哪儿都没有 → 不许瞎猜
	ghost := filepath.Join(oldRoot, "media", "并不存在", "z.mp4")
	if got := ProductPath(ghost); got != filepath.Clean(ghost) {
		t.Errorf("找不到时该原样返回，实际 %q", got)
	}

	// ④ 空串与相对形式
	if ProductPath("") != "" {
		t.Error("空路径该回空")
	}
	if got := ProductPath(rel); got != filepath.Clean(real) {
		t.Errorf("相对形式没按当前根拼回去：%q", got)
	}
}

// 同一棵目录，大小写可能来自两种写法（注册表里的根 D:\Work、子进程报回来的
// D:\work）。分大小写就把项目内的文件当成"在根外面"，相对化白做。
func TestStorePathIgnoresDriveLetterCase(t *testing.T) {
	root := moveRoot(t)
	media := filepath.Join(root, "media", "直播录制", "nicovideo", "节目 [lv1]")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(media, "节目-p1.mp4")
	flipped := strings.ToLower(f[:1]) + f[1:]
	if flipped == f {
		flipped = strings.ToUpper(f[:1]) + f[1:]
	}
	if flipped == f {
		t.Skip("这条临时目录的首字母大小写换不动")
	}
	if got := StorePath(flipped); filepath.IsAbs(got) {
		t.Errorf("只换个盘符大小写就不认是自己人了，还存成绝对：%q", got)
	}
}

// PO token 边车没有"缓存目录"的命令行开关，只认 XDG_CACHE_HOME。不管它就把设备
// 指纹写进 ~\.cache —— 那不是"拷走整个文件夹"能带走的东西。
func TestChildEnvPutsTheSidecarCacheInsideTheFolder(t *testing.T) {
	moveRoot(t)
	t.Setenv("XDG_CACHE_HOME", `C:\Users\someone\.cache`)

	env := ChildEnv()
	want := "XDG_CACHE_HOME=" + CacheDir()
	var got string
	hostLeft := false
	for _, kv := range env {
		if kv == want {
			got = kv
		}
		if strings.EqualFold(kv, `XDG_CACHE_HOME=C:\Users\someone\.cache`) {
			hostLeft = true
		}
	}
	if got == "" {
		t.Fatalf("没有把缓存目录指进项目（期望 %s）", want)
	}
	if hostLeft {
		t.Error("宿主的 XDG_CACHE_HOME 没被换掉，新值会被旧值盖住")
	}
	if _, err := os.Stat(CacheDir()); err != nil {
		t.Errorf("缓存目录该由 ChildEnv 顺手建出来：%v", err)
	}
	if !strings.HasPrefix(CacheDir(), DataDir()) {
		t.Errorf("缓存目录该在 data 下面：%s", CacheDir())
	}
}
