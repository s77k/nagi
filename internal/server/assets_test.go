package server

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"nagi/internal/config"
)

// 前端资源版本号：内容指纹，不是手写的日期串。
func TestAssetVersionIsContentFingerprint(t *testing.T) {
	root := t.TempDir()
	old := config.Root
	config.SetRoot(root)
	t.Cleanup(func() { config.SetRoot(old) })

	a := New(config.Defaults(), mapFS("const X = 1;"))
	v1 := a.AssetVersion()
	if len(v1) != 8 || strings.ContainsAny(v1, "ghijklmnopqrstuvwxyzGHIJKLMNOPQRSTUVWXYZ") {
		t.Errorf("版本号该是 8 位小写十六进制，got %q", v1)
	}
	if got := a.AssetVersion(); got != v1 {
		t.Errorf("同一份资源两次算出 %q 与 %q", got, v1)
	}
	// 前端内容动一个字，版本就必须变 —— 这正是"忘了 bump 版本号"不会再咬人的原因。
	b := New(config.Defaults(), mapFS("const X = 2;"))
	if b.AssetVersion() == v1 {
		t.Error("换了 app.js 内容，版本号却没变")
	}
}

func TestIndexServesNoMarker(t *testing.T) {
	root := t.TempDir()
	old := config.Root
	config.SetRoot(root)
	t.Cleanup(func() { config.SetRoot(old) })

	s := New(config.Defaults(), mapFS("const X = 1;"))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	s.handleIndex(rec, req)

	body := rec.Body.String()
	if strings.Contains(body, assetVersionMarker) {
		t.Error("index.html 里的占位符没被替换，浏览器会拿它当版本号")
	}
	if !strings.Contains(body, "?v="+s.AssetVersion()) {
		t.Errorf("注入的版本号与 AssetVersion() 不一致：%q", body)
	}
	// 三处都要换掉，漏一处就是当年那颗坑。
	if n := strings.Count(body, "v="+s.AssetVersion()); n != 3 {
		t.Errorf("三处 ?v= 只换到 %d 处", n)
	}
}

func mapFS(appJS string) fstest.MapFS {
	page := `<link rel="icon" href="/static/favicon.ico?v=` + assetVersionMarker + `">
<link rel="stylesheet" href="/static/style.css?v=` + assetVersionMarker + `">
<script src="/static/app.js?v=` + assetVersionMarker + `"></script>`
	return fstest.MapFS{
		"index.html":  &fstest.MapFile{Data: []byte(page)},
		"app.js":      &fstest.MapFile{Data: []byte(appJS)},
		"style.css":   &fstest.MapFile{Data: []byte("body{}")},
		"favicon.ico": &fstest.MapFile{Data: []byte("ico")},
	}
}
