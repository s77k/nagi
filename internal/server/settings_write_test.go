package server

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
)

// handleSettings 的「读 cur → config.Save(next) → setSettings(next)」以前没有
// 串行化：两个页签并发自动保存时各自读到同一份 cur，最后内存与盘可能停在
// 相反的两份上。settingsWriteMu 只盖这一段，这里钉住并发后的最终一致性。
func TestSettingsConcurrentSaveKeepsDiskAndMemoryAligned(t *testing.T) {
	s, ts := contractServer(t)
	const n = 6
	type res struct {
		code int
		err  error
	}
	ch := make(chan res, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			body := `{"concurrent":` + strconv.Itoa(i+1) + `}`
			req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/settings", strings.NewReader(body))
			if err != nil {
				ch <- res{0, err}
				return
			}
			req.Header.Set("X-nagi", "test")
			r, err := http.DefaultClient.Do(req)
			if err != nil {
				ch <- res{0, err}
				return
			}
			defer r.Body.Close()
			_, _ = io.Copy(io.Discard, r.Body)
			ch <- res{r.StatusCode, nil}
		}(i)
	}
	for i := 0; i < n; i++ {
		r := <-ch
		if r.err != nil {
			t.Fatalf("并发保存请求失败：%v", r.err)
		}
		if r.code != http.StatusOK {
			t.Errorf("并发保存应回 200，实际 %d", r.code)
		}
	}
	mem := s.Settings().Concurrent
	disk := config.Load().Concurrent
	if mem != disk {
		t.Errorf("并发保存后内存 concurrent=%d 与盘上 %d 不一致", mem, disk)
	}
}

// 写锁用 defer 兜住所有早退分支：目录不可写回 400 之后，锁必须已经放开，
// 否则下一次保存会被永久卡住（这正是「接口时好时坏」的典型形状）。
func TestSettingsWriteLockReleasedOnEarlyReturn(t *testing.T) {
	_, ts := contractServer(t)
	code, _, _ := call(t, ts, "POST", "/api/settings",
		`{"output_dir":"Z:\\nagi-no-such-drive\\nope"}`, nagiHdr)
	if code != http.StatusBadRequest {
		t.Fatalf("不可写目录应回 400（预置失败本测试无意义），实际 %d", code)
	}

	client := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/settings",
		strings.NewReader(`{"concurrent":3}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-nagi", "test")
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("早退后写锁没释放，后续保存被卡住：%v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("早退后应仍能正常保存，实际 %d", res.StatusCode)
	}
}

// A 保存 next 后解锁去搬文件，B 在这期间另存一份；A 搬运失败回滚时必须
// 认出自己已不是最后写入者，只记日志跳过 —— 否则会把 B 的写入一起抹掉。
func TestRollbackSettingsDoesNotEraseNewerSave(t *testing.T) {
	s, ts := contractServer(t)
	cur := config.Defaults()
	next := cur
	next.Concurrent = 5
	if err := config.Save(next); err != nil {
		t.Fatalf("预置 A 的保存失败：%v", err)
	}
	s.setSettings(next)

	// B 走真实接口：会经过 settingsWriteMu 把 concurrent 改成 9。
	// concurrent 在 Patch.Apply 里被裁到 [1,4]，这里用合法的 3，别让预置
	// 自己先撞上裁剪逻辑。
	code, _, _ := call(t, ts, "POST", "/api/settings", `{"concurrent":3}`, nagiHdr)
	if code != http.StatusOK {
		t.Fatalf("B 的保存应回 200，实际 %d", code)
	}
	if got := s.Settings().Concurrent; got != 3 {
		t.Fatalf("预置失败：B 保存后内存 concurrent=%d", got)
	}

	s.rollbackSettings(cur, next)

	if got := s.Settings().Concurrent; got != 3 {
		t.Errorf("回滚把内存中 B 的值抹掉了：%d", got)
	}
	if got := config.Load().Concurrent; got != 3 {
		t.Errorf("回滚把盘上 B 的值抹掉了：%d", got)
	}
}

// 自己仍是最后写入者时，回滚必须照旧生效（§7.14 不能因为加了闸而失效）。
func TestRollbackSettingsRestoresWhenStillLatestWriter(t *testing.T) {
	s, _ := contractServer(t)
	cur := config.Defaults()
	next := cur
	next.Concurrent = 5
	if err := config.Save(next); err != nil {
		t.Fatalf("预置保存失败：%v", err)
	}
	s.setSettings(next)

	s.rollbackSettings(cur, next)

	if got := s.Settings().Concurrent; got != cur.Concurrent {
		t.Errorf("应回滚到 %d，内存实际 %d", cur.Concurrent, got)
	}
	if got := config.Load().Concurrent; got != cur.Concurrent {
		t.Errorf("应回滚到 %d，盘上实际 %d", cur.Concurrent, got)
	}
}
