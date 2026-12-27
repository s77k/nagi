package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func tempRootCfg(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := Root
	SetRoot(dir)
	t.Cleanup(func() { SetRoot(old) })
	EnsureDirs()
	return dir
}

// 搬迁要三件事同时成立：内容到新位置、旧位置清空、mtime 不动（定位成品与认封面都靠它）。
func TestMoveTreeMovesEverythingAndKeepsMtime(t *testing.T) {
	src := filepath.Join(t.TempDir(), "old")
	dst := filepath.Join(t.TempDir(), "new")
	if err := os.MkdirAll(filepath.Join(src, "纯视频", "条目"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(src, "纯视频", "条目", "a.mp4")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(file, when, when); err != nil {
		t.Fatal(err)
	}

	st, err := MoveTree(src, dst)
	if err != nil {
		t.Fatalf("搬迁失败：%v", err)
	}
	if st.Files != 1 || st.Bytes != 5 {
		t.Fatalf("统计不对：%+v", st)
	}
	got := filepath.Join(dst, "纯视频", "条目", "a.mp4")
	body, err := os.ReadFile(got)
	if err != nil || string(body) != "hello" {
		t.Fatalf("新位置没有内容：%v %q", err, body)
	}
	if info, err := os.Stat(got); err != nil || !info.ModTime().Equal(when) {
		t.Errorf("mtime 变了（会把旧素材认成新的）")
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("旧目录应已删掉，实际还在")
	}
}

// 新目录已有同名文件时，宁可多一份也不覆盖。
func TestMoveTreeNeverOverwrites(t *testing.T) {
	src := filepath.Join(t.TempDir(), "old")
	dst := filepath.Join(t.TempDir(), "new")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(src, "a.mp4"), []byte("old-one"), 0o644)
	os.WriteFile(filepath.Join(dst, "a.mp4"), []byte("already-here"), 0o644)

	if _, err := MoveTree(src, dst); err != nil {
		t.Fatalf("搬迁失败：%v", err)
	}
	keep, _ := os.ReadFile(filepath.Join(dst, "a.mp4"))
	dup, err := os.ReadFile(filepath.Join(dst, "a (2).mp4"))
	if string(keep) != "already-here" || err != nil || string(dup) != "old-one" {
		t.Fatalf("冲突处理不对：原=%q 新=%q err=%v", keep, dup, err)
	}
}

func TestMoveTreeNoopWhenSourceMissing(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "new")
	st, err := MoveTree(filepath.Join(t.TempDir(), "nope"), dst)
	if err != nil || st.Files != 0 {
		t.Fatalf("旧目录不存在时应安静地什么都不做：%+v %v", st, err)
	}
}

// 前一条路必须卡住：新目录落在旧目录里面时，`ReadDir(旧)` 会数到新目录本身，
// 一层套一层。11-03 变异实测：把这道闸拿掉跑这支测试，它不报错也不返回，而是在
// 临时目录里连建 **6941 层** `素材2\素材2\…`（最深一条路径 27,841 字符），素材被
// 一层层往里拖、永远落不了地；跨盘那种"先复制再删源"的分支还会每层抄一份。
// ⚠ 所以这支测试在回归时会**卡住**而不是立刻红 —— 跑的时候请带 -timeout。
func TestMoveTreeRefusesNestedTarget(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "media")
	dst := filepath.Join(src, "素材2") // 就在旧目录肚子里
	if err := os.MkdirAll(filepath.Join(src, "纯视频", "条目"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(src, "纯视频", "条目", "a.mp4")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 真实流程里校验那一步已经先把新目录建出来了，这里照那个状态摆。
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := MoveTree(src, dst)
	if !errors.Is(err, ErrNestedMove) {
		t.Fatalf("嵌套必须拒掉，实际 err=%v 统计=%+v", err, st)
	}
	if st.Files != 0 || st.Bytes != 0 {
		t.Errorf("拒掉就等于没搬，统计必须是 0：%+v", st)
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("旧目录里的文件被动了： %v", err)
	}
	if _, err := os.Stat(dst); err != nil {
		t.Errorf("新目录不该被删（那不是 MoveTree 的活）：%v", err)
	}
	// 一层套一层的那种嵌套目录绝对不能出现。
	if _, err := os.Stat(filepath.Join(dst, "素材2")); !os.IsNotExist(err) {
		t.Errorf("套娃目录被创建出来了：%v", err)
	}
}

// 反方向是合法的：旧目录本来就在新目录里（比如从 media\直播录制 改成 media），
// 内容往上提一层，旧壳收掉。
func TestMoveTreeAllowsMovingUpOneLevel(t *testing.T) {
	base := t.TempDir()
	dst := filepath.Join(base, "media")
	src := filepath.Join(dst, "直播录制")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := MoveTree(src, dst)
	if err != nil || st.Files != 1 {
		t.Fatalf("往上提一层该正常搬：%+v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a.mp4")); err != nil {
		t.Errorf("文件没提到新位置：%v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("旧壳没收掉")
	}
}

// 同一个目录有好几种写法，解析之后必须认得出是同一个（不认就会空转搬一遍 + 刷 mtime）。
func TestSamePathFoldsSpellings(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "media")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	same := []struct{ a, b string }{
		{sub, sub},
		{sub, sub + "\\"},
		{sub, sub + `.`},
		{sub, filepath.Join(sub, "子目录", "..")},
		{sub, filepath.ToSlash(sub)},
		{sub, strings.ToUpper(sub)},
		{`media`, `media`},
	}
	for _, c := range same {
		if !SamePath(c.a, c.b) {
			t.Errorf("同一个目录没认出来：%q vs %q", c.a, c.b)
		}
	}
	diff := []struct{ a, b string }{
		{sub, filepath.Join(dir, "media2")},
		{sub, filepath.Join(dir, "media子")},
		{`D:\素材`, `D:\素材2`},
	}
	for _, c := range diff {
		if SamePath(c.a, c.b) {
			t.Errorf("两个不同目录被判成同一个：%q vs %q", c.a, c.b)
		}
	}
}

// 新旧其实是同一个目录时（他敲了另一种写法）：MoveTree 必须空手回来 —— 一个文件
// 都不计数、源目录原地不动。以前它会逐个"改名到它自己所在的位置"，数出一大堆
// "已搬 N 个文件"，接着把出处记录全部重写一遍。
func TestMoveTreeNoOpsWhenTargetIsSameDirectory(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "media")
	for _, rel := range []string{`图\a.jpg`, `纯视频\b.mp4`, `直播录制\c.mp4`} {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := mtimeOf(t, filepath.Join(src, "图", "a.jpg"))

	st, err := MoveTree(src, src+`.`) // 同一个目录，另一种写法
	if err != nil {
		t.Fatalf("该安静地当没这事：%v", err)
	}
	if st.Files != 0 || st.Bytes != 0 {
		t.Errorf("空转也该报 0 个文件：%+v", st)
	}
	if _, err := os.Stat(filepath.Join(src, "图", "a.jpg")); err != nil {
		t.Errorf("文件被动了：%v", err)
	}
	if got := mtimeOf(t, filepath.Join(src, "图", "a.jpg")); !got.Equal(before) {
		t.Errorf("mtime 被刷了：%v → %v", before, got)
	}
}

func mtimeOf(t *testing.T, p string) time.Time {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.ModTime()
}

// 嵌套判定的边界：相等不算"在里面"（那是 SamePath 的活），同前缀的邻居不算孩子，
// 大小写与正反斜杠都不影响结论。
func TestDirInsideBoundaries(t *testing.T) {
	cases := []struct {
		ancestor, p string
		want        bool
	}{
		{`D:\素材`, `D:\素材\子目录`, true},
		{`D:\素材`, `D:\素材\a\b`, true},
		{`D:\素材`, `D:/素材/子目录`, true},
		{`D:\素材`, `d:\素材\子目录`, true},
		{`D:\素材`, `D:\素材`, false},
		{`D:\素材`, `D:\素材2`, false},
		{`D:\素材`, `D:\素材2\a`, false},
		{`D:\素材`, `E:\素材\a`, false},
		{`D:\素材`, `D:\`, false},
	}
	for _, c := range cases {
		if got := DirInside(c.ancestor, c.p); got != c.want {
			t.Errorf("DirInside(%q, %q)=%v，应为 %v", c.ancestor, c.p, got, c.want)
		}
	}
}

func TestDirUsageCounts(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "a.bin"), make([]byte, 10), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "b.bin"), make([]byte, 5), 0o644)
	f, b := DirUsage(dir)
	if f != 2 || b != 15 {
		t.Fatalf("应数出 2 个文件 15 字节，实际 %d / %d", f, b)
	}
}

// 前缀折叠必须卡分隔符：D:\素材2 不是 D:\素材 的子目录。
func TestRebasePathBoundaries(t *testing.T) {
	cases := []struct {
		old, neu, in string
		want         string
		ok           bool
	}{
		{`D:\素材`, `E:\素材`, `D:\素材\a.mp4`, `E:\素材\a.mp4`, true},
		{`D:\素材`, `E:\素材`, `d:\素材\图\b.jpg`, `E:\素材\图\b.jpg`, true},
		{`D:\素材`, `E:\素材`, `D:\素材`, `E:\素材`, true},
		{`D:\素材`, `E:\素材`, `D:\素材2\a.mp4`, ``, false},
		// RebasePath 只吃绝对路径（相对形式由调用方先用 ProductPath 折好）——
		// 这里留一条反向钉：递进来一条相对的必须直接拒，不许猜它指哪儿。
		{`D:\素材`, `E:\素材`, `media\a.mp4`, ``, false},
	}
	for _, c := range cases {
		got, ok := RebasePath(c.old, c.neu, c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("RebasePath(%q)=%q,%v；应为 %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// 只改真正落在旧目录里的那些记录；其余字段留着，别的目录不碰。
//
// 以前这里断言"相对路径不该动"，而**相对路径恰恰是项目内记录的正常
// 形状**（StorePath 故意这么存）。搬到新目录后旧位置被 MoveTree 删空，那条记录
// 下次开机就被对账当"成品没了"删掉 —— 文件明明跟着搬过去了。现在两种形状都要改，
// 改完再按同一套规矩落回去：还在项目内就继续存相对，跑到盘外才存绝对。
func TestRebaseProvenanceFollowsBothPathShapes(t *testing.T) {
	root := tempRootCfg(t)
	oldRoot := filepath.Join(root, "media")
	newRoot := filepath.Join(root, "素材2")
	write := func(name string, rec map[string]any) {
		body, _ := json.Marshal(rec)
		if err := os.WriteFile(filepath.Join(ProvenanceDir(), name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 相对形式（新记录的主流形状），正反斜杠都得认。
	write("rel.json", map[string]any{"output": `media\纯视频\a.mp4`, "bytes": 12})
	write("fwd.json", map[string]any{"output": "media/图/b.jpg"})
	// 绝对形式（搬家前的老记录），新位置还在项目内 ⇒ 应折回相对。
	write("abs.json", map[string]any{"output": filepath.Join(oldRoot, "直播录制", "c.mp4")})
	// 图片集的 output 是目录，一样要跟。
	write("img.json", map[string]any{"kind": "images", "output": `media\图\某图集`, "count": 3})
	// 不在旧目录下的不许动。
	write("other.json", map[string]any{"output": `C:\别处\d.mp4`})

	changed, failed, err := RebaseProvenance(oldRoot, newRoot)
	if err != nil || len(failed) > 0 {
		t.Fatalf("rebase 报错：%v / %v", err, failed)
	}
	if changed != 4 {
		t.Fatalf("应改成 4 条，实际 %d", changed)
	}
	read := func(name string) map[string]any {
		raw, _ := os.ReadFile(filepath.Join(ProvenanceDir(), name))
		var m map[string]any
		json.Unmarshal(raw, &m)
		return m
	}
	want := map[string]string{
		"rel.json": `素材2\纯视频\a.mp4`,
		"fwd.json": `素材2\图\b.jpg`,
		"abs.json": `素材2\直播录制\c.mp4`,
		"img.json": `素材2\图\某图集`,
	}
	for name, w := range want {
		if got := read(name)["output"]; got != w {
			t.Errorf("%s 没改对：%v（应为 %v）", name, got, w)
		}
	}
	if got := read("other.json")["output"]; got != `C:\别处\d.mp4` {
		t.Errorf("旧目录之外的记录被动了：%v", got)
	}
	if got := read("rel.json")["bytes"]; got != float64(12) {
		t.Errorf("其它字段被丢了：%v", got)
	}
	if got := read("img.json")["kind"]; got != "images" {
		t.Errorf("kind 字段被丢了：%v", got)
	}
}

// 产物目录搬到**项目外**（他真会选 E: 盘）：记录里要落回绝对路径，
// 因为相对项目根那种写法根本指不到盘外去。
func TestRebaseProvenanceToOutsideProjectStoresAbsolute(t *testing.T) {
	root := tempRootCfg(t)
	oldRoot := filepath.Join(root, "media")
	newRoot := `Z:\素材`
	body, _ := json.Marshal(map[string]any{"output": `media\纯视频\a.mp4`})
	if err := os.WriteFile(filepath.Join(ProvenanceDir(), "rel.json"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	changed, failed, err := RebaseProvenance(oldRoot, newRoot)
	if err != nil || len(failed) > 0 || changed != 1 {
		t.Fatalf("应改 1 条：%d %v %v", changed, failed, err)
	}
	raw, _ := os.ReadFile(filepath.Join(ProvenanceDir(), "rel.json"))
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if got := m["output"]; got != `Z:\素材\纯视频\a.mp4` {
		t.Errorf("盘外要存绝对路径，实际：%v", got)
	}
}
