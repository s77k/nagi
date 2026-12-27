package engine

import (
	"encoding/json"
	"log"
	"os"

	"nagi/internal/config"
	"nagi/internal/textutil"
)

func (e *Engine) provenance(id, dest string) {
	e.mu.Lock()
	t := e.tasks[id]
	rec := map[string]any{}
	live := false
	if t != nil {
		live = t.Meta.Live
		var size any
		if st, err := os.Stat(dest); err == nil {
			size = st.Size()
		}
		rec = map[string]any{
			"task_id": id, "recorded_at": nowS(), "output": dest, "bytes": size,
			"selector": t.Selector, "via": textutil.FirstNonEmpty(t.Via, "yt-dlp"),
			"tool": "yt-dlp", "source": t.URL,
			"title": t.Meta.Title, "creator": t.Meta.Creator, "platform": t.Meta.Platform,
			"duration": t.Meta.Duration, "duration_sec": t.Meta.DurationSec,
			"published": t.Meta.Published, "source_url": t.Meta.SourceURL,
			"external_id": t.Meta.ExternalID, "thumbnail": t.Meta.Thumbnail,
			"verified": t.Verified, "verify_delta": t.VerifyDelta,
			"verify_note": t.VerifyNote, "window": t.Meta.Window,
		}
		// tool 说的是"这条片子实际怎么录下来的"，不是猜的 —— via 由录制通路自己写。
		// 原先无条件写 yt-dlp，分轨直播那条 ffmpeg 通路会被记成走 yt-dlp（10-30 补）。
		switch t.Via {
		case "browser":
			rec["tool"] = "browser-channel+ffmpeg"
		case "ffmpeg-live":
			rec["tool"] = "ffmpeg-live-hls"
		}
	}
	e.mu.Unlock()
	if len(rec) == 0 {
		return
	}
	// 画质从成品里实测，不用 yt-dlp 的选择器串 —— 素材库要显示的是
	// 「1080p60」这种看得懂的东西，而不是 "bv*[height<=1080]+ba"。
	if out, ok := rec["output"].(string); ok && out != "" {
		exe := config.FfmpegExe(e.settings())
		cover, _ := rec["thumbnail"].(string)
		expectDur, _ := rec["duration_sec"].(float64)
		pr := probeProduct(exe, out)
		h, fps, probed := pr.Height, pr.FPS, pr.Probed
		// 「读得出来却没有画面尺寸」= 这场流里只有音轨（电台类的常态，§16.2）。
		// 拿解析时记下的节目封面铺一条 1 fps 静帧轨，音频原样 copy 不重编码 ——
		// 用户口径：哪怕只有一帧，也要从头发到尾。拿不到封面就不动文件，只记日志。
		if probed && h == 0 && cover != "" {
			if attachStillFrame(exe, out, cover, expectDur, e.settings()) {
				rec["still_frame"] = true
				if st, err := os.Stat(out); err == nil {
					rec["bytes"] = st.Size()
				}
				pr = probeProduct(exe, out)
				h, fps, probed = pr.Height, pr.FPS, pr.Probed
			}
		}
		// 反过来那条更要命：有画面没声音。niconico 生放送这类把画面和声音拆成两条
		// 流，直播中的视频轨永远下不完，中途「结束并保存」就只拿到无声的那一半
		// （10-30 实测 lv351698550：366 秒、只有一条 h264 轨）。这种产物对声优节目
		// 等于废掉，绝不许静默交付 —— 实测到过就写进记录，卡片上明说。
		if probed && pr.Video > 0 && pr.Audio == 0 {
			rec["no_audio"] = true
		}
		// 反方向也要说：只有声音、又没能补上静帧（§5.12 承诺过"没有封面要明说"）。
		if probed && pr.Video == 0 && pr.Audio > 0 {
			rec["audio_only"] = true
		}
		// 两条轨都在、但长度不一样：容器时长只等于最长那条，差出来的那截只有声音
		// 或只有画面 —— 播放器里就是"音画不同步"。10-30 实测一条 trial 流交付了
		// 6 秒画面 + 18 秒声音，卡片上一声不响。差 1.5 秒以内当编码抖动，不报。
		// 只在直播上量：这两次探测各起一个 ffmpeg，点播的成品几乎不会两条轨不等长，
		// 不值得为每个下载都多付两次（§12 #110 的代价说明）。
		if live && probed && pr.Video > 0 && pr.Audio > 0 {
			v, a := trackSeconds(exe, out, "0:v:0"), trackSeconds(exe, out, "0:a:0")
			if v > 0 && a > 0 {
				if gap := v - a; gap > 1.5 || gap < -1.5 {
					rec["av_gap_sec"] = round1(gap)
				}
			}
		}
		if probed {
			// 读出来了就把"实测过"这件事告诉前端：没有画面尺寸时 quality 留空，
			// 让卡片只显示时长与大小，而不是退回显示请求时的档位串 —— 档位是
			// "我想要什么"，不是"文件里有什么"。（10-29 定：电台类节目也按视频
			// 对待，不再单独标「纯音频」。）
			rec["quality_probed"] = true
			if h > 0 {
				rec["height"], rec["fps"] = h, fps
				rec["quality"] = qualityLabel(h, fps)
			}
		}
	}
	// 落盘前把成品路径换成**相对项目根**的形式（上面的实测用的是绝对路径，那样
	// 才不用管进程的工作目录在哪）。整个文件夹改名、换盘搬走以后，素材库还认得
	// 跟着一起搬走的那个文件；绝对路径做不到这件事。项目外的输出目录原样存绝对。
	rec["output"] = config.StorePath(dest)
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	// 出处记录只有一份，写一半等于这条素材的来源永久丢了；
	// WriteFileAtomic 顺带把目录建出来。写失败不能静默——素材会在库里隐身。
	if err := config.WriteFileAtomic(config.ProvenanceFile(id), raw, 0o644); err != nil {
		log.Printf("出处记录写失败 %s：%v（素材还在盘上，重跑一次对账可补登记）", id, err)
	}
}
