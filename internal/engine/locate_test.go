package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
	"nagi/internal/naming"
)

// 一条目一文件夹之后成品在 outDir 的**第二层**，而 stdout 里那串路径在中日文标题下
// 可能被 ANSI 码页弄坏（10-30 实测：215 MB 的成品被判 missing_output）。
// 这两件事叠起来时，locate 必须还能靠 ASCII 的 [id] 标记把文件找出来。
func TestLocateFindsProductInsideItemFolder(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	id := "8ah8lWXiL_c"
	item := filepath.Join(outDir, "纯视频", "youtube", "【生配信】某节目"+naming.Marker(id))
	p := filepath.Join(item, "【生配信】某节目！【2026年10月29日】.mp4")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(func() config.Settings { return s })
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", Site: "youtube", Meta: model.Meta{ExternalID: id}}
	e.mu.Unlock()

	// produced 故意给空：这就是"stdout 那串路径没用"的最坏情况。
	if got := e.locate("t", nil, s); got != p {
		t.Errorf("没在条目夹里找到成品：got %q want %q", got, p)
	}
}

// 多个候选时取最新的那个（同一场直播录过两遍是常事），并且 .part / 非媒体文件不能算。
func TestLocatePicksNewestAndSkipsFragments(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, _ := config.OutputDir(s)
	id := "abc123"
	item := filepath.Join(outDir, "直播录制", "nicovideo", "节目"+naming.Marker(id))
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(item, "节目旧"+naming.Marker(id)+".mp4")
	fresh := filepath.Join(item, "节目新"+naming.Marker(id)+".mp4")
	junk := filepath.Join(item, "节目半成品"+naming.Marker(id)+".mp4.part")
	text := filepath.Join(item, "_src"+naming.Marker(id)+".txt")
	for _, f := range []string{old, fresh, junk, text} {
		if err := os.WriteFile(f, []byte("y"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	boom := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, boom, boom); err != nil {
		t.Fatal(err)
	}

	e := New(func() config.Settings { return s })
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", Meta: model.Meta{ExternalID: id}}
	e.mu.Unlock()

	if got := e.locate("t", nil, s); got != fresh {
		t.Errorf("该取最新那份成品：got %q want %q", got, fresh)
	}
}

// 「台账命中、盘上有成品」这一支以前根本不写出处记录，于是素材库永远看不见那份文件
// （10-30 那条 215 MB 的成品就是这么"在盘上但找不到"的）。现在补一条，
// 而且反复收尾不该补出第二条重复记录。
func TestFinishRegistersSkippedProductOnlyOnce(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, err := config.OutputDir(s)
	if err != nil {
		t.Fatal(err)
	}
	id := "rec9123"
	item := filepath.Join(outDir, "纯视频", "youtube", "节目"+naming.Marker(id))
	product := filepath.Join(item, "节目.mp4")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(product, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := New(func() config.Settings { return s })
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", Site: "youtube",
		StageSpans: map[string]float64{}, // setStage 要往里写，入队时本来就会建好
		URL:        "https://www.youtube.com/watch?v=" + id,
		Meta:       model.Meta{ExternalID: id, Title: "节目"}}
	e.tasks["t"].skipped = true // 台账里已经记过 ⇒ produced 是空的
	e.mu.Unlock()

	e.finish("t", s, nil)
	if n := recordsFor(product); n != 1 {
		t.Fatalf("补登记后该有 1 条出处记录，实际 %d 条", n)
	}
	e.finish("t", s, nil)
	if n := recordsFor(product); n != 1 {
		t.Errorf("重复收尾补出了 %d 条重复记录（素材库会出现两个同名条目）", n)
	}
}

func recordsFor(dest string) int {
	n := 0
	entries, err := os.ReadDir(config.ProvenanceDir())
	if err != nil {
		return 0
	}
	want := strings.ToLower(filepath.Clean(dest))
	for _, ent := range entries {
		raw, err := os.ReadFile(filepath.Join(config.ProvenanceDir(), ent.Name()))
		if err != nil {
			continue
		}
		var rec map[string]any
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		out, _ := rec["output"].(string)
		if strings.ToLower(filepath.Clean(config.ProductPath(out))) == want {
			n++
		}
	}
	return n
}

// yt-dlp 报回来的路径能 stat 上时，仍以它为准（递归扫只是兜底）。
func TestLocateTrustsProducedPathWhenItExists(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	outDir, _ := config.OutputDir(s)
	item := filepath.Join(outDir, "纯视频", "youtube", "节目 [zzz9]")
	if err := os.MkdirAll(item, 0o755); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(item, "节目 [zzz9].mp4")
	trustMe := filepath.Join(t.TempDir(), "别的文件夹", "真成品 [zzz9].mp4")
	for _, f := range []string{real, trustMe} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("z"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e := New(func() config.Settings { return s })
	e.mu.Lock()
	e.tasks["t"] = &Task{ID: "t", Meta: model.Meta{ExternalID: "zzz9"}}
	e.mu.Unlock()

	if got := e.locate("t", []string{"坏的一条 [zzz9].mp4", trustMe}, s); got != trustMe {
		t.Errorf("produced 里有一条真实存在时不该去扫目录：got %q want %q", got, trustMe)
	}
	// produced 全是死的（乱码/被合并器删掉的中间文件）→ 必须退回目录扫，
	// 而不是像 10-30 那次那样直接报"没有输出文件"。
	if got := e.locate("t", []string{"D:\\不存在\\节目 [zzz9].mp4"}, s); got != real {
		t.Errorf("produced 全是死路径时该退回递归扫：got %q want %q", got, real)
	}
}
