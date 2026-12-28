package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/gallerydl"
	"nagi/internal/model"
)

// 抖音图文帖除 /note/<id> 外，网页地址栏与 modal_id 折规范后还会是 /video/<id>。
// 后者若不做前置图文判定，yt-dlp 会把背景音乐 mp3 当视频「解析成功」，用户
// 只会得到一首音频（2026-12-28 实报）。
func TestDouyinVideoPostPrecheck(t *testing.T) {
	oldRoot := config.Root
	config.SetRoot(t.TempDir())
	t.Cleanup(func() { config.SetRoot(oldRoot) })
	oldScan, oldProbe := scanPost, probeLink
	t.Cleanup(func() { scanPost, probeLink = oldScan, oldProbe })
	const post = "https://www.douyin.com/video/7721336434518725499"

	for _, tc := range []struct {
		name    string
		accept  bool
		pure    bool
		scanErr error
		calls   string
		wantOK  bool
		code    string
	}{
		{"note_style_video", true, true, nil, "scan", true, ""},
		{"plain_video", true, false, nil, "scan probe", true, ""},
		{"extension", false, true, nil, "scan", false, "no_video"},
		{"precheck_fails", true, false, errors.New("403"), "scan probe", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			scanPost = func(_ context.Context, u string, _ config.Settings) (gallerydl.Result, error) {
				calls = append(calls, "scan")
				if u != post {
					t.Errorf("预判应拿规范后的帖子地址，实际 %s", u)
				}
				if tc.scanErr != nil {
					return gallerydl.Result{}, tc.scanErr
				}
				if tc.pure {
					return gallerydl.Result{PureImages: true, Items: []gallerydl.Item{{URL: "https://img.example/a.jpeg"}}}, nil
				}
				return gallerydl.Result{}, nil
			}
			probeLink = func(context.Context, string, config.Settings, time.Duration) (*model.Preview, map[string]any, *model.ProbeError) {
				calls = append(calls, "probe")
				return &model.Preview{}, nil, nil
			}
			body, _ := json.Marshal(parseIn{URL: post, AcceptImages: tc.accept})
			w := httptest.NewRecorder()
			new(Server).handleParse(w, httptest.NewRequest("POST", "/api/parse", strings.NewReader(string(body))))
			var d struct {
				OK        bool
				Code, SID string
				Items     []map[string]any
				Preview   *struct{}
			}
			if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
				t.Fatal(w.Body)
			}
			if strings.Join(calls, " ") != tc.calls {
				t.Fatalf("calls=%v，要 %q；body=%s", calls, tc.calls, w.Body)
			}
			if d.OK != tc.wantOK || d.Code != tc.code {
				t.Fatalf("ok=%t code=%q，要 ok=%t code=%q；body=%s", d.OK, d.Code, tc.wantOK, tc.code, w.Body)
			}
			switch tc.name {
			case "note_style_video":
				if len(d.Items) != 1 || d.SID == "" || loadScanSource(d.SID) != post {
					t.Fatalf("图文应直接给勾选器并记住来源：%s", w.Body)
				}
			case "extension":
				if d.SID != "" {
					t.Fatalf("扩展请求不该建勾选会话：%s", w.Body)
				}
			default:
				if d.Preview == nil || d.SID != "" {
					t.Fatalf("应继续正常视频探测：%s", w.Body)
				}
			}
		})
	}
}
