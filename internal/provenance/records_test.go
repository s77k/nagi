package provenance

import (
	"os"
	"path/filepath"
	"testing"
)

func writeRec(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEachSkipsBadEntriesAndKeepsOrder(t *testing.T) {
	dir := t.TempDir()
	writeRec(t, dir, "a.json", `{"output":"media/a.mp4","recorded_at":"2026-01-01"}`)
	writeRec(t, dir, "b.JSON", `{"output":"media/b.mp4"}`)
	writeRec(t, dir, "bad.json", `not json`)
	writeRec(t, dir, "null.json", `null`)
	writeRec(t, dir, "array.json", `[1,2]`)
	writeRec(t, dir, "scalar.json", `"hello"`)
	writeRec(t, dir, "note.txt", `{"output":"media/no.txt"}`)
	if err := os.Mkdir(filepath.Join(dir, "folder.json"), 0o755); err != nil {
		t.Fatal(err)
	}

	var got []string
	n := Each(dir, func(e Entry) bool {
		got = append(got, e.ID+"|"+Field(e, "output"))
		return true
	})
	// 列表、封面与删除共用不带后缀的 ID。
	want := []string{"a|media/a.mp4", "b|media/b.mp4"}
	if n != len(want) {
		t.Fatalf("计数 = %d，要 %d", n, len(want))
	}
	if len(got) != len(want) {
		t.Fatalf("记录 = %v，要 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 条 = %q，要 %q（全部：%v）", i, got[i], want[i], got)
		}
	}
}

func TestEachEarlyStopAndMissingDir(t *testing.T) {
	dir := t.TempDir()
	writeRec(t, dir, "a.json", `{"output":"a"}`)
	writeRec(t, dir, "b.json", `{"output":"b"}`)
	writeRec(t, dir, "c.json", `{"output":"c"}`)
	var seen []string
	n := Each(dir, func(e Entry) bool {
		seen = append(seen, e.ID)
		return e.ID != "b"
	})
	if n != 2 || len(seen) != 2 || seen[0] != "a" || seen[1] != "b" {
		t.Fatalf("提前停止失效：n=%d seen=%v", n, seen)
	}
	if got := Each(filepath.Join(dir, "missing"), func(Entry) bool {
		t.Fatal("目录不存在时不该回调")
		return true
	}); got != 0 {
		t.Fatalf("不存在目录返回 %d，要 0", got)
	}
}

func TestEachEmptyDir(t *testing.T) {
	dir := t.TempDir()
	if got := Each(dir, func(Entry) bool {
		t.Fatal("空目录不该回调")
		return true
	}); got != 0 {
		t.Fatalf("空目录返回 %d，要 0", got)
	}
}

func TestFieldToleratesMissingAndWrongType(t *testing.T) {
	e := Entry{ID: "x", Data: map[string]any{"output": 42, "empty": ""}}
	if got := Field(e, "output"); got != "" {
		t.Fatalf("类型不符应返回空串，得 %q", got)
	}
	if got := Field(e, "empty"); got != "" {
		t.Fatalf("空串应原样返回空串，得 %q", got)
	}
	if got := Field(Entry{ID: "y"}, "output"); got != "" {
		t.Fatalf("nil Data 应返回空串，得 %q", got)
	}
}
