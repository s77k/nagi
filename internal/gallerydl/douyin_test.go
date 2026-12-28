package gallerydl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
)

// 抖音图文帖的详情接口回包形状取自 2026-12-28 真机探测（media_type=2，
// images 两条，url_list 同时给 webp 与 jpeg 签名直链；video.play_addr 是背景
// 音乐 mp3 —— 这正是「只抓到音频」的根因）。
const fixtureDouyinNote = `{
 "status_code": 0,
 "aweme_detail": {
  "aweme_id": "7721336434518725499",
  "desc": "礼貌申请。#阿尔托莉雅 #fgo",
  "media_type": 2,
  "author": {"nickname": "西尾夕香"},
  "images": [
   {"width": 1080, "height": 1440, "url_list": [
     "https://p3-pc-sign.douyinpic.com/a.webp?x-signature=1",
     "https://p9-pc-sign.douyinpic.com/a.jpeg?x-signature=2"
   ]},
   {"width": 1080, "height": 1440, "url_list": [
     "https://p9-pc-sign.douyinpic.com/b.webp?x-signature=3",
     "https://p3-pc-sign.douyinpic.com/b.jpeg?x-signature=4"
   ]}
  ],
  "video": {"play_addr": {"url_list": ["https://lf26-music-east.douyinstatic.com/bgm.mp3"]}}
 }
}`

const fixtureDouyinVideo = `{
 "status_code": 0,
 "aweme_detail": {"aweme_id": "7696107398611717403", "media_type": 0,
  "video": {"play_addr": {"url_list": ["https://lf26-music-east.douyinstatic.com/bgm.mp3"]}}}
}`

func TestDouyinPostGates(t *testing.T) {
	yes := []string{
		"https://www.douyin.com/note/7721336434518725499",
		"https://www.douyin.com/note/7721336434518725499/",
		"https://www.douyin.com/note/7721336434518725499?previous_page=web_code_link",
		"https://douyin.com/video/7696107398611717403",
	}
	for _, u := range yes {
		if !DouyinPost(u) {
			t.Errorf("帖子级地址应放行：%s", u)
		}
	}
	if !DouyinNote("https://www.douyin.com/note/7721336434518725499") {
		t.Error("/note/ 应识别为抖音图文帖")
	}
	if DouyinNote("https://www.douyin.com/video/7696107398611717403") {
		t.Error("/video/ 不是图文专属地址，不能跳过视频探测")
	}
	no := []string{
		"https://www.douyin.com/",
		"https://www.douyin.com/user/self",
		"https://live.douyin.com/209090914428",
		"https://www.douyin.com/note/abc",
		"https://www.douyin.com.evil.example/note/7721336434518725499",
	}
	for _, u := range no {
		if DouyinPost(u) {
			t.Errorf("非帖子级或仿冒地址应拒绝：%s", u)
		}
	}
}

// Argus 网关按精确小写匹配 x-tt-argus 头；Header.Set 会把它规范成 X-Tt-Argus。
func TestDouyinRequestKeepsLowercaseHeaders(t *testing.T) {
	req, err := douyinRequest(context.Background(), "7721336434518725499", "ttwid=1", "uifid-val")
	if err != nil {
		t.Fatal(err)
	}
	if req.Header["x-tt-argus"] == nil {
		t.Fatal("x-tt-argus 头必须是原始小写键")
	}
	if req.Header["uifid"] == nil {
		t.Fatal("uifid 头必须是原始小写键")
	}
	if req.Header["X-Tt-Argus"] != nil {
		t.Fatal("不能出现被规范化的 X-Tt-Argus 头")
	}
	if !strings.Contains(req.URL.RawQuery, "aweme_id=7721336434518725499") {
		t.Fatalf("查询串缺 aweme_id：%s", req.URL.RawQuery)
	}
}

func stubDouyinDetail(t *testing.T, body string, status int) (*httptest.Server, *string) {
	t.Helper()
	oldAPI, oldClient := douyinDetailAPI, douyinClientFor
	t.Cleanup(func() { douyinDetailAPI, douyinClientFor = oldAPI, oldClient })

	var gotHeaders string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Get("uifid") + "|" + r.Header.Get("X-Tt-Argus") + "|" + r.Header.Get("Cookie")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	douyinDetailAPI = srv.URL + "/aweme/v1/web/aweme/detail/"
	douyinClientFor = func(string, time.Duration) (*http.Client, error) { return srv.Client(), nil }
	return srv, &gotHeaders
}

func TestScanDouyinNote(t *testing.T) {
	oldRoot := config.Root
	root := t.TempDir()
	config.SetRoot(root)
	t.Cleanup(func() { config.SetRoot(oldRoot) })
	if err := os.MkdirAll(filepath.Join(root, "data", "cookies"), 0o755); err != nil {
		t.Fatal(err)
	}
	cookieLine := ".douyin.com\tTRUE\t/\tTRUE\t0\tUIFID\tfake-uifid\n"
	if err := os.WriteFile(filepath.Join(root, "data", "cookies", "douyin.txt"), []byte(cookieLine), 0o644); err != nil {
		t.Fatal(err)
	}

	_, gotHeaders := stubDouyinDetail(t, fixtureDouyinNote, http.StatusOK)
	sc, err := ScanContext(context.Background(), "https://www.douyin.com/note/7721336434518725499", config.Settings{})
	if err != nil {
		t.Fatalf("图文扫描失败：%v", err)
	}
	if !strings.HasPrefix(*gotHeaders, "fake-uifid|1|") {
		t.Fatalf("请求头缺 uifid 或 x-tt-argus：%q", *gotHeaders)
	}
	if !strings.Contains(*gotHeaders, "UIFID=fake-uifid") {
		t.Fatalf("请求头缺 Cookie：%q", *gotHeaders)
	}
	if len(sc.Items) != 2 || !sc.PureImages {
		t.Fatalf("应抽出 2 张纯图，实际 %d 张 PureImages=%t", len(sc.Items), sc.PureImages)
	}
	for i, it := range sc.Items {
		if !strings.Contains(it.URL, ".jpeg") {
			t.Errorf("第 %d 张应优先挑 jpeg 直链，实际 %s", i+1, it.URL)
		}
		if it.Width != 1080 || it.Height != 1440 {
			t.Errorf("第 %d 张宽高不对：%d×%d", i+1, it.Width, it.Height)
		}
	}
	if sc.Title != "西尾夕香 · 7721336434518725499" {
		t.Fatalf("标题不对：%q", sc.Title)
	}
}

// 抖音图文帖不应要求 bin/gallery-dl.exe 存在。
func TestScanDouyinDoesNotNeedGalleryDLExe(t *testing.T) {
	oldRoot := config.Root
	config.SetRoot(t.TempDir())
	t.Cleanup(func() { config.SetRoot(oldRoot) })
	stubDouyinDetail(t, fixtureDouyinNote, http.StatusOK)
	sc, err := ScanContext(context.Background(), "https://www.douyin.com/note/7721336434518725499", config.Settings{})
	if err != nil || len(sc.Items) != 2 {
		t.Fatalf("缺 gallery-dl.exe 时抖音图文仍应成功：items=%d err=%v", len(sc.Items), err)
	}
}

// 纯视频帖没有 images，应回零 Items（上层说「可能是视频帖」）而不是报错。
func TestScanDouyinVideoReturnsNoImages(t *testing.T) {
	oldRoot := config.Root
	config.SetRoot(t.TempDir())
	t.Cleanup(func() { config.SetRoot(oldRoot) })
	stubDouyinDetail(t, fixtureDouyinVideo, http.StatusOK)
	sc, err := ScanContext(context.Background(), "https://www.douyin.com/video/7696107398611717403", config.Settings{})
	if err != nil || len(sc.Items) != 0 || sc.PureImages {
		t.Fatalf("纯视频帖应回空清单：items=%d pure=%t err=%v", len(sc.Items), sc.PureImages, err)
	}
}

func TestScanDouyin403Advice(t *testing.T) {
	oldRoot := config.Root
	config.SetRoot(t.TempDir())
	t.Cleanup(func() { config.SetRoot(oldRoot) })
	stubDouyinDetail(t, "", http.StatusForbidden)
	_, err := ScanContext(context.Background(), "https://www.douyin.com/note/7721336434518725499", config.Settings{})
	if err == nil || !strings.Contains(err.Error(), "UIFID") {
		t.Fatalf("403 应给出补 UIFID 的提示，实际 %v", err)
	}
}
