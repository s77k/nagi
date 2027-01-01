package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/gallerydl"
	"nagi/internal/model"
)

func TestInstagramPickerRouting(t *testing.T) {
	oldScan, oldProbe := scanPost, probeLink
	t.Cleanup(func() { scanPost, probeLink = oldScan, oldProbe })
	const post = `https://www.instagram.com/p/ABC/`
	for _, tc := range []struct {
		name, path, failure string
		accept, pure        bool
		want                string
	}{
		{"pure", post, "", true, true, "scan"},
		{"mixed", post, "", true, false, "scan probe"},
		{"reuse", post, "no_video", true, false, "scan probe"},
		{"login", post, "need_login", true, false, "scan probe"},
		{"timeout", post, "", true, false, "scan probe"},
		{"timeout_reuse", post, "no_video", true, false, "scan probe"},
		{"extension", post, "", false, true, "probe"},
		{"reel", "https://instagram.com/reel/ABC/", "", true, true, "probe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			scanPost = func(ctx context.Context, u string, _ config.Settings) (gallerydl.Result, error) {
				calls = append(calls, "scan")
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing scan deadline")
				}
				if tc.name == "timeout" || tc.name == "timeout_reuse" {
					items := []gallerydl.Item{}
					if tc.name == "timeout_reuse" {
						items = append(items, gallerydl.Item{URL: "https://img.example/a.jpg"})
					}
					return gallerydl.Result{Items: items}, context.DeadlineExceeded
				}
				return gallerydl.Result{PureImages: tc.pure, Items: []gallerydl.Item{{URL: "https://img.example/a.jpg"}}}, nil
			}
			probeLink = func(context.Context, string, config.Settings, time.Duration) (*model.Preview, map[string]any, *model.ProbeError) {
				calls = append(calls, "probe")
				if tc.failure != "" {
					return nil, nil, &model.ProbeError{Code: tc.failure}
				}
				return &model.Preview{}, nil, nil
			}
			body, _ := json.Marshal(parseIn{URL: tc.path, AcceptImages: tc.accept})
			w := httptest.NewRecorder()
			new(Server).handleParse(w, httptest.NewRequest("POST", "/api/parse", strings.NewReader(string(body))))
			var d struct {
				OK        bool
				SID, Code string
				Items     []map[string]any
				Preview   *struct{ Presets map[string]string }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || strings.Join(calls, " ") != tc.want {
				t.Fatalf("decode=%v calls=%v response=%s", err, calls, w.Body)
			}
			switch tc.name {
			case "pure", "reuse", "timeout_reuse":
				if !d.OK || len(d.Items) != 1 || loadScanSource(d.SID) != post {
					t.Fatal(w.Body)
				}
			case "login":
				if d.OK || d.Code != tc.failure || d.SID != "" {
					t.Fatal(w.Body)
				}
			default:
				if !d.OK || d.Preview == nil || d.SID != "" {
					t.Fatal(w.Body)
				}
			}
		})
	}
}

// Instagram /share/<码> 短链：官方分享页能被 gallery-dl 直接抽出帖子（预扫快
// 路径），混合帖探测带回的规范 /p/ 地址则用来补扫与来源；扩展（不接收图片）
// 拿回 resolved_url 供后面的图片扫描使用。
func TestInstagramShareLinkUsesResolvedPost(t *testing.T) {
	oldScan, oldProbe := scanPost, probeLink
	t.Cleanup(func() { scanPost, probeLink = oldScan, oldProbe })
	const share = "https://www.instagram.com/share/D-cmfxvVf"
	const shareCanon = "https://www.instagram.com/share/D-cmfxvVf/"
	const postRaw = "https://www.instagram.com/p/C1v2Djfv4Ck/?utm_source=ig_web_copy_link"
	const post = "https://www.instagram.com/p/C1v2Djfv4Ck/"
	for _, tc := range []struct {
		name   string
		accept bool
		pure   bool
		calls  string
	}{
		{"share_pure", true, true, "scan"},
		{"share_mixed", true, false, "scan probe"},
		{"extension", false, false, "probe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			scanPost = func(_ context.Context, _ string, _ config.Settings) (gallerydl.Result, error) {
				calls = append(calls, "scan")
				return gallerydl.Result{PureImages: tc.pure, Items: []gallerydl.Item{{URL: "https://img.example/a.jpg"}}}, nil
			}
			probeLink = func(context.Context, string, config.Settings, time.Duration) (*model.Preview, map[string]any, *model.ProbeError) {
				calls = append(calls, "probe")
				return nil, nil, &model.ProbeError{Code: "no_video", ResolvedURL: postRaw}
			}
			body, _ := json.Marshal(parseIn{URL: share, AcceptImages: tc.accept})
			w := httptest.NewRecorder()
			new(Server).handleParse(w, httptest.NewRequest("POST", "/api/parse", strings.NewReader(string(body))))
			var d struct {
				OK       bool
				Code     string
				SID      string
				URL      string
				Resolved string `json:"resolved_url"`
				Items    []map[string]any
			}
			if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
				t.Fatal(w.Body)
			}
			if strings.Join(calls, " ") != tc.calls {
				t.Fatalf("calls=%v，要 %q；body=%s", calls, tc.calls, w.Body)
			}
			if tc.accept {
				if !d.OK || len(d.Items) != 1 {
					t.Fatalf("body=%s", w.Body)
				}
				want := shareCanon
				if !tc.pure {
					want = post
				}
				if d.URL != want || loadScanSource(d.SID) != want {
					t.Errorf("选择器来源该是 %q：url=%q src=%q", want, d.URL, loadScanSource(d.SID))
				}
			} else {
				if d.OK || d.Code != "no_video" || d.Resolved != post {
					t.Fatalf("扩展该拿回规范地址：%s", w.Body)
				}
			}
		})
	}
}

func TestPickerOriginalURL(t *testing.T) {
	const orig = "https://pbs.twimg.com/media/a?format=jpg&name=orig"
	w := httptest.NewRecorder()
	writeImagePicker(w, "https://x.com/account/status/123", gallerydl.Result{Items: []gallerydl.Item{{URL: orig}}}, 0)
	var d struct {
		Items []struct{ Thumb, Full string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || len(d.Items) != 1 {
		t.Fatal(w.Body)
	}
	for link, want := range map[string]string{d.Items[0].Thumb: gallerydl.ThumbURL(orig), d.Items[0].Full: orig} {
		u, err := url.Parse(link)
		if err != nil || u.Path != "/api/images/thumb" || u.Query().Get("u") != want {
			t.Fatalf("%q want %q", link, want)
		}
	}
	if d.Items[0].Full == d.Items[0].Thumb {
		t.Fatal("原图不能降为缩略图")
	}
}

// 预览通道的能力校验：sid 只是 16 位十六进制串，猜得到；真正把关的是"会话存在
// 且 u 在这次扫描的清单里"。少了这道闸，任何页面都能用 <img src=…> 让本机替它
// 去取任意图片（SSRF 闸只挡本机与内网），还能往 data/imgscan 里灌盘。
func TestImageThumbNeedsRealSessionAndListedURL(t *testing.T) {
	_, ts := contractServer(t)
	const sid = "0123456789abcdef"
	const listed = "https://pbs.twimg.com/media/a?format=jpg&name=orig"
	if err := persistScanItems(sid, []string{listed, gallerydl.ThumbURL(listed)}); err != nil {
		t.Fatal(err)
	}
	get := func(sid, u string) int {
		t.Helper()
		req, err := http.NewRequest("GET", ts.URL+"/api/images/thumb?sid="+sid+"&u="+url.QueryEscape(u), nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if code := get("ffffffffffffffff", listed); code != http.StatusNotFound {
		t.Errorf("会话不存在该回 404，实际 %d", code)
	}
	if code := get(sid, "https://evil.example/x.jpg"); code != http.StatusForbidden {
		t.Errorf("清单外的地址该回 403，实际 %d", code)
	}
	if code := get(sid, "ftp://example.org/x.jpg"); code != http.StatusBadRequest {
		t.Errorf("非 http 地址该回 400，实际 %d", code)
	}
}

// 下载口和预览口必须共用同一份能力白名单；否则 /api/images/thumb 的闸形同虚设，
// 任何扩展都能借 /api/images/download 让本机抓任意 URL 并顺手清掉别的会话缓存。
func TestImageDownloadNeedsSessionWhitelist(t *testing.T) {
	s, _ := contractServer(t)
	const sid = "0123456789abcdef"
	const other = "abcdef0123456789"
	const listed = "https://pbs.twimg.com/media/a?format=jpg&name=orig"
	const foreign = "https://evil.example/x.jpg"
	if err := persistScanItems(sid, []string{listed}); err != nil {
		t.Fatal(err)
	}
	if err := persistScanItems(other, []string{foreign}); err != nil {
		t.Fatal(err)
	}
	post := func(sid, item string) int {
		t.Helper()
		body, _ := json.Marshal(imageDownloadIn{
			SID: sid, URL: "https://x.com/a/status/1", Title: "相册", Items: []string{item},
		})
		w := httptest.NewRecorder()
		s.handleImageDownload(w, httptest.NewRequest("POST", "/api/images/download", strings.NewReader(string(body))))
		return w.Code
	}
	if code := post("ffffffffffffffff", listed); code != http.StatusNotFound {
		t.Errorf("不存在的会话该回 404，实际 %d", code)
	}
	if code := post(sid, foreign); code != http.StatusForbidden {
		t.Errorf("清单外的地址该回 403，实际 %d", code)
	}
	if _, ok := loadScanItems(other); !ok {
		t.Fatal("被拒绝的请求不能清掉别的会话缓存")
	}
}

// 来源凭据：文件夹名只取标题，同名不同来源的两个帖子会落进同一个夹子；直接覆盖
// 就把先来那组的出处抹掉了。
func TestSourceCredentialAppendsWithoutOverwriting(t *testing.T) {
	dir := t.TempDir()
	for _, src := range []string{"https://a.example/p/1", "https://b.example/p/2", "https://a.example/p/1"} {
		if err := writeSourceCredential(dir, src); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "_src.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://a.example/p/1\nhttps://b.example/p/2\n"
	if string(raw) != want {
		t.Errorf("来源凭据该一行一个、重复的不写第二遍\n 想 %q\n 得 %q", want, string(raw))
	}
}

func TestSaveImagesPanicIsFailure(t *testing.T) {
	saved, failed, _, failures := saveImages([]string{"https://example.org/a.jpg"}, t.TempDir(), 0,
		func(string, string) error { panic("fetch") }, nil, nil)
	if saved != 0 || failed != 1 || len(failures) != 1 {
		t.Fatalf("saved=%d failed=%d failures=%v", saved, failed, failures)
	}
}

func TestSaveImagesReleasesProgressLock(t *testing.T) {
	calls := 0
	saved, failed, _, _ := saveImages([]string{"https://example.org/a.jpg", "https://example.org/b.jpg"}, t.TempDir(), 0,
		func(string, string) error { return nil }, func(int, int64) {
			calls++
			if calls == 1 {
				panic("progress")
			}
		}, nil)
	if saved != 2 || failed != 0 || calls != 2 {
		t.Fatalf("saved=%d failed=%d callbacks=%d", saved, failed, calls)
	}
}

func TestImageDownloadOutputDir(t *testing.T) {
	s, _ := contractServer(t)
	post := func(root string) *httptest.ResponseRecorder {
		// 每次都重建会话：上次下载成功收尾会清掉预览目录。
		if err := persistScanItems("0123456789abcdef", []string{"invalid"}); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.settings.OutputDir = root
		s.mu.Unlock()
		w := httptest.NewRecorder()
		body := `{"sid":"0123456789abcdef","url":"https://example.org/p","title":"相册","items":["invalid"]}`
		s.handleImageDownload(w, httptest.NewRequest("POST", "/api/images/download", strings.NewReader(body)))
		return w
	}
	root := filepath.Join(config.Root, strings.Repeat("a", 80), strings.Repeat("b", 80))
	w := post(root)
	var d struct{ Dir string }
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.Dir != filepath.Join(root, "图", "other", "相册") {
		t.Errorf("保存目录被改写：%s", w.Body)
	}
	blocked := filepath.Join(config.Root, "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := post(blocked); w.Code != 500 {
		t.Errorf("目录不可用时不能换目录继续：%d %s", w.Code, w.Body)
	}
	// 长父路径 + 长标题不能把整个路径撑爆 Windows 260 上限，父路径仍要原样保留。
	body, _ := json.Marshal(imageDownloadIn{
		SID: "0123456789abcdef", URL: "https://example.org/p",
		Title: strings.Repeat("图", 200), Items: []string{"invalid"},
	})
	s.mu.Lock()
	s.settings.OutputDir = root
	s.mu.Unlock()
	w = httptest.NewRecorder()
	s.handleImageDownload(w, httptest.NewRequest("POST", "/api/images/download", strings.NewReader(string(body))))
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || len([]rune(d.Dir)) > 260 ||
		!strings.HasPrefix(d.Dir, filepath.Join(root, "图", "other")) {
		t.Errorf("长路径未按末级标题收口：%s", w.Body)
	}
}

// 第二次抓取同一个页面必须接着上次的编号往下排。
//
// 以前每次从 001 开始，于是同一个夹子里能出现两个 001-xxx.jpg（现存的
// media/twitter 那个夹子就是这样）—— 文件名带了 hash 所以没互相覆盖，但"001
// 就是第一张"这个约定坏了，按序号读图时从第二张开始全对不上。
func TestNextImageIndexContinuesNumbering(t *testing.T) {
	dir := t.TempDir()
	if got := nextImageIndex(dir); got != 0 {
		t.Errorf("空目录该回 0（第一张编成 001），实际 %d", got)
	}
	for _, n := range []string{"001-abc.jpg", "007-def.jpg", "_src.txt", "不是编号.png"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := nextImageIndex(dir); got != 7 {
		t.Errorf("该数到已有的最大序号 7，实际 %d", got)
	}
	// 判据只认本通道的 `NNN-<hash>` 命名：用户自己放进夹子的 `20240101_xx.jpg`
	// 以前会被读成 202，补抓就从 203 开始排（11-06 实测）。现在必须忽略它。
	if err := os.WriteFile(filepath.Join(dir, "20240101_xx.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := nextImageIndex(dir); got != 7 {
		t.Errorf("混入日期命名的自放文件后仍该数到 7，实际 %d", got)
	}
	// 回归口径补两例（11-06 判据改动）：
	//   - `001`：len=3 的纯序号名，第 4 个字符根本不存在 —— len<4 就得跳过。
	//     退回旧判据（只看前 3 字符是不是数字）会把它数成 1，空夹子误从 002 排。
	only := filepath.Join(dir, "只有001")
	if err := os.MkdirAll(only, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(only, "001"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := nextImageIndex(only); got != 0 {
		t.Errorf("无连字符的裸 001 不计数，该仍回 0（下一张编 001），实际 %d", got)
	}
	//   - `12-abc.jpg`：两位数前缀不是 NNN- 的形状 —— 第 4 个字符是 'a' 不是 '-'，
	//     一样不计数；夹子里最大序号仍是 7。
	if err := os.WriteFile(filepath.Join(dir, "12-abc.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := nextImageIndex(dir); got != 7 {
		t.Errorf("两位数前缀的 12-abc.jpg 不计数，该仍数到 7，实际 %d", got)
	}
	for _, name := range []string{"1000-deadbeef.jpg", "20240101-trip.jpg", "2026-12-31.png"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := nextImageIndex(dir); got != 1000 {
		t.Errorf("应续编 1001，实际最大序号 %d", got)
	}
	if got := nextImageIndex(filepath.Join(dir, "没有这个目录")); got != 0 {
		t.Errorf("目录不存在该回 0，实际 %d", got)
	}
}

// 抖音分享页折成 /note/ 后由 Go 侧详情接口直取，不需要 gallery-dl.exe：
// 缺 gallery-dl 时也不能在第一道闸就回 503（短链展开与规范化要排在缺工具判定之前）。
func TestImageScanDouyinShareWithoutGalleryDL(t *testing.T) {
	s, _ := contractServer(t) // 临时根目录没有 bin/gallery-dl.exe
	oldScan := scanImagePost
	t.Cleanup(func() { scanImagePost = oldScan })
	var gotURL string
	scanImagePost = func(_ context.Context, u string, _ config.Settings) (gallerydl.Result, error) {
		gotURL = u
		return gallerydl.Result{PureImages: true, Title: "图文", Items: []gallerydl.Item{{URL: "https://img.example/a.jpg"}}}, nil
	}
	body, _ := json.Marshal(imageScanIn{URL: "https://www.iesdouyin.com/share/note/7721336434518725499"})
	w := httptest.NewRecorder()
	s.handleImageScan(w, httptest.NewRequest("POST", "/api/images/scan", strings.NewReader(string(body))))
	if w.Code != http.StatusOK {
		t.Fatalf("缺 gallery-dl 时抖音分享页不应回 %d：%s", w.Code, w.Body.String())
	}
	if gotURL != "https://www.douyin.com/note/7721336434518725499" {
		t.Fatalf("应折叠成主站 /note/ 再扫描，实际 %q", gotURL)
	}
	var d struct {
		OK   bool
		SID  string
		Item []map[string]any
	}
	_ = json.Unmarshal(w.Body.Bytes(), &d)
	if !d.OK || d.SID == "" {
		t.Fatalf("应返回勾选器结果，实际 %s", w.Body.String())
	}
}

// v.douyin.com 短链在缺 gallery-dl 时也要先展开再判：落到 /note/ 或 /video/
// 就走 Go 侧详情接口，不该被第一道缺工具闸拦成 503。
func TestImageScanDouyinShortLinkWithoutGalleryDL(t *testing.T) {
	s, _ := contractServer(t)
	oldScan, oldFollow := scanImagePost, followShortLink
	t.Cleanup(func() { scanImagePost, followShortLink = oldScan, oldFollow })
	var gotURL string
	scanImagePost = func(_ context.Context, u string, _ config.Settings) (gallerydl.Result, error) {
		gotURL = u
		return gallerydl.Result{PureImages: true, Title: "图文", Items: []gallerydl.Item{{URL: "https://img.example/a.jpg"}}}, nil
	}
	followShortLink = func(context.Context, string, config.Settings) (string, error) {
		return "https://www.douyin.com/note/7721336434518725499", nil
	}
	body, _ := json.Marshal(imageScanIn{URL: "https://v.douyin.com/abc123/"})
	w := httptest.NewRecorder()
	s.handleImageScan(w, httptest.NewRequest("POST", "/api/images/scan", strings.NewReader(string(body))))
	if w.Code != http.StatusOK {
		t.Fatalf("缺 gallery-dl 时抖音短链不应回 %d：%s", w.Code, w.Body.String())
	}
	if gotURL != "https://www.douyin.com/note/7721336434518725499" {
		t.Fatalf("短链应展开成主站 /note/ 再扫描，实际 %q", gotURL)
	}
}
