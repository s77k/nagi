package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
)

// 旧 handleFiles 自己写了一遍「ReadDir → 滤 .json → ReadFile → Unmarshal」，
// 且对内容为 null 的 .json 会拿到 nil map 再写 rec["id"] 而 panic ——
// recoverToLog 兜住进程，/api/files 却整块 500。公共迭代器从口径上跳过
// null，这支测试把「一条坏记录不拖垮整块接口」钉成契约。
func TestFilesSkipsBadProvenanceRecords(t *testing.T) {
	_, ts := contractServer(t)
	dir := config.ProvenanceDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建不了记录目录：%v", err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("写 %s 失败：%v", name, err)
		}
	}
	write("a-null.json", "null")
	write("b-broken.json", "{not json")
	write("c-array.json", "[1,2,3]")
	write("d-string.json", `"hello"`)
	write("e.txt", `{"output":"x"}`)
	if err := os.MkdirAll(filepath.Join(dir, "sub.json"), 0o755); err != nil {
		t.Fatalf("建子目录失败：%v", err)
	}
	write("ok.json", `{"output":"media/a.mp4","recorded_at":"2026-01-01"}`)

	code, out, _ := call(t, ts, "GET", "/api/files", "", nil)
	if code != http.StatusOK {
		t.Fatalf("坏记录不该让 /api/files 整块 500，实际 %d", code)
	}
	recs, _ := out["records"].([]any)
	if len(recs) != 1 {
		t.Fatalf("只应回 1 条合法记录，实际 %d 条：%v", len(recs), recs)
	}
	if total, _ := out["total"].(float64); total != 1 {
		t.Errorf("total 应为 1，实际 %v", out["total"])
	}
	r0, _ := recs[0].(map[string]any)
	if r0["id"] != "ok" {
		t.Errorf("记录编号应取文件名 ok，实际 %v", r0["id"])
	}
	if want := filepath.Join(config.Root, "media", "a.mp4"); r0["output"] != want {
		t.Errorf("output 应折成当前绝对路径 %q，实际 %v", want, r0["output"])
	}
	if r0["exists"] != false {
		t.Errorf("文件不在盘上，exists 应为 false，实际 %v", r0["exists"])
	}
}

// 接入公共迭代器后，后处理语义必须逐条不变：按 recorded_at 倒序、total 在
// 300 条截断之前取、响应形状仍是 {"records":[...],"total":...}。
func TestFilesKeepsOrderTotalAndTruncation(t *testing.T) {
	_, ts := contractServer(t)
	dir := config.ProvenanceDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建不了记录目录：%v", err)
	}
	const n = 305
	for i := 0; i < n; i++ {
		rec := fmt.Sprintf(`{"output":"media/x.mp4","recorded_at":"2026-01-01 %04d"}`, i)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("r%03d.json", i)), []byte(rec), 0o644); err != nil {
			t.Fatalf("写第 %d 条失败：%v", i, err)
		}
	}
	code, out, _ := call(t, ts, "GET", "/api/files", "", nil)
	if code != http.StatusOK {
		t.Fatalf("/api/files 应回 200，实际 %d", code)
	}
	recs, _ := out["records"].([]any)
	if len(recs) != 300 {
		t.Errorf("超过 300 应截断到 300，实际 %d", len(recs))
	}
	if total, _ := out["total"].(float64); total != n {
		t.Errorf("total 必须在截断前取（应为 %d），实际 %v", n, out["total"])
	}
	first, _ := recs[0].(map[string]any)
	if first["recorded_at"] != "2026-01-01 0304" {
		t.Errorf("应按 recorded_at 倒序，第一条是 %v", first["recorded_at"])
	}
	last, _ := recs[len(recs)-1].(map[string]any)
	if last["recorded_at"] != "2026-01-01 0005" {
		t.Errorf("截断后最后一条应是 0005，实际 %v", last["recorded_at"])
	}
}
