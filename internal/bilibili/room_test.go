package bilibili

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 固定输入钉住 WBI 签名：key / 时间戳 / 参数一变，w_rid 就必须跟着变 ——
// 这条向量是用同一套公开算法算出来的，任何"手滑改了排序或编码方式"都会红。
func TestSignStable(t *testing.T) {
	key := "0123456789abcdef0123456789abcdef"
	got := Sign(key, 1700000000, map[string]string{
		"room_id":      "1741666338",
		"web_location": "444.8",
	})
	if got.Get("wts") != "1700000000" {
		t.Fatalf("wts 不对：%q", got.Get("wts"))
	}
	if want := "8334edbe71e985fbddda2823ddc4243f"; got.Get("w_rid") != want {
		t.Fatalf("w_rid 不对：%q，期望 %q", got.Get("w_rid"), want)
	}
	// 顺序不影响：map 的遍历顺序是随机的，签名必须稳定。
	for i := 0; i < 5; i++ {
		if again := Sign(key, 1700000000, map[string]string{
			"web_location": "444.8", "room_id": "1741666338"}); again.Get("w_rid") != got.Get("w_rid") {
			t.Fatal("同一个输入两次签名结果不同 —— 排序/编码不稳定")
		}
	}
	// 四个字符必须被剔掉（WBI 的硬规定），否则真接口会回 -352。
	q := Sign(key, 1700000000, map[string]string{"k": "a!b'c(d)e*f"})
	if !strings.Contains(q.Encode(), "k=abcdef") {
		t.Fatalf("特殊字符没剔干净：%s", q.Encode())
	}
}

func TestMixinKey(t *testing.T) {
	img := "0123456789abcdef0123456789abcdef"
	sub := "fedcba9876543210fedcba9876543210"
	if got := mixinKey(img, sub); got != "1022a87ffdaf532cb45ee953dce8c96d" {
		t.Fatalf("mixin key 不对：%q", got)
	}
	if got := mixinKey("short", "x"); len(got) == 0 || len(got) > 32 {
		t.Fatalf("输入太短时不该 panic 或造出超长 key：%q", got)
	}
}

func TestRoomID(t *testing.T) {
	yes := map[string]int64{
		"https://live.bilibili.com/1741666338?session_id=x": 1741666338,
		"https://live.bilibili.com/6/":                      6,
		"http://live.bilibili.com/6":                        6,
	}
	for u, want := range yes {
		if got, ok := RoomID(u); !ok || got != want {
			t.Errorf("%s 应解析成 %d，实得 %d/%v", u, want, got, ok)
		}
	}
	no := []string{
		"https://live.bilibili.com/",
		"https://live.bilibili.com/blanc/123",
		"https://space.bilibili.com/123",
		"https://live.bilibili.com/abc",
	}
	for _, u := range no {
		if id, ok := RoomID(u); ok {
			t.Errorf("%s 不该被认成直播间：%d", u, id)
		}
	}
}

// 用假服务器验整条链：nav 取 key → 签名请求 → 读 anchor_info.base_info.uname。
// 顺带钉住 key 缓存（两次调用只打一次 nav）和"接口报错就返回错误"。
func TestAnchorNameAgainstFakeServer(t *testing.T) {
	img, sub := "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	navHits := 0
	nav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		navHits++
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"wbi_img": map[string]string{
				"img_url": "https://i0.hdslb.com/bfs/wbi/" + img + ".png",
				"sub_url": "https://i0.hdslb.com/bfs/wbi/" + sub + ".png",
			}},
		})
	}))
	defer nav.Close()
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/xlive/web-room/v1/index/getInfoByRoom") {
			t.Errorf("打错接口：%s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("room_id") != "1741666338" || q.Get("w_rid") == "" || q.Get("wts") == "" {
			t.Errorf("请求缺参数：%s", r.URL.RawQuery)
		}
		if want := Sign(mixinKey(img, sub), mustInt64(q.Get("wts")), map[string]string{
			"room_id": "1741666338", "web_location": "444.8"}).Get("w_rid"); q.Get("w_rid") != want {
			t.Errorf("签名对不上")
		}
		if got := r.Header.Get("Referer"); got != "https://live.bilibili.com/" {
			t.Errorf("Referer 不对：%q", got)
		}
		json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"anchor_info": map[string]any{
				"base_info": map[string]string{"uname": " 此去昭昭 "}}},
		})
	}))
	defer live.Close()

	keyMu.Lock()
	cached = wbiKey{}
	keyMu.Unlock()
	t.Cleanup(func() { keyMu.Lock(); cached = wbiKey{}; keyMu.Unlock() })

	for i := 0; i < 2; i++ {
		name, err := anchorName(context.Background(), "https://live.bilibili.com/1741666338?s=1",
			http.DefaultClient, "", nav.URL, live.URL)
		if err != nil {
			t.Fatalf("第 %d 次失败：%v", i+1, err)
		}
		if name != "此去昭昭" {
			t.Fatalf("名字不对：%q（前后空格该被去掉）", name)
		}
	}
	if navHits != 1 {
		t.Errorf("WBI key 该缓存，nav 被打了 %d 次", navHits)
	}

	// 接口回非 0（风控 -352）时必须返回错误，交给调用方静默退回标题。
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"code": -352})
	}))
	defer bad.Close()
	if _, err := anchorName(context.Background(), "https://live.bilibili.com/123",
		http.DefaultClient, "", nav.URL, bad.URL); err == nil {
		t.Fatal("接口回 -352 时该报错")
	}
}

func mustInt64(s string) int64 {
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int64(c-'0')
	}
	return n
}
