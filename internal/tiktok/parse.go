package tiktok

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// sigiStateRE 抠的是页面里那块内联 JSON。TikTok 把整房间的初始状态塞在
// <script id="SIGI_STATE"> 里，参考项目的整套取流就建立在这一条正则上。
var sigiStateRE = regexp.MustCompile(`(?s)<script id="SIGI_STATE" type="application/json">(.*?)</script>`)

// extractState 取出第一块 SIGI_STATE 的正文。页面上有多块也只认第一块 —— 多余的内联
// JSON 不是我们要的那一张。
func extractState(page string) ([]byte, bool) {
	m := sigiStateRE.FindStringSubmatch(page)
	if len(m) < 2 {
		return nil, false
	}
	return []byte(m[1]), true
}

// sigiState 只声明要用到的那几条路径，其余一概忽略：页面结构随时会加字段，
// 全量声明等于给自己埋雷。
type sigiState struct {
	LiveRoom struct {
		LiveRoomUserInfo struct {
			User struct {
				Status   int    `json:"status"`
				Nickname string `json:"nickname"`
				UniqueID string `json:"uniqueId"`
			} `json:"user"`
			LiveRoom struct {
				Title      string `json:"title"`
				StreamData struct {
					PullData struct {
						StreamData string `json:"stream_data"`
					} `json:"pull_data"`
				} `json:"streamData"`
			} `json:"liveRoom"`
		} `json:"liveRoomUserInfo"`
	} `json:"LiveRoom"`
}

// streamPayload 是 pull_data.stream_data 二次解码后的样子：每个 key 是一档画质。
type streamPayload struct {
	Data map[string]struct {
		Main struct {
			FLV       string `json:"flv"`
			HLS       string `json:"hls"`
			SDKParams string `json:"sdk_params"`
		} `json:"main"`
	} `json:"data"`
}

// sdkParams 是第三次要解的那层。vbitrate 用 json.Number 是因为它有时候是数字、
// 有时候是带引号的数字，写成 int 会在后者上整档崩掉。
type sdkParams struct {
	VBitrate   json.Number `json:"vbitrate"`
	Resolution string      `json:"resolution"`
	VCodec     string      `json:"VCodec"`
}

// parseRoom 把 SIGI_STATE 解成 LiveInfo。
func parseRoom(state []byte) (*LiveInfo, error) {
	var root sigiState
	if err := json.Unmarshal(state, &root); err != nil {
		return nil, fmt.Errorf("%w：直播间页面的数据格式变了，当前版本读不出来，请升级本程序", ErrUnreachable)
	}
	user := root.LiveRoom.LiveRoomUserInfo.User
	live := root.LiveRoom.LiveRoomUserInfo.LiveRoom
	if user.Nickname == "" && user.UniqueID == "" && live.StreamData.PullData.StreamData == "" {
		// 完全空壳 = 页面不是直播间那一版（频道主页、被跳去的落地页），不必惊慌报错，
		// 但也不能当成"没在播" —— 那会让人一直等下去。
		return nil, fmt.Errorf("%w：这一页里没有直播间信息，重新复制一次直播间链接试试", ErrUnreachable)
	}
	info := &LiveInfo{Anchor: anchorName(user.Nickname, user.UniqueID), Title: strings.TrimSpace(live.Title)}
	// status == 2 是参考项目里"正在播"的那一位，其余（4 等）都算没在播。
	if user.Status != 2 {
		return info, nil
	}
	info.IsLive = true
	raw := live.StreamData.PullData.StreamData
	if raw == "" {
		return info, fmt.Errorf("%w：直播已经开了，但页面里没有给流地址 —— 可能是风控或刚开播还没就绪，稍等几秒重试一次", ErrUnreachable)
	}
	var payload streamPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return info, fmt.Errorf("%w：流地址那段数据的格式变了（%v）—— 升级本程序", ErrUnreachable, err)
	}
	info.Streams = buildStreams(payload)
	if len(info.Streams) == 0 {
		return info, fmt.Errorf("%w：页面给了 %d 个画质档位，但没有一档能解出地址 —— 升级本程序，或换一次 cookie 重试",
			ErrUnreachable, len(payload.Data))
	}
	return info, nil
}

// anchorName 拼成 "昵称-uniqueId"，与参考项目一致：文件名里带得动这两个信息。
func anchorName(nickname, uniqueID string) string {
	nickname, uniqueID = strings.TrimSpace(nickname), strings.TrimSpace(uniqueID)
	switch {
	case nickname != "" && uniqueID != "":
		return nickname + "-" + uniqueID
	case nickname != "":
		return nickname
	default:
		return uniqueID
	}
}

// buildStreams 逐个画质档位解出那条能用的地址，再按画质降序排好。
func buildStreams(payload streamPayload) []Stream {
	type candidate struct {
		Stream
		width, height int
	}
	cands := make([]candidate, 0, len(payload.Data))
	for quality, tier := range payload.Data {
		// 一个档位通常同时给 flv 与 hls。优先 hls：它是分段清单，ffmpeg 拉流时
		// 断一下能续；flv 是长连接，一断就得整段重录。只在没有 hls 时才退回 flv。
		rawURL, protocol := "", ""
		switch {
		case tier.Main.HLS != "":
			rawURL, protocol = tier.Main.HLS, "hls"
		case tier.Main.FLV != "":
			rawURL, protocol = tier.Main.FLV, "flv"
		default:
			continue
		}
		var p sdkParams
		// sdk_params 解不动就把这一档丢掉，不要连带毁掉整张表。
		if tier.Main.SDKParams == "" || json.Unmarshal([]byte(tier.Main.SDKParams), &p) != nil {
			p = sdkParams{}
		}
		codec := strings.TrimSpace(p.VCodec)
		resolution := strings.TrimSpace(p.Resolution)
		width, height := dimensions(resolution)
		cands = append(cands, candidate{
			Stream: Stream{
				Quality:    quality,
				URL:        appendCodec(rawURL, codec),
				Codec:      codec,
				Protocol:   protocol,
				Bitrate:    bitrateOf(p.VBitrate),
				Resolution: resolution,
			},
			width: width, height: height,
		})
	}
	// 排序口径照搬参考项目：先码率降序，同码率时按宽、再按高降序。
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.Bitrate != b.Bitrate {
			return a.Bitrate > b.Bitrate
		}
		if a.width != b.width {
			return a.width > b.width
		}
		return a.height > b.height
	})
	out := make([]Stream, 0, len(cands))
	for _, c := range cands {
		out = append(out, c.Stream)
	}
	return out
}

// appendCodec 给流地址补上 codec 参数。参考项目的规则原样照搬：以 .flv / .m3u8
// 结尾的地址没有 query，要用 ?；其余已经有 query，用 &。
//
// codec 为空时不补：拼出 "…&codec=" 这种空参数反而可能被服务端判为无效请求，
// 还不如维持原地址。
func appendCodec(rawURL, codec string) string {
	if codec == "" {
		return rawURL
	}
	sep := "&codec="
	if strings.HasSuffix(rawURL, ".flv") || strings.HasSuffix(rawURL, ".m3u8") {
		sep = "?codec="
	}
	return rawURL + sep + codec
}

func bitrateOf(n json.Number) int {
	if v, err := n.Int64(); err == nil {
		return int(v)
	}
	if f, err := n.Float64(); err == nil {
		return int(f)
	}
	return 0
}

// dimensions 拆 "1920x1080"。拆不出来就当 0：参考项目会把解析不出分辨率的档位直接
// 丢掉，那样遇到非标准写法会整档全丢；保留下来至少还有地址可用，排序时排在后面。
func dimensions(resolution string) (int, int) {
	w, h, ok := strings.Cut(strings.ToLower(resolution), "x")
	if !ok {
		return 0, 0
	}
	width, err1 := strconv.Atoi(strings.TrimSpace(w))
	height, err2 := strconv.Atoi(strings.TrimSpace(h))
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return width, height
}
