package engine

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/model"
)

// 分轨直播端到端（§7.1 方案①）。本机起一个「niconico 形状」的 HLS 服务器：
// master 挂画面、声音两条 variant（EXT-X-MEDIA 关联音频），分片 AES-128 加密，
// 密钥只对带会话 cookie 的请求放行 —— 10-30 实测裸 ffmpeg 取 nico 的密钥是
// 403，所以 cookie 有没有真的随 -headers 送出去，这条测试就是判据。清单按直播
// 样式逐步追加，12 段录满才打出 ENDLIST，走的是「自然结束」分支。全程不联网。

const trackCookieSecret = "nagi_session=secret123"

type liveFixture struct {
	srv     *httptest.Server
	keyHits int // 密钥被请求过的次数
	keyAuth int // 其中带着正确 cookie 的次数
	mu      sync.Mutex
	segDir  string
	vars    map[string]*growingPlaylist
}

// growingPlaylist 按直播的样子长大：前 3 段立刻可见，之后每 400ms 追加一段，
// 追完打出 ENDLIST —— 那一刻 ffmpeg 应当自己退出，录制按"自然结束"收尾。
type growingPlaylist struct {
	mu       sync.Mutex
	header   string
	segments []string
	shown    int
}

func (g *growingPlaylist) body() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shown < len(g.segments) {
		return g.header + strings.Join(g.segments[:g.shown], "\n") + "\n"
	}
	return g.header + strings.Join(g.segments, "\n") + "\n#EXT-X-ENDLIST\n"
}

func (g *growingPlaylist) grow() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.shown < len(g.segments) {
		g.shown++
		return true
	}
	return false
}

// splitPlaylist 把 ffmpeg 生成的 VOD 清单拆成「头（含 KEY 行）+ 段条目」。
// 段名按 base 重写 —— 生成时 -hls_segment_filename 用的是绝对路径，直播清单里
// 必须是相对名，客户端才按 variant 清单的地址来取。
func splitPlaylist(raw string) (string, []string) {
	raw = strings.ReplaceAll(raw, "#EXT-X-ENDLIST", "")
	lines := strings.Split(raw, "\n")
	var header []string
	var segments []string
	i := 0
	for ; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "#EXTINF") {
			break
		}
		if strings.TrimSpace(lines[i]) != "" {
			header = append(header, lines[i])
		}
	}
	for ; i+1 < len(lines); i += 2 {
		if !strings.HasPrefix(lines[i], "#EXTINF") {
			break
		}
		segments = append(segments, lines[i]+"\n"+filepath.Base(strings.TrimSpace(lines[i+1])))
	}
	return strings.Join(header, "\n") + "\n", segments
}

const masterText = `#EXTM3U
#EXT-X-VERSION:6
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="aud",NAME="audio",DEFAULT=YES,URI="audio.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=1500000,RESOLUTION=320x240,CODECS="avc1.64000d,mp4a.40.2",AUDIO="aud"
video.m3u8
`

func newLiveFixture(t *testing.T) *liveFixture {
	t.Helper()
	exe := repoFFmpeg(t)
	dir := t.TempDir()
	f := &liveFixture{segDir: dir, vars: map[string]*growingPlaylist{}}

	key := make([]byte, 16)
	iv := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.bin"), key, 0o644); err != nil {
		t.Fatal(err)
	}
	keyinfo := filepath.Join(dir, "key.info")
	// 行1 = 清单里出现的密钥 URI（相对名）；行2 = 生成侧密钥文件；行3 = IV。
	// IV 要裸 hex —— 带 0x 前缀 ffmpeg 的 crypto 协议不认（实测 -22 Invalid
	// argument，encryption_iv 选项直接设不进去）。
	body := fmt.Sprintf("key.bin\n%s\n%s\n", filepath.Join(dir, "key.bin"), hex.EncodeToString(iv))
	if err := os.WriteFile(keyinfo, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	hls := func(src, codec string) {
		t.Helper()
		out := filepath.Join(dir, codec+"_")
		o, err := runFFmpeg(exe, 90*time.Second, "-v", "error", "-y",
			"-f", "lavfi", "-i", src,
			"-c:v", "libx264", "-preset", "ultrafast",
			"-force_key_frames", "expr:gte(t,n_forced*1)",
			"-f", "hls", "-hls_time", "1", "-hls_list_size", "0",
			"-hls_playlist_type", "vod", "-hls_key_info_file", keyinfo,
			"-hls_segment_filename", out+"%d.ts", out+"playlist.m3u8")
		if err != nil {
			t.Fatalf("造不出 %s 分片：%v\nffmpeg 输出：\n%s", codec, err, o)
		}
	}
	hls("testsrc=duration=12:size=320x240:rate=15", "video")
	// 音频那份不能照抄 -c:v libx264，单独来一遍。
	if o, err := runFFmpeg(exe, 90*time.Second, "-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=12",
		"-c:a", "aac", "-b:a", "64k",
		"-f", "hls", "-hls_time", "1", "-hls_list_size", "0",
		"-hls_playlist_type", "vod", "-hls_key_info_file", keyinfo,
		"-hls_segment_filename", filepath.Join(dir, "audio%d.ts"), filepath.Join(dir, "audio_playlist.m3u8")); err != nil {
		t.Fatalf("造不出 audio 分片：%v\nffmpeg 输出：\n%s", err, o)
	}

	for _, name := range []string{"video", "audio"} {
		raw, err := os.ReadFile(filepath.Join(dir, name+"_playlist.m3u8"))
		if err != nil {
			t.Fatal(err)
		}
		header, segments := splitPlaylist(string(raw))
		if len(segments) < 6 {
			t.Fatalf("%s 清单只拆出 %d 段，fixture 不对：%q", name, len(segments), header)
		}
		f.vars[name+".m3u8"] = &growingPlaylist{header: header, segments: segments, shown: 3}
	}

	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *liveFixture) serve(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(r.URL.Path)
	switch {
	case r.URL.Path == "/hls/master.m3u8":
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte(masterText))
	case name == "video.m3u8" || name == "audio.m3u8":
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte(f.vars[name].body()))
	case name == "key.bin":
		f.mu.Lock()
		f.keyHits++
		ok := strings.Contains(r.Header.Get("Cookie"), trackCookieSecret)
		if ok {
			f.keyAuth++
		}
		f.mu.Unlock()
		if !ok {
			http.Error(w, "403 without session", http.StatusForbidden)
			return
		}
		data, err := os.ReadFile(filepath.Join(f.segDir, "key.bin"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(data)
	case strings.HasSuffix(name, ".ts"):
		data, err := os.ReadFile(filepath.Join(f.segDir, name))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	default:
		http.Error(w, "not found: "+r.URL.Path, http.StatusNotFound)
	}
}

// keyStats 快照，避免测试断言和数据竞争。
func (f *liveFixture) keyStats() (hits, auth int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keyHits, f.keyAuth
}

func TestLiveTracksRecordsBothTracksEndToEnd(t *testing.T) {
	tempRoot(t)
	f := newLiveFixture(t)

	// 清单按直播节奏长大：fixture 建好就开始追加，不等录制开始。
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(400 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				grown := false
				for _, g := range f.vars {
					if g.grow() {
						grown = true
					}
				}
				if !grown {
					return
				}
			}
		}
	}()

	// 会话 cookie：nico 的密钥请求必须带着它才拿得到密钥内容。
	if err := os.MkdirAll(config.CookiesDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	line := ".nicovideo.jp\tTRUE\t/\tTRUE\t9999999999\tnagi_session\tsecret123\n"
	if err := os.WriteFile(cookies.Path("niconico"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	s := config.Defaults()
	s.AutoProxy = false
	s.Proxy = ""
	s.FfmpegPath = repoFFmpeg(t)
	eng := New(func() config.Settings { return s })
	eng.Start()

	master := f.srv.URL + "/hls/master.m3u8"
	page := "https://live.nicovideo.jp/watch/lvE2E000001"
	task := eng.Add(page, "best", "", false, false, map[string]any{
		"is_live": true, "split_tracks": true, "manifest": master,
		"id": "lvE2E000001", "title": "分轨端到端", "webpage_url": page,
	})

	var done *Task
	deadline := time.Now().Add(150 * time.Second)
	for time.Now().Before(deadline) {
		for i, t2 := range eng.Snapshot() {
			_ = i
			if t2.ID == task.ID {
				st := t2
				done = &st
			}
		}
		if done != nil && (done.Status == "finished" || done.Status == "error" || done.Status == "need_attention") {
			break
		}
		time.Sleep(400 * time.Millisecond)
	}
	if done == nil {
		t.Fatal("任务没跑完（150 秒超时）")
	}
	if done.Status != "finished" {
		t.Fatalf("状态 = %s（要 finished）：%s\n日志：\n%s",
			done.Status, done.ErrorText, strings.Join(done.Log, "\n"))
	}
	if done.RecordedSec < 8 {
		t.Errorf("只录到 %.1f 秒，12 段该有 10+ 秒", done.RecordedSec)
	}
	pr := probeProduct(s.FfmpegPath, done.Dest)
	if pr.Video != 1 || pr.Audio != 1 {
		t.Fatalf("成品轨数不对：video=%d audio=%d —— 两轨没有同时落盘", pr.Video, pr.Audio)
	}
	if pr.Height != 240 {
		t.Errorf("画面尺寸 %dp，fixture 是 240p", pr.Height)
	}
	hits, auth := f.keyStats()
	if hits == 0 || auth == 0 {
		t.Errorf("密钥请求 hits=%d auth=%d：cookie 没有随 -headers 送出去", hits, auth)
	}
	if _, err := os.Stat(done.Dest + ".part"); !os.IsNotExist(err) {
		t.Errorf(".part 没被收尾收走（%s）", done.Dest+".part")
	}
	if joined := strings.Join(done.Log, "\n"); strings.Contains(joined, "secret123") {
		t.Error("会话 cookie 被整串写进了卡片日志")
	}
}

// 编译期守着 Meta 的两个新字段别被顺手删掉 —— RequeueLive 重建的 preview 靠它们
// 让「再录一段」也走这条通路。
var _ = model.Meta{SplitTracks: true, Manifest: "x.m3u8"}
