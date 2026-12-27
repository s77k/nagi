package douyin

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// fixture 是真实直播间页面的一段（2026-11-01 抓取，主播「由纪kanaiyuu」正在播）。
// ⚠ 里面的流地址带 expire/sign 参数，早就过期了 —— 这个测试只验证**解析**，
// 不真去拉流，所以过期不影响。
func loadFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/room_live.htmlfrag")
	if err != nil {
		t.Fatalf("读 fixture：%v", err)
	}
	return string(b)
}

// TestParseRoomPageLive 钉住 HTML 路的解析：在播、主播名、四档地址与排序。
// 这条最重要 —— 它是抖音目前唯一走得通的路（接口路的签名过不了验证）。
func TestParseRoomPageLive(t *testing.T) {
	info, err := parseRoomPage([]byte(loadFixture(t)), "209090914428")
	if err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if !info.IsLive {
		t.Fatal("这个样本是正在播的直播间，IsLive 应为 true")
	}
	if info.Anchor == "" {
		t.Error("没解析出主播名")
	}
	if len(info.Streams) < 2 {
		t.Fatalf("档位太少（%d）：页面里应当有好几档 HLS", len(info.Streams))
	}
	// 排序：画质从高到低。第一档必须是 FULL_HD1（URL 里是 _or4，即原画）。
	// ⚠ 这条钉的是 qualityRank 必须同时覆盖"页面那套命名" —— 只写接口版的
	// ORIGIN/OD/BD… 会让 FULL_HD1 因为"表里没有"掉到最后。
	if got := info.Streams[0].Quality; got != "FULL_HD1" && got != "ORIGIN" {
		t.Errorf("第一档应是最高画质 FULL_HD1/ORIGIN，实际 %q（全部：", got)
		for _, s := range info.Streams {
			t.Logf("    %s", s.Quality)
		}
		t.Errorf("）")
	}
	for _, s := range info.Streams {
		if s.URL == "" {
			t.Errorf("%s 档没有地址", s.Quality)
		}
	}
	t.Logf("拿到 %d 档：", len(info.Streams))
	for _, s := range info.Streams {
		t.Logf("  %-9s %s", s.Quality, s.Protocol)
	}
}

// TestExtractEscapedObjectSkipsBracesInStrings 钉住括号配对要跳过字符串内部
// 的花括号 —— 房间数据里 title/URL 都可能带 { }，不跳过就会提前截断。
// 函数的契约是返回**反转义后的** JSON，want 也得是反转义形态。
func TestExtractEscapedObjectSkipsBracesInStrings(t *testing.T) {
	// 键名后面紧跟一个含 { } 的字符串，再是真正的值对象
	text := `{\"other\":1},\"roomStore\":{\"a\":\"x{y}z\",\"b\":{\"c\":2}}`
	got := extractEscapedObject(text, "roomStore")
	if got == "" {
		t.Fatal("没抠出来")
	}
	want := `{"a":"x{y}z","b":{"c":2}}`
	if got != want {
		t.Errorf("抠错了：\n got  %s\n want %s", got, want)
	}
}

// 串里带着**不成对**的 { 也得抽完整：老实现按深度计数，串内一个孤零零的 {
// 会把深度垫高，闭合判断就永远差一层（或者提前吃进 RSC 的收尾杂讯）。
// 新实现是字符串感知的，串内花括号一概不算结构。
func TestExtractEscapedObjectSurvivesUnbalancedBraceInString(t *testing.T) {
	text := `{\"other\":1},\"roomStore\":{\"roomInfo\":{\"room\":{\"title\":\"直{x{yz播\"},\"anchor\":{\"nickname\":\"小明\"}}}}` +
		`}]")` // RSC 流式载荷的收尾杂讯，不许被带进结果
	got := extractEscapedObject(text, "roomStore")
	if got == "" {
		t.Fatal("没抠出来")
	}
	var probe struct {
		RoomInfo struct {
			Room struct {
				Title string `json:"title"`
			} `json:"room"`
			Anchor struct {
				Nickname string `json:"nickname"`
			} `json:"anchor"`
		} `json:"roomInfo"`
	}
	if err := json.Unmarshal([]byte(got), &probe); err != nil {
		t.Fatalf("抽出的对象不是完整 JSON（不成对的 { 把边界吃错了）：%v\n got %s", err, got)
	}
	if probe.RoomInfo.Room.Title != "直{x{yz播" || probe.RoomInfo.Anchor.Nickname != "小明" {
		t.Errorf("抽错了：title=%q anchor=%q", probe.RoomInfo.Room.Title, probe.RoomInfo.Anchor.Nickname)
	}
	if strings.Contains(got, `]`) || strings.Contains(got, `")`) {
		t.Errorf("RSC 收尾杂讯混进了结果：%s", got)
	}
}

// 标题里带引号（页面转义域里写作 \\\"）也要能解析：反转义恰好一次，剩下的
// \" 是标准 JSON 的字符串内转义，交给 encoding/json 处理。
func TestParseRoomPageTitleWithEscapedQuote(t *testing.T) {
	page := []byte(`self.__pace_f.push([1,"2:[\"$\",\"$L3\",null,{\"other\":1,\"roomStore\":{\"roomInfo\":{\"room\":{\"status\":2,` +
		`\"title\":\"说\\\"好\\\"\",\"stream_url\":null,\"web_stream_url\":\"http://pull.example.com/stage/stream.flv?sign=1\"},` +
		`\"anchor\":{\"nickname\":\"小明\"}}}"]})`)
	info, err := parseRoomPage(page, "7703163577150360371")
	if err != nil {
		t.Fatalf("标题带 \\\" 的房间数据解析失败：%v", err)
	}
	if info.Title != `说"好"` {
		t.Errorf("标题反转义不对：%q", info.Title)
	}
	if !info.IsLive || len(info.Streams) != 1 || info.Streams[0].URL != "http://pull.example.com/stage/stream.flv?sign=1" {
		t.Errorf("兜底地址没接上：%v %+v", info.IsLive, info.Streams)
	}
}

// 端到端：不成对的 { 出现在真实页面形态里（含转义引号）也能一路走到 unmarshal 成功。
func TestParseRoomPageSurvivesUnbalancedBraceInTitle(t *testing.T) {
	page := []byte(`self.__pace_f.push([1,"2:[\"$\",\"$L3\",null,{\"other\":1,\"roomStore\":{\"roomInfo\":{\"room\":{\"status\":2,` +
		`\"title\":\"直{x{yz播\",\"stream_url\":null,\"web_stream_url\":\"http://pull.example.com/stage/stream.flv?sign=1\"},` +
		`\"anchor\":{\"nickname\":\"小明\"}}}"]})`)
	info, err := parseRoomPage(page, "7703163577150360371")
	if err != nil {
		t.Fatalf("不成对的 { 把解析打断了：%v", err)
	}
	if info.Title != "直{x{yz播" {
		t.Errorf("标题没抽对：%q", info.Title)
	}
	if !info.IsLive || info.Anchor != "小明" {
		t.Errorf("房间状态没解析对：%v %q", info.IsLive, info.Anchor)
	}
}
