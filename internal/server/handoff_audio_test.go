package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"nagi/internal/config"
)

// 分离轨的音频地址与画面同罪：ffmpeg 会真的请求它。旧实现只验画面，
// 音频指本机/内网/Windows 短形环回一律放行（11-29 功能审计）。
func TestHandoffAudioAddressValidated(t *testing.T) {
	dir, err := os.MkdirTemp("", "nagi-handoff-audio")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	s := New(config.Defaults(), mapFS("const X = 1;"))
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	post := func(audio string) int {
		body, _ := json.Marshal(map[string]any{
			"site": "youtube", "pageUrl": "https://www.youtube.com/watch?v=abcdefghijk",
			"title": "x",
			"progressive": []map[string]string{
				{"url": "https://example.com/v.mp4", "audioUrl": audio},
			},
		})
		req, _ := http.NewRequest("POST", ts.URL+"/api/handoff", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-nagi", "1")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}

	for _, bad := range []string{
		"http://127.0.0.1:8765/api/ping",
		"http://localhost/x",
		"http://2130706433/x", // Windows 解析进环回的整数形
		"http://127.1/x",
		"http://0x7f000001/x",
		"ftp://example.com/a",
	} {
		if code := post(bad); code != http.StatusForbidden && code != http.StatusBadRequest {
			t.Errorf("音频地址 %q 应被拒，实际 %d", bad, code)
		}
	}
	if code := post("https://example.com/a.mp4"); code != http.StatusOK {
		t.Errorf("合法音频对被误拒：%d", code)
	}
}
