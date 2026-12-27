package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"nagi/internal/config"
)

// 电台类直播的流里常常只有音轨（§16.2）。这条测试**不联网**就能跑完整件事：
// 封面预先放进本机缩略图缓存，产物与封面都用 lavfi 现造。
func TestAttachStillFrameTurnsAudioOnlyIntoVideo(t *testing.T) {
	tempRoot(t)
	exe := repoFFmpeg(t)
	dir := t.TempDir()
	product := filepath.Join(dir, "radio.mp4")
	if _, err := runFFmpeg(exe, 60*time.Second, "-v", "error", "-y",
		"-f", "lavfi", "-t", "3", "-i", "anullsrc=r=44100:cl=stereo",
		"-c:a", "aac", "-b:a", "64k", product); err != nil {
		t.Fatalf("造不出纯音频样本：%v", err)
	}
	if h, _ := probeStillFrame(exe, product); h != 0 {
		t.Fatalf("样本本该没有画面，实测高度 %d", h)
	}

	cover := filepath.Join(dir, "cover.jpg")
	if _, err := runFFmpeg(exe, 60*time.Second, "-v", "error", "-y",
		"-f", "lavfi", "-i", "color=c=0x334455:s=320x240:r=1", "-frames:v", "1", cover); err != nil {
		t.Fatalf("造不出封面：%v", err)
	}
	const url = "https://cdn-generated.seiga.nicovideo.jp/thumb/watch/lv000000001"
	cache := config.ThumbFileFor(url)
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cover)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, data, 0o644); err != nil {
		t.Fatal(err)
	}

	s := config.Defaults()
	s.AutoProxy = false
	ok := attachStillFrame(exe, product, url, 3.0, s)
	if !ok {
		t.Fatal("纯音轨 + 有封面，应该补出画面")
	}
	h, dur := probeStillFrame(exe, product)
	if h != 240 {
		t.Errorf("补完应该有 320x240 的画面，实测短边 %d", h)
	}
	if dur < 2.5 || dur > 3.5 {
		t.Errorf("音频时长被改了：%v 秒（原本 3 秒）", dur)
	}
	if _, err := os.Stat(product + ".still.mp4"); err == nil {
		t.Error("留下了中间文件 .still.mp4")
	}
}

// 有画面的普通录制一条都不许碰：那等于把 1080p 重新编码一遍，还可能把尾部校验搞乱。
func TestAttachStillFrameNeverTouchesFilesWithVideo(t *testing.T) {
	tempRoot(t)
	exe := repoFFmpeg(t)
	product := filepath.Join(t.TempDir(), "normal.mp4")
	if _, err := runFFmpeg(exe, 60*time.Second, "-v", "error", "-y",
		"-f", "lavfi", "-t", "2", "-i", "testsrc=size=320x240:rate=10",
		"-f", "lavfi", "-t", "2", "-i", "anullsrc=r=44100:cl=mono",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-shortest", product); err != nil {
		t.Fatalf("造不出带画面的样本：%v", err)
	}
	before, err := os.Stat(product)
	if err != nil {
		t.Fatal(err)
	}
	s := config.Defaults()
	s.AutoProxy = false
	// 封面必须"拿得到"，否则这条测的是网络失败而不是"有画面就别碰"那道自卫。
	// 守卫在读封面之前就返回了，所以这里放一个只有 JPEG 头尾的假图也够（它不该被解码）。
	const coverURL = "https://cdn-generated.seiga.nicovideo.jp/thumb/watch/lv000000002"
	cache := config.ThumbFileFor(coverURL)
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte{0xFF, 0xD8, 0xFF, 0xD9}, 0o644); err != nil {
		t.Fatal(err)
	}
	if ok := attachStillFrame(exe, product, coverURL, 2.0, s); ok {
		t.Error("已经有画面的文件不该被动过")
	}
	after, err := os.Stat(product)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() || after.ModTime() != before.ModTime() {
		t.Errorf("文件被改了：%d@%v → %d@%v", before.Size(), before.ModTime(), after.Size(), after.ModTime())
	}
}

// 拿不到封面时必须原样保留纯音频成品（不许留下半成品，也不许悄悄替换）。
func TestAttachStillFrameWithoutCoverKeepsProduct(t *testing.T) {
	tempRoot(t)
	exe := repoFFmpeg(t)
	product := filepath.Join(t.TempDir(), "radio.mp4")
	if _, err := runFFmpeg(exe, 60*time.Second, "-v", "error", "-y",
		"-f", "lavfi", "-t", "2", "-i", "anullsrc=r=44100:cl=mono", "-c:a", "aac", product); err != nil {
		t.Fatalf("造不出样本：%v", err)
	}
	before, err := os.Stat(product)
	if err != nil {
		t.Fatal(err)
	}
	s := config.Defaults()
	s.AutoProxy = false
	s.Proxy = ""
	// 127.0.0.1:1 上没有监听 ⇒ 立刻连接被拒，不出网。
	if ok := attachStillFrame(exe, product, "http://127.0.0.1:1/none.jpg", 2.0, s); ok {
		t.Error("拿不到封面却报告补好了")
	}
	after, _ := os.Stat(product)
	if after.Size() != before.Size() {
		t.Errorf("纯音频成品被改了大小：%d → %d", before.Size(), after.Size())
	}
	if _, err := os.Stat(product + ".still.mp4"); err == nil {
		t.Error("失败后留下了中间文件")
	}
}

// 一帧静图铺满整条素材的代价必须是被量过的，不是估的（这里只做上限断言，
// 免得慢机器上把测试跑成假红）。
func TestProbeStillFrameReadsBothNumbers(t *testing.T) {
	tempRoot(t)
	exe := repoFFmpeg(t)
	product := filepath.Join(t.TempDir(), "p.mp4")
	if _, err := runFFmpeg(exe, 90*time.Second, "-v", "error", "-y",
		"-loop", "1", "-framerate", "1", "-t", "4", "-i", func() string {
			c := filepath.Join(t.TempDir(), "c.jpg")
			if _, err := runFFmpeg(exe, 30*time.Second, "-v", "error", "-y",
				"-f", "lavfi", "-i", "color=s=640x360:r=1", "-frames:v", "1", c); err != nil {
				t.Fatal(err)
			}
			return c
		}(),
		"-f", "lavfi", "-t", "4", "-i", "anullsrc=r=44100:cl=mono",
		"-c:v", "libx264", "-tune", "stillimage", "-preset", "veryfast",
		"-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", product); err != nil {
		t.Fatalf("静帧合成失败：%v", err)
	}
	h, dur := probeStillFrame(exe, product)
	if h != 360 {
		t.Errorf("640x360 的静帧该报短边 360，got %d", h)
	}
	if dur < 3.5 || dur > 4.5 {
		t.Errorf("4 秒素材实测 %v 秒", dur)
	}
}
