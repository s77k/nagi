package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
)

// 删除出处记录要顺手清台账（11-06 改动，A-1）。
//
// archive.txt 的行尾键是 yt-dlp 视频号（external_id），不是记录编号 id —— 以前
// handleFileDelete 把 id 递给 ForgetArchive，台账里永远匹配不上，行清不掉，前端
// "删除记录后可以重新取同一链接" 的承诺落空（重提被「已在台账中」拦住）。变异体：
// 把 ForgetArchive(extID) 换回 ForgetArchive(id)，这两支必须红。
func TestFileDeleteClearsLedgerLineByExternalID(t *testing.T) {
	_, ts := contractServer(t)
	hdr := map[string]string{"X-nagi": "test"}

	// 台账两行：一行属于这条记录（external_id = a1deadbeef01），一行别人的。
	archive := config.ArchiveFile()
	body := "youtube a1deadbeef01\nyoutube keepline99\n"
	if err := os.WriteFile(archive, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// 出处记录：task_id = 记录编号，external_id = 视频号（台账键）。
	writeRec(t, "del-ledger-01", "a1deadbeef01", "del-ledger-01.mp4", "要删的那条")
	recPath := filepath.Join(config.ProvenanceDir(), "del-ledger-01.json")
	if _, err := os.Stat(recPath); err != nil {
		t.Fatalf("夹具没写上：%v", err)
	}

	code, out, _ := call(t, ts, "DELETE", "/api/files/del-ledger-01", "", hdr)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("删除记录应回 200 ok，实际 %d %v", code, out)
	}
	if _, err := os.Stat(recPath); !os.IsNotExist(err) {
		t.Errorf("记录文件该被删掉，stat err=%v", err)
	}
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatalf("台账读不回来了：%v", err)
	}
	got := string(raw)
	if strings.Contains(got, "a1deadbeef01") {
		t.Errorf("台账里 a1deadbeef01 那行没清掉（键必须是 external_id 而不是 id）：%q", got)
	}
	if !strings.Contains(got, "keepline99") {
		t.Errorf("别人的台账行被误伤：%q", got)
	}
}

// 图片记录没有 external_id（图片不进 yt-dlp 台账）：删除它不许动台账一个字节。
func TestFileDeleteLeavesLedgerAloneForImageRecord(t *testing.T) {
	_, ts := contractServer(t)
	hdr := map[string]string{"X-nagi": "test"}

	archive := config.ArchiveFile()
	ledger := "youtube keepline99\n"
	if err := os.WriteFile(archive, []byte(ledger), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{
		"task_id": "del-img-01", "title": "某图集", "kind": "images",
		"recorded_at": "2026-11-06 10:00:00",
		"output":      config.StorePath("图集夹"), "platform": "Twitter",
	}
	rawRec, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.ProvenanceDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	recPath := filepath.Join(config.ProvenanceDir(), "del-img-01.json")
	if err := os.WriteFile(recPath, rawRec, 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, _ := call(t, ts, "DELETE", "/api/files/del-img-01", "", hdr)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("删除图片记录应回 200 ok，实际 %d %v", code, out)
	}
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatalf("台账读不回来了：%v", err)
	}
	if !bytes.Equal(raw, []byte(ledger)) {
		t.Errorf("图片记录删除后台账必须原样（%q），实际 %q", ledger, string(raw))
	}
	if _, err := os.Stat(recPath); !os.IsNotExist(err) {
		t.Errorf("记录文件该被删掉，stat err=%v", err)
	}
}
