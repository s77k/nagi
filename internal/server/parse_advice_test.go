package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/model"
)

const ytURL = "https://www.youtube.com/watch?v=6ohXFxSPQiU"

// 11-29 全修 P0：以前 no_format / need_login 一律被覆盖成「出口 IP 被拉黑，
// 换住宅 IP」，用户换了 IP 仍然下不了 —— 实测故障在 PO token / JS 求解链路。
// 没有证据时，界面不许再提 IP。
func TestParseAdviceDoesNotBlameIPWithoutEvidence(t *testing.T) {
	cases := []struct {
		name string
		code string
		raw  string
	}{
		{"泛化无格式", "no_format", "ERROR: [youtube] abc: Requested format is not available"},
		{"求解器崩溃", "js_solver_outdated", "WARNING: Signature solving failed"},
		{"只剩图片", "no_media_formats", "WARNING: Only images are available for download"},
		{"缺DataSyncID归成泛化码", "no_format", "WARNING: Missing required Data Sync ID for account\nERROR: Requested format is not available"},
	}
	for _, c := range cases {
		got := parseAdviceByEvidence(c.code, ytURL,
			&model.ProbeError{Code: c.code, Raw: c.raw, PotTried: true}, "errorsx 给的处置")
		if got != "errorsx 给的处置" {
			t.Errorf("%s 不该被 IP 话术覆盖：%q", c.name, got)
		}
		if strings.Contains(got, "住宅 IP") || strings.Contains(got, "机房") {
			t.Errorf("%s 仍把矛头指向 IP：%q", c.name, got)
		}
	}
}

// 只有明确出现人机验证原话、且 PO token 已送过，才允许谈出口；即便如此
// 也要先让人核对实测出口与任务日志，而不是一句「只能换节点」。
func TestParseAdviceBotWallNeedsRealEvidence(t *testing.T) {
	fail := &model.ProbeError{Code: "need_login", PotTried: true,
		Raw: "ERROR: [youtube] abc: Sign in to confirm you're not a bot"}
	got := parseAdviceByEvidence("need_login", ytURL, fail, "原始处置")
	if !strings.Contains(got, "实测出口") || !strings.Contains(got, "排除") {
		t.Errorf("真撞墙也要先核对出口与日志：%q", got)
	}
	if strings.Contains(got, "换住宅 IP") || strings.Contains(got, "被拉黑的是出口 IP") {
		t.Errorf("不该恢复旧的无条件断言：%q", got)
	}
	// 同样的码，Raw 里没有人机验证原话就不许提 IP。
	fail.Raw = "ERROR: [youtube] abc: requested format is not available"
	if got := parseAdviceByEvidence("need_login", ytURL, fail, "原始处置"); got != "原始处置" {
		t.Errorf("没有原话证据时不该提 IP：%q", got)
	}
}

// 12-12 修正：429 / cookies 轮换只是 IP 信誉风控的伴随迹象，不能把整次失败
// 定性成「被限流，歇几十分钟就好」。处置要「别连打 + 做对那件事」，
// 且不再武断地说「换节点也没用」。
func TestParseAdviceRateLimitIsCompanionEvidence(t *testing.T) {
	rotated := "WARNING: The provided YouTube account cookies are no longer valid. They have likely been rotated in the browser as a security measure."
	got := parseAdviceByEvidence("need_login", ytURL,
		&model.ProbeError{Code: "need_login", Raw: "ERROR: Sign in to confirm you're not a bot\n" + rotated, PotTried: true},
		"用浏览器扩展导出 cookies.txt，再在设置页导入")
	for _, want := range []string{"重新导出", "别连着重试", "不代表站点侧"} {
		if !strings.Contains(got, want) {
			t.Errorf("cookies 轮换的处置缺 %q：%q", want, got)
		}
	}
	if strings.Contains(got, "实测出口") || strings.Contains(got, "换节点") {
		t.Errorf("凭证失效不该提换节点：%q", got)
	}

	rate := "WARNING: Unable to download webpage: HTTP Error 429: Too Many Requests\nERROR: Sign in to confirm you're not a bot"
	got = parseAdviceByEvidence("need_login", ytURL,
		&model.ProbeError{Code: "need_login", Raw: rate, PotTried: true}, "原始处置")
	for _, want := range []string{"限流迹象", "不等于「单纯请求太快」", "别连着重试"} {
		if !strings.Contains(got, want) {
			t.Errorf("429 要说清只是伴随迹象且别连打：缺 %q：%q", want, got)
		}
	}
	if strings.Contains(got, "这次是被限流") || strings.Contains(got, "歇几十分钟再跑") {
		t.Errorf("不许把整次失败定性成单纯限流：%q", got)
	}
	if strings.Contains(got, "换住宅 IP") || strings.Contains(got, "机房") {
		t.Errorf("不该把矛头指向 IP 性质：%q", got)
	}
}

// 12-12 新增：救援轮的 bgutil:cli WARNING 必须顶到界面上，且与 429 同现时
// 主因仍说边车，不退回「被限流 / 换节点」。
func TestParseAdvicePotProviderFailureIsTheRealCause(t *testing.T) {
	raw := `WARNING: [youtube] [pot] Error fetching PO Token from "bgutil:cli" provider: PoTokenProviderError('_get_pot_via_cli failed with returncode 1')` + "\n" +
		"WARNING: Unable to download webpage: HTTP Error 429: Too Many Requests\n" +
		"ERROR: [youtube] abc: Sign in to confirm you're not a bot"
	got := parseAdviceByEvidence("need_login", ytURL,
		&model.ProbeError{Code: "need_login", Raw: raw, PotTried: true}, "原始处置")
	for _, want := range []string{"BotGuard", "PO token", "别连着重试"} {
		if !strings.Contains(got, want) {
			t.Errorf("边车故障的处置缺 %q：%q", want, got)
		}
	}
	if strings.Contains(got, "换节点") || strings.Contains(got, "实测出口") {
		t.Errorf("边车故障不该把人引去换节点：%q", got)
	}
}

// 限流证据与求解器证据可能同时出现：处置必须同时给出「别连打」与
// 「升级依赖」，不能只说停手就把真正的病因漏掉。
func TestParseAdviceSolverPlusRateLimitKeepsBothActions(t *testing.T) {
	raw := "WARNING: [youtube] abc: Signature solving failed: Some formats may be missing\n" +
		"WARNING: HTTP Error 429: Too Many Requests\nERROR: Sign in to confirm you're not a bot"
	got := parseAdviceByEvidence("rate_limited", ytURL,
		&model.ProbeError{Code: "rate_limited", Raw: raw},
		"停止连续重试；歇一会儿（几十分钟）再跑，必要时把并发降到 1")
	for _, want := range []string{"别连着重试", "升级 yt-dlp", "EJS 求解脚本"} {
		if !strings.Contains(got, want) {
			t.Errorf("混合证据的处置缺 %q：%q", want, got)
		}
	}
	if strings.Contains(got, "实测出口") || strings.Contains(got, "换住宅 IP") {
		t.Errorf("有求解器硬证据时不该再谈出口：%q", got)
	}
}

// 两轮 Raw 合并后，救援轮开头那条 429 曾被末 2000 字裁掉，界面与日志
// brief 只剩 cookies 轮换那半句 —— 诊断行必须被挑回来。
func TestDiagnosticTailKeepsEvidenceLines(t *testing.T) {
	raw := "WARNING: Unable to download webpage: HTTP Error 429: Too Many Requests\n" +
		strings.Repeat("ERROR: [youtube] 无关的中间行 abcdefghijklmnopqrstuvwxyz\n", 80) +
		"ERROR: Sign in to confirm you're not a bot"
	got := diagnosticTail(raw, 2000)
	if !strings.Contains(got, "HTTP Error 429") {
		t.Error("开头的 429 证据行被裁掉了")
	}
	if !strings.Contains(got, "Sign in to confirm") {
		t.Error("尾部结论没保住")
	}
	if !strings.Contains(got, "原始报错尾部") {
		t.Error("证据行与尾部之间应有分隔标记")
	}
	if got2 := diagnosticTail("ERROR: short", 2000); got2 != "ERROR: short" {
		t.Errorf("短报错不该被改写：%q", got2)
	}
}

// 12-12：边车那条 WARNING 在救援轮合并 Raw 的开头，末 2000 字会把尾部
// "Sign in to confirm" 留下、把它裁掉。诊断行必须同样被挑回来。
func TestDiagnosticTailKeepsPotProviderLine(t *testing.T) {
	raw := `WARNING: [youtube] [pot] Error fetching PO Token from "bgutil:cli" provider: PoTokenProviderError('_get_pot_via_cli failed with returncode 1')` + "\n" +
		strings.Repeat("ERROR: [youtube] 无关的中间行 abcdefghijklmnopqrstuvwxyz\n", 80) +
		"ERROR: Sign in to confirm you're not a bot"
	got := diagnosticTail(raw, 2000)
	if !strings.Contains(got, "Error fetching PO Token") {
		t.Error("开头的边车 WARNING 被裁掉了")
	}
	if !strings.Contains(got, "Sign in to confirm") {
		t.Error("尾部结论没保住")
	}
}

// 12-11 全修：前端 parse() 的单飞闸只管本窗口，扩展 / 多窗口 / 双击仍能
// 把同一条链接叠成两次 yt-dlp。后端只在**重叠期间**挡，不做时间冷却
// （用户明确否掉过会拦住他重试的机制）。
func TestParseOverlapIsRejectedWithoutCooldown(t *testing.T) {
	s, ts := contractServer(t)
	if !s.beginParse(ytURL) {
		t.Fatal("第一次登记应成功")
	}
	if s.beginParse(ytURL) {
		t.Error("同一条链接的重叠解析必须挡下")
	}
	if !s.beginParse(ytURL + "&t=1") {
		t.Error("不同链接不该互相挡")
	}
	s.endParse(ytURL + "&t=1")

	status, body, _ := call(t, ts, "POST", "/api/parse",
		fmt.Sprintf(`{"url":%q}`, ytURL), map[string]string{"X-nagi": "1"})
	if status != http.StatusConflict {
		t.Fatalf("重叠请求应回 409，实际 %d / %v", status, body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "正在解析中") {
		t.Errorf("要说清是重叠而不是故障：%v", body)
	}
	s.endParse(ytURL)
	// 结束后立刻可以再来一次：没有冷却、没有计时器。
	if !s.beginParse(ytURL) {
		t.Error("上一次结束后不许留下冷却窗口")
	}
	s.endParse(ytURL)
}

func TestHasSolverEvidence(t *testing.T) {
	for _, raw := range []string{
		"Missing required Data Sync ID",
		"n challenge solving failed",
		"Only images are available",
		"a.addOnDisposeCallback is not a function",
		"YouTube is forcing SABR streaming",
	} {
		if !hasSolverEvidence(raw) {
			t.Errorf("该认出求解链路证据：%q", raw)
		}
	}
	if hasSolverEvidence("ERROR: HTTP Error 404") {
		t.Error("无关报错不该命中")
	}
}

// UI 文案与后端行为对齐：设置页曾写「只在 need_login 时接管」「救不了被
// 拉黑的机房 IP」，而后端 no_format 也触发救援，且实测根因不是 IP。
func TestFrontendPoTokenCopyMatchesBackend(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "web", "index.html"))
	if err != nil {
		t.Fatalf("读不到前端页面：%v", err)
	}
	html := string(b)
	for _, stale := range []string{
		"只在解析撞上「Sign in to confirm you're not a bot」时接管",
		"救不了被拉黑的机房 IP",
		"报错里出现 HTTP 429 或 cookies 已轮换时会自动停手",
	} {
		if strings.Contains(html, stale) {
			t.Errorf("界面还留着与实现冲突的旧文案：%q", stale)
		}
	}
	for _, want := range []string{"一个媒体格式都不给", "JS 求解脚本", "WARNING",
		"BotGuard", "不等于「单纯请求太快」"} {
		if !strings.Contains(html, want) {
			t.Errorf("界面缺与实际故障对应的说明 %q", want)
		}
	}
}

// 抖音点播的 Fresh cookies 在补上 douyin-argus 插件后只代表 cookies 缺失/过期
// （Argus 校验要 UIFID），处置要指向重新发送 cookies，而不是旧的「上游问题」。
func TestParseAdviceDouyinCookiesStaleNeedsFreshCookies(t *testing.T) {
	fail := &model.ProbeError{
		Code: "cookies_stale",
		Raw:  "WARNING: [Douyin] 123: Douyin detail HTTP 403: Blocked by ArgusSecurityPlugin Uifid Not Found ERROR: Fresh cookies (not necessarily logged in) are needed",
	}
	base := "重新导出该站 cookies.txt 再解析"
	got := parseAdviceByEvidence("cookies_stale", "https://www.douyin.com/video/7696107398611717403", fail, base)
	for _, want := range []string{"UIFID", "发送全部 cookie", "发给 nagi 下载"} {
		if !strings.Contains(got, want) {
			t.Errorf("抖音 cookies 失效处置缺 %q：%s", want, got)
		}
	}
	if strings.Contains(got, "上游") {
		t.Errorf("不该再写成上游无解：%s", got)
	}
	// 其它站点不受抖音专属处置影响。
	if gotOther := parseAdviceByEvidence("cookies_stale", "https://example.com/video/1", fail, base); gotOther != base {
		t.Errorf("非抖音站点不该套抖音话术：%q", gotOther)
	}
}
