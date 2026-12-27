// Package model holds the JSON shapes shared by the HTTP API, the probe layer
// and the download engine. Keep the field names identical to the Python
// implementation — the frontend is reused as-is.
package model

import (
	"bytes"
	"encoding/json"
)

// Window describes the niconico replay-window verdict.
type Window struct {
	Checked     bool    `json:"checked"`
	Complete    *bool   `json:"complete"`
	Note        string  `json:"note"`
	DurationSec float64 `json:"duration_sec,omitempty"`
	// 以下是 10-29 加的逐流实测判据 —— 「从头录制」这颗按钮按 `Rewind` 决定出不出，
	// 不再只看站点能力表（表只说"这类站支持回溯"，没说"这条流还够得着开播"）。
	Seq    int    `json:"seq,omitempty"`    // 第一个分片的序号 = 已经滚出窗口的分片数
	Rewind string `json:"rewind,omitempty"` // yes / no / ""（没证据）
}

// Format is one row of the format table shown in the preview card.
type Format struct {
	FormatID string `json:"format_id"`
	Label    string `json:"label"`
	Detail   string `json:"detail"`
	Height   int    `json:"height"`
	Kind     string `json:"kind"`
	VCodec   string `json:"-"`
	Size     string `json:"size"`
	HasDRM   bool   `json:"-"`
}

// Hint is one actionable quality/availability hint.
type Hint struct {
	Code   string `json:"code"`
	Text   string `json:"text"`
	Advice string `json:"advice"`
	Action string `json:"action"`
}

// CookieStats mirrors cookies.Stats without importing it (avoid cycles).
type CookieStats struct {
	Site    string   `json:"site"`
	Exists  bool     `json:"exists"`
	Entries int      `json:"entries"`
	AgeDays *float64 `json:"age_days"`
}

// Pair keeps preset order stable in JSON (a plain map would be sorted by Go).
type Pair struct {
	Key   string
	Label string
}

// OrderedLabels marshals as a JSON object while preserving insertion order.
type OrderedLabels []Pair

func (o OrderedLabels) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, p := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, err := json.Marshal(p.Key)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(p.Label)
		if err != nil {
			return nil, err
		}
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// Preview is the payload the UI renders after a successful probe.
type Preview struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Creator     string  `json:"creator"`
	Platform    string  `json:"platform"`
	WebpageURL  string  `json:"webpage_url"`
	SourceURL   string  `json:"source_url"`
	Duration    string  `json:"duration"`
	DurationSec float64 `json:"duration_sec"`
	Published   string  `json:"published"`
	Thumbnail   string  `json:"thumbnail"`
	IsLive      bool    `json:"is_live"`
	LiveStatus  string  `json:"live_status"`
	// Availability 是 yt-dlp 给的顶层 availability（public / needs_auth /
	// premium_only / subscriber_only / private）。这是目前唯一能证明"这条被挡了"
	// 的证据——档位级 availability 实测在 YouTube 与 B站 全是 null，用不上。
	Availability string `json:"-"`
	// LiveCap is the site's rewind capability: "dvr" (can record from the
	// start), "live" (only from now), "" (no livestream). The UI reads it to
	// decide whether to offer the "from start" button at all.
	LiveCap string `json:"live_cap"`
	// SplitTracks 说这条直播流里**没有一档是画面+声音合在一起的**：画面和声音是
	// 两条独立的流（niconico 生放送就是这样，10-30 实测 lv351698550 给的是
	// super_high 视频 + audio_high 音频）。直播还在播时"先下完视频再下音频"永远
	// 走不到第二步，中途结束只会拿到无声的画面，所以界面上要在入队前就说清楚。
	SplitTracks bool `json:"split_tracks"`
	// Manifest 是分轨直播的 master（multivariant）m3u8 地址。yt-dlp 给 HLS 档位
	// 标的 manifest_url 就是 multivariant 清单本身，画面、声音两族档位共享同一份；
	// 下载侧要不经 yt-dlp 直接录两轨时（§7.1），吃的就是这个地址。
	Manifest      string        `json:"manifest,omitempty"`
	Formats       []Format      `json:"formats"`
	PlaylistCount int           `json:"playlist_count"`
	Window        Window        `json:"window"`
	Presets       OrderedLabels `json:"presets"`
	Cookie        CookieStats   `json:"cookie"`
	Gating        []Hint        `json:"gating"`
	Playlist      bool          `json:"playlist"`
	// PotSkip records that this preview only came through on the PO-token
	// rescue pass. Downloads have to use the same pass, otherwise the rescue
	// succeeds at parse time and then dies on the same bot check.
	PotSkip bool `json:"pot_skip"`
}

// Meta is the subset of preview fields persisted with a task.
type Meta struct {
	Title       string  `json:"title"`
	Creator     string  `json:"creator"`
	Platform    string  `json:"platform"`
	Duration    string  `json:"duration"`
	DurationSec float64 `json:"duration_sec"`
	Published   string  `json:"published"`
	SourceURL   string  `json:"source_url"`
	ExternalID  string  `json:"external_id"`
	Thumbnail   string  `json:"thumbnail,omitempty"`
	// Live carries the preview's is_live verdict down to the task, so the queue
	// can say "录制中" and show elapsed recording time instead of a percentage
	// that will never move.
	Live     bool   `json:"live,omitempty"`
	LiveStat string `json:"live_status,omitempty"`
	// LiveCap is the site's rewind ability: "dvr" can be recorded from the
	// beginning and can resume a broken recording from a watermark, "live" can
	// only capture what is airing right now.
	LiveCap string `json:"live_cap,omitempty"`
	// OutName is a ready-made output stem for tasks whose URL is a raw CDN
	// address rather than a page: the extractor would otherwise derive an id
	// from the whole query string and blow past the path limit. Empty means
	// "use the configured name template".
	OutName string `json:"out_name,omitempty"`
	// SplitTracks 与 Manifest 支撑分轨直播的第二条录制通路（§7.1）：画面与声音
	// 是两条独立 HLS 流时，不经 yt-dlp，直接让 ffmpeg 吃 master（multivariant）
	// 播放列表，一条进程同时收两轨。Manifest 在解析时从档位的 manifest_url 抓下
	// 存进任务，「再录一段/继续录制」因此不需要重新解析。
	SplitTracks bool   `json:"split_tracks,omitempty"`
	Manifest    string `json:"manifest,omitempty"`
	// HandoffAudio 是 handoff 通道交来的"浏览器已授权"音频直出地址（画面地址
	// 就在任务 URL 上）。两条都是裸 https、分离轨，交给 ffmpeg 一条进程同收，
	// 收尾走既有 salvage 链 —— YouTube VOD 的流地址如今全是分离轨。
	HandoffAudio string `json:"handoff_audio,omitempty"`
	Window       Window `json:"window"`
}

// ProbeError is the failure branch of /api/parse.
type ProbeError struct {
	Code   string `json:"code"`
	Error  string `json:"error"`
	Advice string `json:"advice"`
	Raw    string `json:"-"`
	// PotTried says the PO-token rescue pass already ran. The server's
	// parseAdviceByEvidence reads it to choose the advice text (token was
	// minted, YouTube still said no → look at the exit IP). The frontend only
	// sees that finished text, it never reads this field.
	PotTried bool `json:"-"`
	// ResolvedURL is the canonical webpage_url yt-dlp reported in its JSON even
	// when the run still failed (e.g. Instagram /share/ short links expand to
	// /p/<shortcode>/ and then stop with "No video formats found"). Internal
	// only; the server uses it to hand image posts to gallery-dl.
	ResolvedURL string `json:"-"`
}

// ProxyInfo mirrors proxy.Detect's result.
type ProxyInfo struct {
	Source  string `json:"source"`
	Proxy   string `json:"proxy"`
	Checked bool   `json:"checked"`
	Note    string `json:"note"`
	// Egress names what actually carries the traffic: a proxy URL, "direct",
	// "direct:<adapter>" for a TUN/VPN route, or "unknown" when nothing passed.
	Egress string `json:"egress"`
	// VPN is the virtual adapter that was found, empty when there was none.
	VPN string `json:"vpn"`
	// Bypass is the system/environment no-proxy list, only reported when the
	// chosen egress came from those sources.
	Bypass string `json:"bypass"`
	// Probed counts the candidates tried this round, so a slow result can be
	// told apart from a thorough one.
	Probed int `json:"probed"`
	// ElapsedMS is how long the whole probe pass took.
	ElapsedMS int64 `json:"elapsed_ms"`
	// EgressIPs 是"这条通道实测出去的 IP"，按回显域名各一条。同一个手填地址换节点后
	// 字符串不变，所以只有实测值能分清新旧出口；还没测出来时这里是空的。
	EgressIPs []EgressLine `json:"egress_ips,omitempty"`
	// DomesticDirect 说"境内站这次走直连"。判据是**实测直连延迟**，不是"境内/境外"
	// 这个标签 —— 用户在国外时直连未必行，所以只认量出来的数（用户 10-31 定的口径）。
	// 它与境外探测各自独立：代理全灭时境内站照样该能下。
	DomesticDirect bool `json:"-"`
	// DomesticMS 是那次直连探测的实测毫秒数，0 表示没测或没通过。
	DomesticMS int64 `json:"-"`
}

// EgressLine is one IP-echo answer: either IP or Error is set.
type EgressLine struct {
	Label string `json:"label"`
	IP    string `json:"ip,omitempty"`
	Error string `json:"error,omitempty"`
}
