package server

import (
	"net/http"
	"strconv"
	"testing"
)

// /api/window 的 action=remember 以前不校验 value：未知值零副作用却回 200，
// 而同一个值走 /api/close-action 是 400。两条路现在共用 validCloseAction。
func TestWindowRememberSharesCloseActionWhitelist(t *testing.T) {
	_, ts := contractServer(t)
	for _, v := range []string{"ask", "", "tray", "quit", "close", "minimize", "whatever"} {
		wBody := `{"action":"remember","value":` + strconv.Quote(v) + `}`
		cBody := `{"action":` + strconv.Quote(v) + `}`
		cw, _, _ := call(t, ts, "POST", "/api/window", wBody, nagiHdr)
		cc, _, _ := call(t, ts, "POST", "/api/close-action", cBody, nagiHdr)
		want := http.StatusOK
		if !validCloseAction(v) {
			want = http.StatusBadRequest
		}
		if cw != want || cc != want {
			t.Errorf("值 %q：/api/window=%d /api/close-action=%d，都应回 %d", v, cw, cc, want)
		}
	}
}

// title-reserve 是顶栏动态命中区上报：合法请求回 200，未知动作仍回 400。
func TestWindowTitleReserveAction(t *testing.T) {
	_, ts := contractServer(t)
	code, out, _ := call(t, ts, "POST", "/api/window", `{"action":"title-reserve","width":520}`, nagiHdr)
	if code != http.StatusOK {
		t.Fatalf("title-reserve 应回 200，实际 %d / %v", code, out)
	}
	if ok, _ := out["ok"].(bool); !ok {
		t.Errorf("应回 ok:true，实际 %v", out)
	}
	if code, _, _ := call(t, ts, "POST", "/api/window", `{"action":"nope"}`, nagiHdr); code != http.StatusBadRequest {
		t.Errorf("未知动作仍应回 400，实际 %d", code)
	}
}

// 白名单本身：ask / 空串 / tray / quit 是 /api/close-action 原有的全量合法值，
// 一个不能少、一个不能多。
func TestValidCloseActionMatchesOriginalWhitelist(t *testing.T) {
	for _, v := range []string{"ask", "", "tray", "quit"} {
		if !validCloseAction(v) {
			t.Errorf("合法退出偏好 %q 被拒了", v)
		}
	}
	for _, v := range []string{"close", "drag", "min", "ASK", " tray "} {
		if validCloseAction(v) {
			t.Errorf("非法退出偏好 %q 被放行了", v)
		}
	}
}
