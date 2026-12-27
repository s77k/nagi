package engine

import (
	"testing"

	"nagi/internal/config"
	"nagi/internal/errorsx"
	"nagi/internal/model"
)

func liveSplitTask(e *Engine) {
	e.tasks["split"] = &Task{ID: "split", Site: "niconico", Preset: "best",
		URL: "https://live.nicovideo.jp/watch/lv1",
		Meta: model.Meta{Live: true, SplitTracks: true, Title: "节目", ExternalID: "lv1",
			Manifest: "https://livedelivery.example/master.m3u8?sig=1"}}
}

// 「仅音频」是用户明确的指令，不能让第二条录制通路（固定两轨）把它吃掉。
func TestLiveTracksYieldsToAudioOnlyPreset(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	liveSplitTask(e)
	if args := e.liveTracksArgs("split", config.Defaults(), false); len(args) == 0 {
		t.Fatal("best 档位却没走分轨通路，测试前提不成立")
	}
	e.tasks["split"].Preset = "audio"
	if args := e.liveTracksArgs("split", config.Defaults(), false); args != nil {
		t.Errorf("选了仅音频还走两轨通路：%v", args)
	}
	// 反向：一旦要从头录，这条通路本来就让路
	e.tasks["split"].Preset = "best"
	if args := e.liveTracksArgs("split", config.Defaults(), true); args != nil {
		t.Errorf("从开头录制不该走这条通路：%v", args)
	}
}

// 分轨直播的通路名要落进任务（出处记录跟着它写 tool），不然素材库会谎称走了 yt-dlp。
func TestLiveTracksStampsItsOwnVia(t *testing.T) {
	tempRoot(t)
	e := newEngine()
	liveSplitTask(e)
	// 只跑「装参数 + 记 Via」这一段：真起 ffmpeg 会在这一步失败，但 Via 已经写进去了。
	_, _, _, _ = e.runLiveTracks("split", config.Defaults(), []string{"", "-i", "x.m3u8", "out.part"})
	if got := e.tasks["split"].Via; got != "ffmpeg-live" {
		t.Errorf("Via=%q，出处记录会谎称 yt-dlp", got)
	}
}

func TestProgressKeyValueLinesStayOutOfTheLog(t *testing.T) {
	for _, line := range []string{
		"out_time_us=12345678", "out_time_ms=12345678", "out_time=00:00:12.345678",
		"bitrate= 1962.4kbits/s", "total_size=14680064", "speed=1.01x",
		"dup_frames=0", "drop_frames=0", "progress=continue", "stream_0_0_q=0.0",
	} {
		if !isProgressKV(line) {
			t.Errorf("进度行被当成日志留下了：%q", line)
		}
	}
	// 这些必须留下 —— 尤其 frame= 不在白名单里：宁可漏收一行噪音，也不能把
	// 「以后 ffmpeg 真的打了一行正常日志」误吞掉。
	for _, line := range []string{
		"[download] Destination: a.mp4", "Error while decoding stream #0:0",
		"frame=  100 fps= 25 q=28.0 size=     256kB", "标题 [lv1].mp4：不足 64 KB，丢弃",
	} {
		if isProgressKV(line) {
			t.Errorf("正常日志被吞了：%q", line)
		}
	}
}

// 分轨直播那条通路失败时自己发的那句话得赢过同一次失败里 ffmpeg 的 403：
// 若被认成 forbidden，就会白起一次浏览器通道（同一个出口，照样 403）。
func TestManifestStaleMessageWinsOverEmbedded403(t *testing.T) {
	blob := "[https @ 0x1] HTTP error 403 Forbidden\n" +
		"分轨直播的清单打不开（签名过期，或没带该站登录态）"
	if code, _, _ := errorsx.Classify(blob); code != "manifest_stale" {
		t.Fatalf("整段被判成 %q —— 会被当成 forbidden 去起浏览器通道", code)
	}
	if fallbackCodes["manifest_stale"] {
		t.Error("manifest_stale 进了降级白名单")
	}
}

// ffmpeg 直下流地址的 403（签名过期 / 没带登录态）换浏览器走的是同一个出口，
// 解决不了 —— 绝不能进降级白名单白起一次 Chrome。与 manifest_stale 同理。
func TestStream403NotInFallbackWhitelist(t *testing.T) {
	if fallbackCodes["stream_403"] {
		t.Error("stream_403 进了降级白名单：同一出口换浏览器照样 403")
	}
}
