package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/engine"
	"nagi/internal/gallerydl"
	"nagi/internal/model"
)

func TestIsShortLink(t *testing.T) {
	yes := []string{
		"https://t.co/abc123",
		"https://b23.tv/AbCdEf1",
		"https://v.douyin.com/abc123/",
		"https://vm.tiktok.com/ZMabc/",
		"https://vt.tiktok.com/ZSabc/",
		"https://www.tiktok.com/t/ZTabc/",
	}
	no := []string{
		"https://www.instagram.com/share/D-cmfxvVf", // gallery-dl 自己能跟随，不需要 HTTP 跳转
		"https://x.com/u/status/123",
		"https://www.bilibili.com/video/BV1fXsn69EFe/",
		"https://youtu.be/jNQXAC9IVRw",
		"https://nico.ms/sm9", // 离线归一处理
		"ftp://t.co/abc",
		"",
	}
	for _, u := range yes {
		if !isShortLink(u) {
			t.Errorf("该判为短链：%s", u)
		}
	}
	for _, u := range no {
		if isShortLink(u) {
			t.Errorf("不该判为短链：%s", u)
		}
	}
}

func TestResolveShortLink(t *testing.T) {
	old := followShortLink
	t.Cleanup(func() { followShortLink = old })
	var calls []string
	followShortLink = func(_ context.Context, raw string, _ config.Settings) (string, error) {
		calls = append(calls, raw)
		if strings.Contains(raw, "b23.tv") {
			return "https://www.bilibili.com/video/BV1fXsn69EFe/", nil
		}
		return "", errors.New("boom")
	}
	if got := resolveShortLink(context.Background(), "https://b23.tv/AbCd", config.Settings{}); got != "https://www.bilibili.com/video/BV1fXsn69EFe/" {
		t.Errorf("短链没展开：%q", got)
	}
	if got := resolveShortLink(context.Background(), "https://x.com/u/status/1", config.Settings{}); got != "https://x.com/u/status/1" {
		t.Errorf("非短链不该被改：%q", got)
	}
	if len(calls) != 1 {
		t.Errorf("非短链不该发请求：%v", calls)
	}
	// 展开失败原样返回，让后面的识别链照常去跑。
	if got := resolveShortLink(context.Background(), "https://t.co/abc", config.Settings{}); got != "https://t.co/abc" {
		t.Errorf("展开失败该回原链接：%q", got)
	}
}

// 解析入口：B 站短链展开成 t.bilibili.com 图文动态后，走 KnownImageOnly 短路，
// 并把规范 opus 地址交回前端（图片扫描与出处都用它）。
func TestParseExpandsShortLink(t *testing.T) {
	oldFollow, oldProbe, oldScan := followShortLink, probeLink, scanPost
	t.Cleanup(func() { followShortLink, probeLink, scanPost = oldFollow, oldProbe, oldScan })
	followShortLink = func(context.Context, string, config.Settings) (string, error) {
		return "https://t.bilibili.com/1224559768153096199", nil
	}
	probeLink = func(context.Context, string, config.Settings, time.Duration) (*model.Preview, map[string]any, *model.ProbeError) {
		t.Error("B站图文动态不该走到视频探测")
		return &model.Preview{}, nil, nil
	}
	scanPost = func(context.Context, string, config.Settings) (gallerydl.Result, error) {
		t.Error("图文动态不在预扫名单里，不该在这里扫描")
		return gallerydl.Result{}, nil
	}
	body, _ := json.Marshal(parseIn{URL: "https://b23.tv/AbCdEf1", AcceptImages: true})
	w := httptest.NewRecorder()
	new(Server).handleParse(w, httptest.NewRequest("POST", "/api/parse", strings.NewReader(string(body))))
	var d struct {
		Code     string
		Resolved string `json:"resolved_url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(w.Body)
	}
	if d.Code != "no_video" || d.Resolved != "https://www.bilibili.com/opus/1224559768153096199" {
		t.Fatalf("短链该展开成图文动态并带回规范地址：%s", w.Body)
	}
}

// 图片扫描入口：X 短链展开成推文后去掉 /photo/1 序号，gallery-dl 拿到的与
// 选图器记录的来源都是规范推文地址。
func TestImageScanExpandsShortLink(t *testing.T) {
	oldFollow, oldScan := followShortLink, scanImagePost
	t.Cleanup(func() { followShortLink, scanImagePost = oldFollow, oldScan })
	dir := t.TempDir()
	oldRoot := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(oldRoot) })
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "gallery-dl.exe"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	followShortLink = func(context.Context, string, config.Settings) (string, error) {
		return "https://x.com/aoki__hina/status/2049313465358266402/photo/1", nil
	}
	var scanned string
	scanImagePost = func(_ context.Context, u string, _ config.Settings) (gallerydl.Result, error) {
		scanned = u
		return gallerydl.Result{Items: []gallerydl.Item{{URL: "https://pbs.twimg.com/media/a?format=jpg&name=orig"}}}, nil
	}
	body, _ := json.Marshal(imageScanIn{URL: "https://t.co/AbCdEf"})
	w := httptest.NewRecorder()
	new(Server).handleImageScan(w, httptest.NewRequest("POST", "/api/images/scan", strings.NewReader(string(body))))
	var d struct {
		OK    bool
		URL   string
		SID   string
		Items []map[string]any
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(w.Body)
	}
	const want = "https://x.com/aoki__hina/status/2049313465358266402"
	if !d.OK || scanned != want || d.URL != want || len(d.Items) != 1 {
		t.Fatalf("短链该展开成规范推文地址：scanned=%q body=%s", scanned, w.Body)
	}
}

// 批量入队同样先展开短链（并发展开，结果按原顺序入队）。
func TestBatchExpandsShortLinks(t *testing.T) {
	s, _ := contractServer(t)
	oldFollow := followShortLink
	t.Cleanup(func() { followShortLink = oldFollow })
	followShortLink = func(_ context.Context, raw string, _ config.Settings) (string, error) {
		if strings.Contains(raw, "b23.tv") {
			return "https://www.bilibili.com/video/BV1fXsn69EFe/", nil
		}
		return raw, nil
	}
	body, _ := json.Marshal(batchIn{Text: "https://b23.tv/AbCd\nhttps://www.youtube.com/watch?v=jNQXAC9IVRw\nnot-a-url"})
	w := httptest.NewRecorder()
	s.handleAddBatch(w, httptest.NewRequest("POST", "/api/tasks/batch", strings.NewReader(string(body))))
	var d struct {
		OK       bool
		Tasks    []engine.Task
		Rejected []string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(w.Body)
	}
	if !d.OK || len(d.Tasks) != 2 || len(d.Rejected) != 1 {
		t.Fatalf("body=%s", w.Body)
	}
	if d.Tasks[0].URL != "https://www.bilibili.com/video/BV1fXsn69EFe/" {
		t.Errorf("短链任务该用展开后的地址：%q", d.Tasks[0].URL)
	}
}

// 短链成功结果在 TTL 内复用；过期项不再命中，并在下一次写入时被清掉。
func TestShortLinkCacheKeepsSuccessAndExpires(t *testing.T) {
	shortLinkMu.Lock()
	old := shortLinkCache
	shortLinkCache = map[string]shortResolution{}
	shortLinkMu.Unlock()
	t.Cleanup(func() {
		shortLinkMu.Lock()
		shortLinkCache = old
		shortLinkMu.Unlock()
	})

	rememberShortTarget("https://t.co/abc", "https://x.com/u/status/1")
	if got, ok := cachedShortTarget("https://t.co/abc"); !ok || got != "https://x.com/u/status/1" {
		t.Fatalf("刚写入的短链目标应命中：%q %v", got, ok)
	}
	shortLinkMu.Lock()
	shortLinkCache["https://t.co/old"] = shortResolution{
		to: "https://x.com/u/status/2",
		at: time.Now().Add(-2 * shortLinkTTL),
	}
	shortLinkMu.Unlock()
	if _, ok := cachedShortTarget("https://t.co/old"); ok {
		t.Fatal("过期项不该命中")
	}
	rememberShortTarget("https://t.co/new", "https://x.com/u/status/3")
	shortLinkMu.Lock()
	_, leftover := shortLinkCache["https://t.co/old"]
	shortLinkMu.Unlock()
	if leftover {
		t.Fatal("写入时应顺手清掉过期项")
	}
}

// 缺 gallery-dl 时图文扫描应在联网展开短链之前就报 503。
func TestImageScanFailsFastWithoutGalleryDl(t *testing.T) {
	dir := t.TempDir()
	oldRoot := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(oldRoot) })
	oldFollow := followShortLink
	t.Cleanup(func() { followShortLink = oldFollow })
	called := false
	followShortLink = func(context.Context, string, config.Settings) (string, error) {
		called = true
		return "https://x.com/a/status/1", nil
	}
	body, _ := json.Marshal(imageScanIn{URL: "https://t.co/abc"})
	w := httptest.NewRecorder()
	new(Server).handleImageScan(w, httptest.NewRequest("POST", "/api/images/scan", strings.NewReader(string(body))))
	if w.Code != 503 || called {
		t.Fatalf("缺 gallery-dl 应直接 503 且不联网展开短链：code=%d called=%v body=%s", w.Code, called, w.Body)
	}
}
