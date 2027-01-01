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
