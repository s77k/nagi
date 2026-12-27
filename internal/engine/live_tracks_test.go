package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/model"
)

// 出口在 TLS 半路掐断时，起一个浏览器走的还是同一个出口，照样断 —— 白付一次
// 开 Chrome 的钱（§7.10 那族"看起来在救其实没用"的降级）。
func TestTLSResetIsNotAFallbackCode(t *testing.T) {
	if fallbackCodes["tls_reset"] {
		t.Error("tls_reset 被放进了降级白名单，会白起一次 Chrome")
	}
}

// 10-30 从真文件上抓下来的两段 banner。留原样，不手打 —— 手打的 fixture 只会
// 证明"我以为 ffmpeg 怎么输出"。
const bannerVideoOnly = `
Input #0, mov,mp4,m4a,3gp,3g2,mj2, from 'x.mp4':
  Duration: 00:06:06.00, start: 0.000000, bitrate: 1962 kb/s
  Stream #0:0[0x1](und): Video: h264 (High) (avc1 / 0x31637661), yuv420p(tv, bt709, progressive), 1280x720 [SAR 1:1 DAR 16:9], 1962 kb/s, 30 fps, 30 tbr, 90k tbn (default)
`

const bannerVideoAudio = `
Input #0, mov,mp4,m4a,3gp,3g2,mj2, from 'y.mp4':
  Duration: 00:07:49.80, start: 0.000000, bitrate: 4371 kb/s
  Stream #0:0[0x1](und): Video: h264 (Main) (avc1 / 0x31637661), yuv420p(tv, bt709, progressive), 1920x1080 [SAR 1:1 DAR 16:9], 4240 kb/s, 30 fps, 30 tbr, 90k tbn (default)
  Stream #0:1[0x2](und): Audio: aac (LC) (mp4a / 0x6134706D), 44100 Hz, stereo, fltp, 127 kb/s (default)
`

// 那条 366 秒的 niconico 直播只有一条视频轨，声音整个没了，而程序当没事发生。
// 数轨这件事从这一刻起有测试钉着。
func TestParseProductProbeCountsAudioAndVideo(t *testing.T) {
	silent := parseProductProbe(bannerVideoOnly)
	if !silent.Probed || silent.Height != 720 || silent.Video != 1 || silent.Audio != 0 {
		t.Errorf("无声产物读错： %+v", silent)
	}
	full := parseProductProbe(bannerVideoAudio)
	if !full.Probed || full.Height != 1080 || full.Video != 1 || full.Audio != 1 {
		t.Errorf("正常产物读错： %+v", full)
	}
	empty := parseProductProbe("")
	if empty.Probed {
		t.Error("ffmpeg 什么都没读出来时不许谎称 Probed")
	}
}

// yt-dlp 的格式号不是数字：niconico 生放送给的是 super_high / audio_high。
// 原先的认法只认 .f<数字>，这站的分轨既不会被合并，中间名还会一路留进素材库。
func TestTrackIDPatternAcceptsNonNumericFormatIDs(t *testing.T) {
	video := savedPiece{File: `D:/m/标题 [lv1].fsuper_high.mp4`}
	audio := savedPiece{File: `D:/m/标题 [lv1].faudio_high.mp4`}
	if !looksLikeTracks([]savedPiece{video, audio}) {
		t.Errorf("nico 的两条分轨没被认成分轨：%s", video.File)
	}
	if got := filepath.Base(mergedTarget(video.File)); got != "标题 [lv1].mp4" {
		t.Errorf("合并产物名不对：%q", got)
	}
	// 反向：两段各自完整的成品不许被认成分轨（并起来就是一路两屏的怪文件）
	p1 := savedPiece{File: `D:/m/标题 [lv1]-p1.mp4`}
	p2 := savedPiece{File: `D:/m/标题 [lv1]-p2.mp4`}
	if looksLikeTracks([]savedPiece{p1, p2}) {
		t.Error("两段完整成品被误认成分轨")
	}
}

func TestDropTrackNameOnlyTouchesIntermediateNames(t *testing.T) {
	dir := t.TempDir()
	old := config.Root
	config.SetRoot(dir)
	t.Cleanup(func() { config.SetRoot(old) })

	part := filepath.Join(dir, "节目 [lv9].fsuper_high.mp4")
	if err := os.WriteFile(part, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := dropTrackName(part)
	if err != nil {
		t.Fatalf("改名失败：%v", err)
	}
	if filepath.Base(got) != "节目 [lv9].mp4" {
		t.Errorf("内部格式号没摘掉：%q", got)
	}
	if _, err := os.Stat(part); err == nil {
		t.Error("旧名字还在盘上（改名变成了复制）")
	}
	if _, err := os.Stat(got); err != nil {
		t.Errorf("新名字不在盘上：%v", err)
	}

	// 常规产物（没有 .f…）必须一个字节都不动
	plain := filepath.Join(dir, "节目 [lv8].mp4")
	if err := os.WriteFile(plain, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	same, err := dropTrackName(plain)
	if err != nil || same != plain {
		t.Errorf("常规产物被动了：%q err=%v", same, err)
	}
}

// 名字对不上盘上的文件时，报"不足 64 KB，丢弃"是把人往坑里带（该修的是读取端
// 的编码，不是磁盘）。这一条钉住那句实话。
func TestSalvageReportsUnresolvableNamesHonestly(t *testing.T) {
	dir := tempRoot(t)
	e := newEngine()
	e.tasks["s"] = &Task{ID: "s", Status: "running", Meta: model.Meta{ExternalID: "lv404", Live: true}}
	// 一条来自子进程输出的乱码名（\x81\x60 是 GBK 的字符，盘上必然没有）
	produced := []string{`D:\work\Nagi\media\直播录制\niconico\?ä?Ԥä? [lv404]\?ä?Ԥä?-p1.fsuper_high.mp4`}
	rep := e.salvage("s", config.Defaults(), produced)
	if rep.OK {
		t.Fatalf("没有真片段却回了 OK：%+v", rep)
	}
	if !strings.Contains(rep.Note, "找不到") {
		t.Errorf("note 该说\"这个名字在盘上找不到\"：%q", rep.Note)
	}
	if strings.Contains(rep.Note, "不足 64 KB") {
		t.Errorf("stat 失败被说成了太小，会把人引去清磁盘：%q", rep.Note)
	}
	_ = dir
}

// liveTracksArgs 的适用判据：Meta 说了算（Live + SplitTracks + 带 .m3u8 的
// manifest），fromStart 让路。「再录一段/继续录制」重建的任务全靠这份 Meta。
func TestLiveTracksArgsEligibility(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	s.AutoProxy = false
	e := newEngine()

	mk := func(meta model.Meta) *Task {
		return &Task{ID: "t", URL: "https://live.nicovideo.jp/watch/lv1", Site: "niconico",
			Status: "queued", Meta: meta}
	}
	good := model.Meta{Live: true, SplitTracks: true,
		Manifest: "https://dcdn.example/multivariant/variant.m3u8?tok=1", ExternalID: "lv1", Title: "节目"}

	cases := []struct {
		name string
		t    *Task
		want bool
	}{
		{"全齐", mk(good), true},
		{"不是直播", mk(func() model.Meta { m := good; m.Live = false; return m }()), false},
		{"没标分轨", mk(func() model.Meta { m := good; m.SplitTracks = false; return m }()), false},
		{"没有清单地址", mk(func() model.Meta { m := good; m.Manifest = ""; return m }()), false},
		{"清单不是 m3u8（DASH）", mk(func() model.Meta {
			m := good
			m.Manifest = "https://dcdn.example/manifest.mpd"
			return m
		}()), false},
	}
	for _, c := range cases {
		e.mu.Lock()
		e.tasks[c.t.ID] = c.t
		e.mu.Unlock()
		if got := e.liveTracksArgs(c.t.ID, s, false) != nil; got != c.want {
			t.Errorf("%s：适用=%v 要 %v", c.name, got, c.want)
		}
	}
	// fromStart 让路：这条通路从"现在"录，不许冒充能回到开播。
	e.mu.Lock()
	e.tasks["t"] = mk(good)
	e.mu.Unlock()
	if e.liveTracksArgs("t", s, true) != nil {
		t.Error("fromStart 时该让路给 --live-from-start 的老路")
	}

	// 形状：输出落在条目夹里带片号的 .part，白名单带 crypto/httpproxy，两条 -map。
	e.mu.Lock()
	e.tasks["t"] = mk(good)
	e.mu.Unlock()
	args := e.liveTracksArgs("t", s, false)
	if args == nil {
		t.Fatal("该适用却回了 nil")
	}
	joined := strings.Join(args, "\x00")
	for _, frag := range []string{
		"-protocol_whitelist\x00file,http,https,tcp,tls,crypto,httpproxy",
		"-map\x000:v:0?", "-map\x000:a:0?",
		`-f\x00mpegts`,
	} {
		if !strings.Contains(joined, strings.ReplaceAll(frag, `\x00`, "\x00")) {
			t.Errorf("参数里缺 %q：%v", frag, args)
		}
	}
	if !strings.HasSuffix(args[len(args)-1], "-p1.mp4.part") {
		t.Errorf("输出该是条目夹里的 -p1.mp4.part，实际 %s", args[len(args)-1])
	}
	if !strings.Contains(args[len(args)-1], "[lv1]") {
		t.Errorf("输出路径里没有 [id] 条目夹：%s", args[len(args)-1])
	}
}

// 「仅音频」的让路豁免按**内容**收窄：只有 X Space（任务 URL 含 /i/spaces/）
// 才在 audio 预设下仍走这条通路 —— 它的清单本来就只有音频轨，让路会退回
// 打不通的 yt-dlp 老路。X 的视频直播（/i/broadcasts/）真有画面轨，照样让路，
// 否则「仅音频」会被连画面一起录（16 轮 W2）。
func TestLiveTracksArgsAudioExemptionIsContentScoped(t *testing.T) {
	tempRoot(t)
	s := config.Defaults()
	s.AutoProxy = false
	e := newEngine()

	mk := func(url string) *Task {
		return &Task{ID: "t", URL: url, Site: "twitter", Status: "queued",
			Preset: "audio",
			Meta: model.Meta{Live: true, SplitTracks: true,
				Manifest:   "https://prod-fastly-p.video.pscp.tv/Transcoding/v1/hls/audio-space/playlist.m3u8?type=replay",
				ExternalID: "1mdrEyrzjRKokb", Title: "Space"}}
	}
	for _, c := range []struct {
		name string
		url  string
		want bool
	}{
		{"space 页豁免让路", "https://x.com/i/spaces/1mdrEyrzjRKokb?s=20", true},
		{"X 视频直播不豁免", "https://x.com/i/broadcasts/1yNGaLjWlQKGx", false},
	} {
		task := mk(c.url)
		e.mu.Lock()
		e.tasks[task.ID] = task
		e.mu.Unlock()
		if got := e.liveTracksArgs(task.ID, s, false) != nil; got != c.want {
			t.Errorf("%s：适用=%v 要 %v", c.name, got, c.want)
		}
	}
}

// 11-17 实锤：handoff「发给 nagi 下载」拿回 ffmpeg 的 Server returned 403 ——
// 分离轨那条通路原先只带 UA，缺 Referer/Cookie，而 CDN 直链要校验它们（浏览器
// 能下、我们 403 就差在这）。钉住 Referer 一定随 -headers 带出去。
func TestHandoffPairCarriesReferer(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	const page = "https://www.bilibili.com/video/BV1HyKG6pEK4/"
	e.tasks["h"] = &Task{
		ID: "h", Status: "queued", Site: "bilibili",
		URL: "https://cdn.example.com/video.m4s?sig=abc",
		Meta: model.Meta{
			Title: "测试", ExternalID: "BV1HyKG6pEK4",
			HandoffAudio: "https://cdn.example.com/audio.m4s?sig=abc",
			SourceURL:    page,
		},
	}
	args := e.handoffPairArgs("h", config.Defaults())
	if args == nil {
		t.Fatal("应产出 handoff 分离轨命令")
	}
	joined := strings.Join(args, "\n")
	if !strings.Contains(joined, "Referer: "+page) {
		t.Errorf("-headers 缺 Referer（CDN 会 403）：%s", joined)
	}
	if !strings.Contains(joined, "User-Agent: ") {
		t.Errorf("-headers 缺 UA：%s", joined)
	}
}

// headerLines 与此前两处内联组装逐字节等价（去重时的等价性合同）。
func TestHeaderLinesMatchesLegacyAssembly(t *testing.T) {
	tempRoot(t)
	for _, site := range []string{"bilibili", "youtube", "twitter"} {
		for _, page := range []string{"", "https://example.com/watch?v=1"} {
			want := []string{"User-Agent: " + recorderUA(site)}
			if page != "" {
				want = append(want, "Referer: "+page)
			}
			if c := cookies.Header(site, page); c != "" {
				want = append(want, "Cookie: "+c)
			}
			got := headerLines(site, page)
			if strings.Join(got, "\r\n") != strings.Join(want, "\r\n") {
				t.Errorf("headerLines(%q,%q) 与既有组装形态不一致：got %v want %v", site, page, got, want)
			}
		}
	}
}
