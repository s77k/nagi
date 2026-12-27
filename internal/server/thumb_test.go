package server

import (
	"os"
	"strings"
	"testing"
)

// `/api/thumb?url=` 的白名单是这道接口**唯一**的闸门：地址由前端给，但**取的人是本机服务**，
// 放行就等于允许"让本机去连任意地址"。所以后缀匹配必须只认"点分隔的一级"。
func TestThumbAllowedMatchesOnlyRealHosts(t *testing.T) {
	yes := []string{
		"https://i.ytimg.com/vi/abc/maxresdefault.jpg",
		"https://ytimg.googleusercontent.com/vi/abc/hqdefault.jpg",
		"https://pbs.twimg.com/media/abc.jpg",
		"https://static.hdslb.com/images/x.gif",
		"https://p3.douyinpic.com/img/abc.jpeg",
		"https://cdn-generated.seiga.nicovideo.jp/thumb/watch/lv351628819",
		"https://seiga.nicovideo.jp/thumb/watch/lv1",
		"https://listing-thumbnail.live.nicovideo.jp/lv1",
		"http://sb.biliimg.com/bfs/foo.jpg",
	}
	no := []string{
		"https://evil.com/?u=nimg.jp",
		"https://nimg.jp.evil.com/a.jpg", // 把白名单词放进子域里也不行
		"https://notnimg.jp/a.jpg",       // 少一个点就不是它的子域
		"https://seiga.nicovideo.jp.evil.jp/x",
		"ftp://i.ytimg.com/a.jpg", // 只放 http/https
		"//i.ytimg.com/a.jpg",     // 没协议
		"https://",                // 光有协议
		"",
	}
	for _, u := range yes {
		if !thumbAllowed(u) {
			t.Errorf("该放行的被拒：%s", u)
		}
	}
	for _, u := range no {
		if thumbAllowed(u) {
			t.Errorf("该拦的放行了：%s", u)
		}
	}
}

// 12-11 复审：封面（downloadThumb）与图片落盘（fetchPicture）必须按同一个
// 目标选出口。以前封面用 proxy.ForSettings（全局出口）、落盘用 ytdlp.Resolved，
// 境内 CDN 直连 / 出口自带绕过表命中时，同一张图会分属两条线路。
// 这是文本契约：proxy.ClientFor 不是接缝，直接换桩验不到真实调用。
func TestThumbAndPictureShareResolvedEgress(t *testing.T) {
	for _, f := range []string{"cover_thumb.go", "images.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("读不到 %s：%v", f, err)
		}
		if !strings.Contains(string(b), "ytdlp.Resolved(s.Settings(), raw)") {
			t.Errorf("%s 没按目标选出口，封面与落盘会分属两条线路", f)
		}
	}
	// 锚点搬走 / 文件读不到时**不能静默跳过**：否则「不许用 proxy.ForSettings」
	// 这条检查会无声失效，正是本轮要消除的形状。
	b, err := os.ReadFile("cover_thumb.go")
	if err != nil {
		t.Fatalf("读不到 cover_thumb.go：%v", err)
	}
	fn := string(b)
	i := strings.Index(fn, "func (s *Server) downloadThumb")
	if i < 0 {
		t.Fatal("cover_thumb.go 里找不到 downloadThumb 锚点，出口一致性检查会静默失效")
	}
	fn = fn[i:]
	if j := strings.Index(fn, "\nfunc "); j >= 0 {
		fn = fn[:j]
	}
	for _, ln := range strings.Split(fn, "\n") {
		line := strings.TrimSpace(ln)
		if strings.HasPrefix(line, "//") {
			continue // 注释里会写旧实现的名字，只看真代码
		}
		if strings.Contains(line, "proxy.ForSettings") {
			t.Error("downloadThumb 仍用全局出口，不按目标分流")
		}
	}
}
