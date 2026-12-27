package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 图片下载从"一张接一张"改成固定并发，靠的就是这个调度器：每个下标必须恰好
// 跑一次（漏一张就是少存一张图，跑两次就是两个 goroutine 写同一个文件）。
func TestForEachIndexedCoversEveryIndexOnce(t *testing.T) {
	const n = 37
	var mu sync.Mutex
	seen := make([]int, n)
	forEachIndexed(n, 4, func(i int) {
		mu.Lock()
		seen[i]++
		mu.Unlock()
	})
	for i, c := range seen {
		if c != 1 {
			t.Fatalf("下标 %d 跑了 %d 次", i, c)
		}
	}
}

// 并发是真并发：3 个任务必须能同时进到 fn 里。串行实现会在这条测试上超时。
func TestForEachIndexedRunsConcurrently(t *testing.T) {
	const workers = 3
	entered := make(chan struct{}, workers)
	release := make(chan struct{})
	done := make(chan struct{})
	go func() {
		forEachIndexed(workers, workers, func(int) {
			entered <- struct{}{}
			<-release
		})
		close(done)
	}()
	for i := 0; i < workers; i++ {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("只有 %d 个任务同时进场 —— 没有并发", i)
		}
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("forEachIndexed 没在放行后返回")
	}
}

// 并发上限不能超过设定值：节点上同时开太多连接反而更慢（8 路实测比 4 路慢）。
func TestForEachIndexedBoundsConcurrency(t *testing.T) {
	const n, workers = 24, 4
	var mu sync.Mutex
	cur, peak := 0, 0
	forEachIndexed(n, workers, func(int) {
		mu.Lock()
		cur++
		if cur > peak {
			peak = cur
		}
		mu.Unlock()
		time.Sleep(time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
	})
	if peak > workers {
		t.Fatalf("并发峰值 %d 超过上限 %d", peak, workers)
	}
}

// 空清单不该起 goroutine，也不该死锁；workers 大于任务数时同理。
func TestForEachIndexedEdgeCases(t *testing.T) {
	called := false
	forEachIndexed(0, 4, func(int) { called = true })
	if called {
		t.Fatal("n=0 时不该调用")
	}
	var mu sync.Mutex
	c := 0
	forEachIndexed(3, 10, func(int) { mu.Lock(); c++; mu.Unlock() })
	if c != 3 {
		t.Fatalf("workers > n 时应跑满 3 次，实际 %d", c)
	}
}

// 下载循环：编号要接着夹子里已有的走、失败清单要按**勾选顺序**（并发完成次序是
// 随机的），非 http 的条目要单独拒掉而不是让 fetcher 去试。
func TestSaveImagesNumbersAndReportsInOrder(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	dest := map[string]string{}
	saved, failed, _, failures := saveImages([]string{
		"https://cdn.example/a.jpg",
		"https://cdn.example/b.jpg",
		"https://cdn.example/c.jpg?x=1",
		"ftp://nope/x.jpg",
	}, dir, 6, func(raw, d string) error {
		if strings.Contains(raw, "/b.jpg") {
			return errors.New("403 Forbidden")
		}
		if err := os.WriteFile(d, []byte("img"), 0o644); err != nil {
			return err
		}
		mu.Lock()
		dest[raw] = filepath.Base(d)
		mu.Unlock()
		return nil
	}, nil, nil)
	if saved != 2 || failed != 2 {
		t.Fatalf("应为成功 2 / 失败 2，实际 %d / %d", saved, failed)
	}
	if got := dest["https://cdn.example/a.jpg"]; !strings.HasPrefix(got, "007-") {
		t.Errorf("编号应接着 start=6 走（007），实际 %s", got)
	}
	if got := dest["https://cdn.example/c.jpg?x=1"]; !strings.HasPrefix(got, "009-") {
		t.Errorf("第三张应是 009，实际 %s", got)
	}
	if len(failures) != 2 ||
		!strings.Contains(failures[0], "/b.jpg") ||
		!strings.Contains(failures[1], "ftp://nope/x.jpg") {
		t.Fatalf("失败清单应按勾选顺序，实际 %q", failures)
	}
	if _, err := os.Stat(filepath.Join(dir, dest["https://cdn.example/a.jpg"])); err != nil {
		t.Errorf("文件没落盘：%v", err)
	}
}

// 取消发生在下载途中：后面的图一张都不该开始，而且不算"失败"。
func TestSaveImagesStopsWithoutCountingFailures(t *testing.T) {
	dir := t.TempDir()
	var called int32
	saved, failed, skipped, failures := saveImages(
		[]string{"https://cdn.example/a.jpg", "https://cdn.example/b.jpg", "https://cdn.example/c.jpg"},
		dir, 0,
		func(raw, d string) error { atomic.AddInt32(&called, 1); return os.WriteFile(d, []byte("x"), 0o644) },
		nil,
		func() bool { return true }, // 一开始就"已取消"
	)
	if saved != 0 || failed != 0 || skipped != 3 {
		t.Fatalf("应全部跳过、不算失败：saved=%d failed=%d skipped=%d", saved, failed, skipped)
	}
	if atomic.LoadInt32(&called) != 0 {
		t.Errorf("取消之后仍发起了 %d 次下载", called)
	}
	if len(failures) != 0 {
		t.Errorf("跳过不该进失败清单：%q", failures)
	}
}

// 11-17 审查抓到的乱序：各 worker 各自 AddInt64 拿累加快照，但"Add 完"到
// "调用 progress"之间会被调度打断，较小的累加快快照可能比较大的更晚到回调，
// 把卡片张数/字节和 provenance 的 bytes 覆盖回小值。修复把"累加+回调"锁成
// 一段，回调收到的 (done, bytes) 序列必须单调不减。
func TestSaveImagesProgressIsMonotonic(t *testing.T) {
	dir := t.TempDir()
	var seen []int64
	progress := func(done int, b int64) {
		// 回调已被 saveImages 串行化，这里无需加锁。
		seen = append(seen, b)
	}
	items := []string{
		"https://cdn.example/a.jpg",
		"https://cdn.example/b.jpg",
		"https://cdn.example/c.jpg",
		"https://cdn.example/d.jpg",
		"https://cdn.example/e.jpg",
		"https://cdn.example/f.jpg",
	}
	saveImages(items, dir, 0, func(raw, d string) error {
		// 让靠后的图先完成、靠前的图后完成，逼出完成次序与勾选次序相反。
		var n int
		switch {
		case strings.Contains(raw, "/a.jpg"):
			n = 10
			time.Sleep(30 * time.Millisecond)
		case strings.Contains(raw, "/b.jpg"):
			n = 20
			time.Sleep(25 * time.Millisecond)
		case strings.Contains(raw, "/c.jpg"):
			n = 30
			time.Sleep(20 * time.Millisecond)
		case strings.Contains(raw, "/d.jpg"):
			n = 40
			time.Sleep(15 * time.Millisecond)
		case strings.Contains(raw, "/e.jpg"):
			n = 50
			time.Sleep(10 * time.Millisecond)
		default:
			n = 60
		}
		return os.WriteFile(d, make([]byte, n), 0o644)
	}, progress, nil)

	if len(seen) != len(items) {
		t.Fatalf("应有 %d 次进度回调，实际 %d", len(items), len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] < seen[i-1] {
			t.Fatalf("进度字节必须单调不减，第 %d 次倒退了：%v", i, seen)
		}
	}
	if seen[len(seen)-1] != 210 {
		t.Errorf("最终累计字节应为 10+20+...+60=210，实际 %d", seen[len(seen)-1])
	}
}
