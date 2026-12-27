package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"nagi/internal/config"
)

var nagiHdr = map[string]string{"X-nagi": "test"}

// 换产物目录时，新目录落在旧目录里面 —— 文件搬不成（旧目录要搬进它自己肚子里）。
// 这时候的正确做法不是回 500 拦住他，而是：目录照改、文件留在原地、并且把为什么
// 少搬了说给他听。设置接口自己也要挡这一道，不能只靠前端先看一眼 dir-preview
// （11-03 体检 N-1）。
func TestSettingsNestedDirSavesPathButMovesNothing(t *testing.T) {
	s, ts := contractServer(t)
	root := config.Root
	oldDir := filepath.Join(root, "media")
	newDir := filepath.Join(oldDir, "素材2")
	if err := os.MkdirAll(filepath.Join(oldDir, "纯视频", "条目"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(oldDir, "纯视频", "条目", "a.mp4")
	if err := os.WriteFile(keep, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 真实流程里校验那一步已经先把新目录建出来了。
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"output_dir":` + strconv.Quote(newDir) + `,"move_files":true}`

	code, out, _ := call(t, ts, "POST", "/api/settings", body, nagiHdr)
	if code != http.StatusOK {
		t.Fatalf("嵌套不该把保存整个拦死：%d %v", code, out)
	}
	if out["move_note"] == nil || out["move_note"] == "" {
		t.Errorf("没告诉他为什么没搬：%v", out)
	}
	if got := out["moved_files"]; got != nil && got != float64(0) {
		t.Errorf("不该搬成任何文件：%v", got)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("旧目录里的素材被动了：%v", err)
	}
	if _, err := os.Stat(filepath.Join(newDir, "素材2")); !os.IsNotExist(err) {
		t.Errorf("套娃目录被建出来了")
	}
	// 目录这件事本身要真的存进去，否则"只改保存位置"是句空话。
	if s.Settings().OutputDir != newDir {
		t.Errorf("保存位置没改掉：%q", s.Settings().OutputDir)
	}
	raw, err := os.ReadFile(filepath.Join(config.DataDir(), "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk map[string]any
	if json.Unmarshal(raw, &onDisk) != nil {
		t.Fatalf("settings.json 读不回来：%s", raw)
	}
	if onDisk["output_dir"] != newDir {
		t.Errorf("盘上的保存位置没改：%v", onDisk["output_dir"])
	}
}

// dir-preview 要把"嵌套"这件事单独说出来：前端据此不摆"搬不搬"的三选一
// （摆了也只有一项是真话）。
func TestDirPreviewReportsNestedAndSame(t *testing.T) {
	_, ts := contractServer(t)
	root := config.Root
	media := filepath.Join(root, "media")
	if err := os.MkdirAll(filepath.Join(media, "图"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(media, "图", "a.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, _ := call(t, ts, "GET",
		"/api/settings/dir-preview?path="+url.QueryEscape(filepath.Join(media, "素材2")), "", nagiHdr)
	if code != http.StatusOK {
		t.Fatalf("预览失败：%d %v", code, out)
	}
	if out["nested"] != true {
		t.Errorf("嵌套没报出来：%v", out)
	}
	if out["files"] != float64(1) {
		t.Errorf("旧目录里的文件数不对：%v", out["files"])
	}

	_, same, _ := call(t, ts, "GET", "/api/settings/dir-preview?path="+url.QueryEscape(media), "", nagiHdr)
	if same["same"] != true || same["nested"] != false {
		t.Errorf("同一个目录应报 same=true / nested=false：%v", same)
	}

	_, far, _ := call(t, ts, "GET", "/api/settings/dir-preview?path="+url.QueryEscape(filepath.Join(root, "素材2")), "", nagiHdr)
	if far["nested"] != false || far["same"] != false {
		t.Errorf("项目内的另一个目录不该算嵌套也不该算同一个：%v", far)
	}
}

// 把保存目录改成**旧目录的上一层**（他截图里改的是 D:\）：合法，但结果要把话说完 ——
// 分类夹会直接摊到新目录下。dir-preview 得回 outer 与最外面那几个夹子的名字。
func TestDirPreviewReportsMovingUpWithTopDirs(t *testing.T) {
	_, ts := contractServer(t)
	root := config.Root
	media := filepath.Join(root, "media")
	for _, d := range []string{"图", "纯视频", "直播录制"} {
		if err := os.MkdirAll(filepath.Join(media, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(media, "图", "a.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, out, _ := call(t, ts, "GET", "/api/settings/dir-preview?path="+url.QueryEscape(root), "", nagiHdr)
	if out["outer"] != true {
		t.Fatalf("旧目录在新目录里面应报 outer：%v", out)
	}
	if out["nested"] != false {
		t.Errorf("上提一层不是嵌套，不该报 nested：%v", out)
	}
	dirs, _ := out["top_dirs"].([]any)
	if len(dirs) != 3 {
		t.Fatalf("该把三个分类夹的名字带回去：%v", out["top_dirs"])
	}
	if out["files"] != float64(1) {
		t.Errorf("文件数不对：%v", out["files"])
	}

	// 反过来（平级换目录）不该报 outer。
	_, side, _ := call(t, ts, "GET", "/api/settings/dir-preview?path="+url.QueryEscape(filepath.Join(root, "素材2")), "", nagiHdr)
	if side["outer"] != false {
		t.Errorf("平级换目录不该报 outer：%v", side)
	}
}

// 出口没动就不许重探代理、不许忘掉 PO 救援结论 —— 每次保存都跑一遍等于替他
// 按了「忘掉救援结论」，而这两件事都很贵（11-03 体检 F-1）。
func TestProxyChangedOnlyOnEgressFields(t *testing.T) {
	cur := config.Defaults()
	cur.Proxy = "socks5://127.0.0.1:7897"
	cur.AutoProxy = true

	if proxyChanged(cur, cur) {
		t.Errorf("一模一样不该算变了")
	}
	next := cur
	next.Concurrent = 4
	next.DiskBudgetGB = 50
	next.SubLangs = "ja"
	if proxyChanged(cur, next) {
		t.Errorf("改并发/预算/字幕不算动出口")
	}
	// 空串也是"变了"：他把代理清空是要走直连的。
	blank := cur
	blank.Proxy = ""
	if !proxyChanged(cur, blank) {
		t.Errorf("清空代理必须算变了")
	}
	flip := cur
	flip.AutoProxy = false
	if !proxyChanged(cur, flip) {
		t.Errorf("自动代理开关必须算变了")
	}
}

// 他敲的另一种写法指的其实是同一个目录（`media` 与绝对形式）—— 这时候一次保存
// 不该搬任何东西，也**不该碰任何一条出处记录的 mtime**。11-03 18:22 实测过反面：
// 空转搬一遍之后 14 条记录全被重写，素材一根没动而 mtime 全刷（那套"按 mtime 判
// 没在用"的办法就此失真）。
func TestSettingsSameDirSpellingDoesNotTouchRecords(t *testing.T) {
	s, ts := contractServer(t)
	root := config.Root
	media := filepath.Join(root, "media")
	if err := os.MkdirAll(filepath.Join(media, "图"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(media, "图", "a.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(config.ProvenanceDir(), "r1.json")
	body, _ := json.Marshal(map[string]any{"output": `media\图\a.jpg`, "title": "一张图"})
	if err := os.WriteFile(rec, body, 0o644); err != nil {
		t.Fatal(err)
	}
	before := statMtime(t, rec)

	// 用绝对形式提交同一个目录，并要求"一起搬"。
	code, out, _ := call(t, ts, "POST", "/api/settings",
		`{"output_dir":`+strconv.Quote(media)+`,"move_files":true}`, nagiHdr)
	if code != http.StatusOK {
		t.Fatalf("保存失败：%d %v", code, out)
	}
	if out["moved_files"] != nil {
		t.Errorf("同一个目录不该报搬了文件：%v", out)
	}
	if out["rebased"] != nil {
		t.Errorf("没搬东西就不该改记录：%v", out)
	}
	if got := statMtime(t, rec); !got.Equal(before) {
		t.Errorf("出处记录的 mtime 被空转刷掉了：%v → %v", before, got)
	}
	if _, err := os.Stat(filepath.Join(media, "图", "a.jpg")); err != nil {
		t.Errorf("文件被动了：%v", err)
	}
	if s.Settings().OutputDir == "" {
		t.Errorf("设置保存空了")
	}
}

func statMtime(t *testing.T, p string) time.Time {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.ModTime()
}

// 旧目录已经被他自己删掉了（或这台机器刚拿到 data/ 却没拿到素材）：这时候 MoveTree
// 一个文件都搬不到，记录**不该**被改写到新目录下去 —— 改过去等于给一批根本不存在的
// 文件编一个新地址。不写就照实留着，对账按老地方找不到就报"已不在原位置"。
func TestSettingsMoveWithMissingOldDirDoesNotRebaseRecords(t *testing.T) {
	s, ts := contractServer(t)
	media := filepath.Join(config.Root, "media")
	// 服务一起来就会把产物目录建好（OutputDir 带 MkdirAll），所以这里演的是
	// "起来了之后他把那个目录删了"这一种真实走向。
	if err := os.RemoveAll(media); err != nil {
		t.Fatalf("清场没做成：%v", err)
	}
	if _, err := os.Stat(media); !os.IsNotExist(err) {
		t.Fatalf("前提没立住：旧目录 %s 还在", media)
	}
	rec := filepath.Join(config.ProvenanceDir(), "r1.json")
	body, _ := json.Marshal(map[string]any{"output": `media\图\早删了.jpg`, "title": "没了的图"})
	if err := os.WriteFile(rec, body, 0o644); err != nil {
		t.Fatal(err)
	}
	before := statMtime(t, rec)

	code, out, _ := call(t, ts, "POST", "/api/settings",
		`{"output_dir":"素材2","move_files":true}`, nagiHdr)
	if code != http.StatusOK {
		t.Fatalf("保存失败：%d %v", code, out)
	}
	if out["rebased"] != nil {
		t.Errorf("什么都没搬成，不该改记录：%v", out)
	}
	if got := statMtime(t, rec); !got.Equal(before) {
		t.Errorf("记录被空改了：%v → %v", before, got)
	}
	raw, _ := os.ReadFile(rec)
	var now map[string]any
	if json.Unmarshal(raw, &now) != nil {
		t.Fatalf("记录读不回来：%s", raw)
	}
	if now["output"] != `media\图\早删了.jpg` {
		t.Errorf("记录的 output 被改走了：%v", now["output"])
	}
	if s.Settings().OutputDir != "素材2" {
		t.Errorf("目录本身该存下来：%q", s.Settings().OutputDir)
	}
}

// 设置写盘失败时，绝不能先把文件搬走、把出处记录改到新目录 —— 否则
// settings.json 还停在旧目录，下次开机对账会把这几条记录当「成品没了」删掉。
// 变异体：把 config.Save(next) 挪回搬运之后（旧顺序），这支必须红。
func TestSettingsSaveFailureLeavesFilesAndRecordsAlone(t *testing.T) {
	s, ts := contractServer(t)
	root := config.Root
	oldDir := filepath.Join(root, "media")
	newDir := filepath.Join(root, "media2")
	if err := os.MkdirAll(filepath.Join(oldDir, "纯视频", "条目"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(oldDir, "纯视频", "条目", "a.mp4")
	if err := os.WriteFile(keep, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(config.ProvenanceDir(), "keep.json")
	recBody := []byte(`{"task_id":"keep","output":"media/纯视频/条目/a.mp4"}`)
	if err := os.WriteFile(rec, recBody, 0o644); err != nil {
		t.Fatal(err)
	}

	// 把 settings.json 变成一个目录：WriteFileAtomic 的 rename 必失败。
	// 这是最贴近真实故障（设置文件不可写）的构造，不用给生产代码注入桩。
	if err := os.MkdirAll(config.SettingsFile(), 0o755); err != nil {
		t.Fatal(err)
	}

	body := `{"output_dir":` + strconv.Quote(newDir) + `,"move_files":true}`
	code, out, _ := call(t, ts, "POST", "/api/settings", body, nagiHdr)
	if code != http.StatusInternalServerError {
		t.Fatalf("设置写盘失败应回 500，实际 %d %v", code, out)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("设置没存住，素材文件却被搬走了：%v", err)
	}
	got, err := os.ReadFile(rec)
	if err != nil || string(got) != string(recBody) {
		t.Errorf("设置没存住，出处记录却被改了：%s (%v)", got, err)
	}
	if _, err := os.Stat(filepath.Join(newDir, "纯视频", "条目", "a.mp4")); !os.IsNotExist(err) {
		t.Errorf("文件被搬到新目录了：%v", err)
	}
	if s.Settings().OutputDir == newDir {
		t.Errorf("内存里的设置不该停在没存住的新目录：%q", s.Settings().OutputDir)
	}
}
