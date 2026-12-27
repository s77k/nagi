package server

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nagi/internal/config"
)

// A-2 并发回归（11-06）：downloadThumb / fetchPicture 以前把响应落到**固定名**
// <dest>.part 再 rename 进缓存 —— 并发首发同一个未缓存 URL 时两个写者互相截断
// 交叉写，先完成者把混合内容 rename 进缓存，fileExists 只看 size>0，坏图从此
// 永驻。本轮改成临时名带序号（partSeq）、rename 失败也清自己的临时件。
//
// 这支并发 N 发打同一个未缓存 dest，钉住三件事：
//
//	① 每一路要么 200 要么 404；给出 200 的那几路，字节必须与参考一致 ——
//	   不许把交叉写的半截内容端给页面；
//	② 全部结束后 dest 在盘且 sha1 == 参考字节；
//	③ 无 .part 残留（核心判据：旧代码 loser rename 失败 + 不清理 = 留 .part）。
//
// 上游是本机 httptest 慢速源（分块 + 停顿，把并发窗口撑到几百毫秒，固定名变异
// 体在这种窗口下必然互相截断）。/api/thumb 的白名单是包级变量：测试里临时换成
// 127.0.0.1 走完整链路，出栈还原。Settings 传零值（不走代理探测），上游直连。
func TestThumbConcurrentFirstFetchNoResidue(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })
	config.EnsureDirs()

	oldAllow := thumbAllow
	thumbAllow = []string{"127.0.0.1", "localhost"}
	t.Cleanup(func() { thumbAllow = oldAllow })

	// 参考字节：锯齿图案填满 2 MiB。图案化是故意的 —— 全零的话，旧代码那种
	// 「两个写者交叉写」在 sha1 上现不了形。
	payload := make([]byte, 2<<20)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	ref := sha1.Sum(payload)
	refHex := hex.EncodeToString(ref[:])

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 128 KiB × 16 块、块间 25ms：单路 ~400ms，8 路并发的窗口全程重叠。
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		for off := 0; off < len(payload); off += 128 << 10 {
			end := min(off+128<<10, len(payload))
			if _, err := w.Write(payload[off:end]); err != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			time.Sleep(25 * time.Millisecond)
		}
	}))
	defer upstream.Close()

	s := New(config.Settings{}, mapFS("const X = 1;"))
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	target := upstream.URL + "/race.jpg"
	reqURL := ts.URL + "/api/thumb?url=" + url.QueryEscape(target)

	const N = 8
	type shot struct {
		status int
		sha    string
	}
	shots := make([]shot, N)
	var wg sync.WaitGroup
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := http.Get(reqURL)
			if err != nil {
				shots[i] = shot{status: -1}
				return
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			sum := sha1.Sum(body)
			shots[i] = shot{status: res.StatusCode, sha: hex.EncodeToString(sum[:])}
		}(i)
	}
	wg.Wait()

	// ① 状态码只能 200 / 404（last-man-wins：输的那几路 404 是架构内的），且
	//    每一路 200 的字节都必须是干净的参考字节。
	ok200 := 0
	for i, sh := range shots {
		if sh.status != http.StatusOK && sh.status != http.StatusNotFound {
			t.Errorf("第 %d 路：状态码 %d 不在 200/404 里（连不上上游或链路炸了）", i, sh.status)
			continue
		}
		if sh.status == http.StatusOK {
			ok200++
			if sh.sha != refHex {
				t.Errorf("第 %d 路 200 的字节 sha1=%s ≠ 参考 %s —— 交叉写的坏内容进了响应", i, sh.sha, refHex)
			}
		}
	}
	if ok200 == 0 {
		t.Fatalf("%d 发全 404，上游或路由没工作：%v", N, shots)
	}

	// ② 缓存落盘：存在、字节数与 sha1 都等于参考。
	cache := config.ThumbFileFor(target)
	st, err := os.Stat(cache)
	if err != nil {
		t.Fatalf("并发首发后缓存 %s 不在盘上：%v", cache, err)
	}
	got, err := os.ReadFile(cache)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum(got)
	if hex.EncodeToString(sum[:]) != refHex || st.Size() != int64(len(payload)) {
		t.Errorf("缓存损坏：size=%d sha1=%s，应为 size=%d sha1=%s —— 混合内容被 rename 进了缓存",
			st.Size(), hex.EncodeToString(sum[:]), len(payload), refHex)
	}

	// ③ 无 .part 残留（核心判据）。唯一临时名 + 失败清理之下，下载完和失败完
	//    都该收走自己的临时件；旧代码留给维护扫描器的 .part 在这里不许出现。
	entries, err := os.ReadDir(config.ThumbDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			t.Errorf("并发首发后留了 .part 残留：%s（loser 不清理自己的临时件就是这条）", filepath.Join(config.ThumbDir(), e.Name()))
		}
	}
}
