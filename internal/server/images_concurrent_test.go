package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// 同标题的两个图集并发保存必须拿到不同编号（§8 P1 遗留）：未加锁时两边
// nextImageIndex 读到同一个 top，都会是 001-…。
func TestConcurrentImageDownloadsDoNotReuseNumbers(t *testing.T) {
	s, _ := contractServer(t)
	var mu sync.Mutex
	var dests []string
	oldFetch := fetchPictureFn
	t.Cleanup(func() { fetchPictureFn = oldFetch })
	fetchPictureFn = func(_ *Server, _ string, dest string, _ time.Duration, _ string) error {
		time.Sleep(15 * time.Millisecond) // 放大两个请求的交错窗口
		mu.Lock()
		dests = append(dests, filepath.Base(dest))
		mu.Unlock()
		return os.WriteFile(dest, []byte("fake-image"), 0o644)
	}

	const title = "同名帖子"
	posts := []struct {
		sid, src, img string
	}{
		{"0123456789abcdef", "https://x.com/a/status/1", "https://pbs.twimg.com/media/a?format=jpg&name=orig"},
		{"abcdef0123456789", "https://x.com/b/status/2", "https://pbs.twimg.com/media/b?format=jpg&name=orig"},
	}
	for _, p := range posts {
		if err := persistScanItems(p.sid, []string{p.img}); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for _, p := range posts {
		wg.Add(1)
		go func(p struct{ sid, src, img string }) {
			defer wg.Done()
			body, _ := json.Marshal(imageDownloadIn{SID: p.sid, URL: p.src, Title: title, Items: []string{p.img}})
			w := httptest.NewRecorder()
			s.handleImageDownload(w, httptest.NewRequest("POST", "/api/images/download", strings.NewReader(string(body))))
		}(p)
	}
	wg.Wait()

	if len(dests) != 2 {
		t.Fatalf("两张图都应落盘，实际 %v", dests)
	}
	nums := make([]string, 0, 2)
	for _, n := range dests {
		nums = append(nums, n[:3])
	}
	sort.Strings(nums)
	if nums[0] == nums[1] || nums[0] != "001" || nums[1] != "002" {
		t.Fatalf("并发保存的编号应互不相同且从 001、002 排起，实际 %v（文件 %v）", nums, dests)
	}
}

// 不同标题夹的图片保存不能互相阻塞：编号预留的锁若把整段 saveImages（含网络
// 下载）包住，两个毫不相干的帖子也会被串行化。这里让第一个请求卡在下载里，
// 第二个不同标题的请求必须能在它释放前完成。
func TestImageDownloadsInDifferentFoldersDoNotSerialize(t *testing.T) {
	s, _ := contractServer(t)
	firstInFetch := make(chan struct{})
	releaseFirst := make(chan struct{})
	oldFetch := fetchPictureFn
	t.Cleanup(func() { fetchPictureFn = oldFetch })
	fetchPictureFn = func(_ *Server, _ string, dest string, _ time.Duration, _ string) error {
		if strings.Contains(dest, "甲帖") {
			close(firstInFetch)
			<-releaseFirst
		}
		return os.WriteFile(dest, []byte("fake-image"), 0o644)
	}

	for i, sid := range []string{"1111111111111111", "2222222222222222"} {
		if err := persistScanItems(sid, []string{"https://pbs.twimg.com/media/" + sid + "?format=jpg"}); err != nil {
			t.Fatal(err)
		}
		_ = i
	}
	run := func(sid, title, url string, done chan<- struct{}) {
		body, _ := json.Marshal(imageDownloadIn{SID: sid, URL: url, Title: title, Items: []string{"https://pbs.twimg.com/media/" + sid + "?format=jpg"}})
		w := httptest.NewRecorder()
		s.handleImageDownload(w, httptest.NewRequest("POST", "/api/images/download", strings.NewReader(string(body))))
		if done != nil {
			close(done)
		}
	}

	firstDone := make(chan struct{})
	go run("1111111111111111", "甲帖", "https://x.com/a/status/1", firstDone)
	select {
	case <-firstInFetch:
	case <-time.After(3 * time.Second):
		close(releaseFirst)
		t.Fatal("第一个请求没有进入下载阶段")
	}

	secondDone := make(chan struct{})
	go run("2222222222222222", "乙帖", "https://x.com/b/status/2", secondDone)
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		<-firstDone
		<-secondDone
		t.Fatal("不同标题夹的保存被串行阻塞：编号预留的锁覆盖了下载阶段")
	}

	close(releaseFirst)
	<-firstDone
}
