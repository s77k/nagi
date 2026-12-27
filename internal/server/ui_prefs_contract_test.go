package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"nagi/internal/config"
)

// readUIPrefsFile 读出磁盘现值；顺带钉住「文件始终是合法 JSON 对象」——
// 超限 / 坏请求绝不能把 ui-prefs.json 写成截断的半截内容。
func readUIPrefsFile(t *testing.T) ([]byte, map[string]any) {
	t.Helper()
	p := filepath.Join(config.DataDir(), "ui-prefs.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读不到 ui-prefs.json：%v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		t.Fatalf("ui-prefs.json 不是合法对象：%v（内容 %q）", err, raw)
	}
	return raw, m
}

// 未知键不落盘，合法键仍可读写；GET 侧继续「文件是权威、原样回」。
func TestUIPrefsWhitelistKeepsOnlyKnownKeys(t *testing.T) {
	_, ts := contractServer(t)
	code, out, _ := call(t, ts, "POST", "/api/ui-prefs",
		`{"prefs":{"theme":"dark","rail":true,"evil":"x","close_action":"quit","injected":123}}`, nagiHdr)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("合法保存应回 200 ok:true，实际 %d %v", code, out)
	}
	_, onDisk := readUIPrefsFile(t)
	if len(onDisk) != 2 {
		t.Errorf("白名单后应只剩 theme / rail 两键，实际 %v", onDisk)
	}
	if onDisk["theme"] != "dark" || onDisk["rail"] != true {
		t.Errorf("合法键值被改坏：%v", onDisk)
	}
	for _, k := range []string{"evil", "close_action", "injected"} {
		if _, ok := onDisk[k]; ok {
			t.Errorf("未知键 %q 落盘了", k)
		}
	}
	code, got, _ := call(t, ts, "GET", "/api/ui-prefs", "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET 应回 200，实际 %d", code)
	}
	prefs, _ := got["prefs"].(map[string]any)
	if prefs["theme"] != "dark" || prefs["rail"] != true || len(prefs) != 2 {
		t.Errorf("GET 没原样回盘上那份：%v", prefs)
	}
}

// 值类型 / 取值不符一律静默丢弃，不回错 —— 历史脏键不该让保存失败。
func TestUIPrefsBadValuesDroppedWithoutError(t *testing.T) {
	_, ts := contractServer(t)
	code, out, _ := call(t, ts, "POST", "/api/ui-prefs",
		`{"prefs":{"theme":"blue","rail":"yes"}}`, nagiHdr)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("脏值应被静默丢弃且不回错，实际 %d %v", code, out)
	}
	_, onDisk := readUIPrefsFile(t)
	if len(onDisk) != 0 {
		t.Errorf("theme=blue / rail=yes 都不该落盘，实际 %v", onDisk)
	}
}

// 坏 JSON 回 400，且不碰已有文件（旧实现会原子覆盖成 {} 并回 ok:true）。
func TestUIPrefsBadJSONRejectedWithoutTouchingFile(t *testing.T) {
	_, ts := contractServer(t)
	if code, _, _ := call(t, ts, "POST", "/api/ui-prefs",
		`{"prefs":{"theme":"light","rail":false}}`, nagiHdr); code != http.StatusOK {
		t.Fatalf("预置合法偏好失败：%d", code)
	}
	before, _ := readUIPrefsFile(t)
	code, _, _ := call(t, ts, "POST", "/api/ui-prefs", `{"prefs":`, nagiHdr)
	if code != http.StatusBadRequest {
		t.Errorf("坏 JSON 应回 400，实际 %d", code)
	}
	after, _ := readUIPrefsFile(t)
	if !bytes.Equal(before, after) {
		t.Errorf("坏 JSON 把文件改了：前 %q 后 %q", before, after)
	}
}

// 超过 4 KB 回 413 且绝不写盘：旧实现 LimitReader 截断后 Decode 错误被丢掉，
// 部分解析出的 prefs 会把整份偏好覆盖掉，主题一声不响回默认。
func TestUIPrefsOverBodyLimitLeavesFileIntact(t *testing.T) {
	_, ts := contractServer(t)
	if code, _, _ := call(t, ts, "POST", "/api/ui-prefs",
		`{"prefs":{"theme":"light","rail":false}}`, nagiHdr); code != http.StatusOK {
		t.Fatalf("预置合法偏好失败：%d", code)
	}
	before, _ := readUIPrefsFile(t)
	big := `{"prefs":{"theme":"dark","pad":"` + strings.Repeat("x", 1<<12) + `"}}`
	code, _, _ := call(t, ts, "POST", "/api/ui-prefs", big, nagiHdr)
	if code != http.StatusRequestEntityTooLarge {
		t.Errorf("超过 4 KB 应回 413，实际 %d", code)
	}
	after, _ := readUIPrefsFile(t)
	if !bytes.Equal(before, after) {
		t.Errorf("超限请求把文件改了：前 %q 后 %q", before, after)
	}
}

// 键数上限同样只拒绝、不写盘。
func TestUIPrefsOverKeyLimitLeavesFileIntact(t *testing.T) {
	_, ts := contractServer(t)
	if code, _, _ := call(t, ts, "POST", "/api/ui-prefs",
		`{"prefs":{"theme":"light","rail":false}}`, nagiHdr); code != http.StatusOK {
		t.Fatalf("预置合法偏好失败：%d", code)
	}
	before, _ := readUIPrefsFile(t)
	parts := make([]string, 0, uiPrefsMaxKeys+1)
	for i := 0; i <= uiPrefsMaxKeys; i++ {
		parts = append(parts, `"k`+strconv.Itoa(i)+`":1`)
	}
	body := `{"prefs":{` + strings.Join(parts, ",") + `}}`
	code, _, _ := call(t, ts, "POST", "/api/ui-prefs", body, nagiHdr)
	if code != http.StatusRequestEntityTooLarge {
		t.Errorf("键数超限应回 413，实际 %d", code)
	}
	after, _ := readUIPrefsFile(t)
	if !bytes.Equal(before, after) {
		t.Errorf("键数超限把文件改了：前 %q 后 %q", before, after)
	}
}

// 空 body 保持旧语义：写空 map，不回 400。
func TestUIPrefsEmptyBodyWritesEmptyMap(t *testing.T) {
	_, ts := contractServer(t)
	if code, _, _ := call(t, ts, "POST", "/api/ui-prefs",
		`{"prefs":{"theme":"dark"}}`, nagiHdr); code != http.StatusOK {
		t.Fatalf("预置合法偏好失败：%d", code)
	}
	code, out, _ := call(t, ts, "POST", "/api/ui-prefs", "", nagiHdr)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("空 body 应仍回 200 ok:true，实际 %d %v", code, out)
	}
	_, onDisk := readUIPrefsFile(t)
	if len(onDisk) != 0 {
		t.Errorf("空 body 应写空 map，实际 %v", onDisk)
	}
}

// 源码文本契约：白名单键集合必须与前端 setPref() 实际写的键完全一致。
// 前端加了一个偏好键却没同步后端，表现就是「改了下次开就没了」。
func TestUIPrefsWhitelistMatchesFrontendSetPrefKeys(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "web", "app.js"))
	if err != nil {
		t.Fatalf("读不到 web/app.js：%v", err)
	}
	re := regexp.MustCompile(`setPref\("([^"]+)"`)
	front := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(b), -1) {
		front[m[1]] = true
	}
	if len(front) == 0 {
		t.Fatal("app.js 里没解析出任何 setPref(\"...\") 调用，正则可能失配")
	}
	for k := range front {
		if _, ok := uiPrefKeys[k]; !ok {
			t.Errorf("前端会写偏好键 %q，后端白名单没有它，值会被静默丢弃", k)
		}
	}
	for k := range uiPrefKeys {
		if !front[k] {
			t.Errorf("后端白名单里的 %q 前端已经不写了，是死键", k)
		}
	}
}
