package errorsx

import (
	"strings"
	"testing"
)

// 11-29 全修：yt-dlp.conf 里的 --no-warnings 曾把 YouTube 的 5 条诊断
// WARNING 全部吞掉，程序只看得到最后一句 "Requested format is not available"，
// 于是这张表里所有精确判据都成了死规则。删掉那行之后，下面每一条都应当
// 能被 Classify 认出来，并且给出与「换出口 IP」无关的处置。
func TestClassifyYouTubeSolverEvidence(t *testing.T) {
	cases := []struct{ name, msg, want string }{
		{"EJS求解器崩溃", `WARNING: [youtube] [jsc] Error solving 2 challenge requests using "node" provider: TypeError: a.addOnDisposeCallback is not a function`, "js_solver_outdated"},
		{"签名求解失败", "WARNING: [youtube] abc: Signature solving failed: Some formats may be missing", "js_solver_outdated"},
		{"n挑战求解失败", "WARNING: [youtube] abc: n challenge solving failed: Some formats may be missing", "need_js_runtime"},
		{"缺DataSyncID", "WARNING: [youtube] Unable to fetch GVS PO Token for web client: Missing required Data Sync ID for account", "pot_data_sync"},
		{"只剩图片", "WARNING: Only images are available for download. use --list-formats to see them", "no_media_formats"},
		{"强制SABR", "[debug] Some web client https formats have been skipped ... YouTube is forcing SABR streaming", "sabr_only"},
	}
	for _, c := range cases {
		code, text, advice := Classify(c.msg)
		if code != c.want {
			t.Errorf("%s 应归为 %s，实际 %s", c.name, c.want, code)
		}
		if strings.TrimSpace(text) == "" || strings.TrimSpace(advice) == "" {
			t.Errorf("%s 缺结论或处置：%q / %q", c.name, text, advice)
		}
	}
}

// 一次真实失败里，这几条证据是同时出现的。表按「可操作性」排序，必须
// 先认出求解器崩溃，绝不能被最后那句泛化的 ERROR 抢成 no_format。
func TestFullRescueStderrPicksSolverNotNoFormat(t *testing.T) {
	raw := strings.Join([]string{
		"WARNING: [youtube] Unable to fetch GVS PO Token for web client: Missing required Data Sync ID for account",
		`WARNING: [youtube] [jsc] Error solving 2 challenge requests using "node" provider: TypeError: a.addOnDisposeCallback is not a function`,
		"WARNING: [youtube] abc: Signature solving failed: Some formats may be missing.",
		"WARNING: [youtube] abc: n challenge solving failed: Some formats may be missing.",
		"WARNING: Only images are available for download. use --list-formats to see them",
		"ERROR: [youtube] abc: Requested format is not available. Use --list-formats for a list of available formats",
	}, "\n")
	code, text, advice := Classify(raw)
	if code != "js_solver_outdated" {
		t.Fatalf("有求解器硬证据时不能落回 no_format，实际 %s", code)
	}
	if !strings.Contains(advice, "升级") {
		t.Errorf("处置要指向升级依赖：%q", advice)
	}
	if strings.Contains(advice, "换住宅 IP") || strings.Contains(advice, "换个出口") {
		t.Errorf("这一类故障不该再让用户换 IP：%q", advice)
	}
	if !strings.Contains(advice, "都解决不了") {
		t.Errorf("要明确说清换 IP / cookies / 改画质无效：%q", advice)
	}
	if strings.Contains(text, "画质") {
		t.Errorf("结论不该说是画质选错：%q", text)
	}
}

// 新码必须能被 Verdict 按码取到话术：自研取流与 server 的提示卡都读这一份，
// 少一行就会在界面上出现「同一个码两种说法」。
func TestVerdictCoversSolverCodes(t *testing.T) {
	for _, code := range []string{
		"js_solver_outdated", "pot_data_sync", "no_media_formats", "sabr_only",
	} {
		text, advice := Verdict(code)
		if text == "" || advice == "" {
			t.Errorf("Verdict(%s) 缺话术：%q / %q", code, text, advice)
		}
	}
}

// 12-12 一手复测推翻了 12-11「这次是限流」的结论：当前出口 watch 页
// HTTP 200、无 429，仍稳定 LOGIN_REQUIRED；隔 40 分钟的稀疏请求照样失败。
// 429 / cookies 轮换是同一道 IP 信誉风控的**伴随症状**，不是病因。所以
// 混合报错要落在人机验证墙上（再由 server 的话术层补上伴随信息），
// 而限流组只在没有 bot wall 时才成为主码。
func TestClassifyBotWallBeatsRateLimitEvidence(t *testing.T) {
	rotated := strings.Join([]string{
		"WARNING: [youtube] aiQrEDQJQy4: Unable to download webpage: HTTP Error 429: Too Many Requests (caused by <HTTPError 429: Too Many Requests>)",
		"WARNING: [youtube] No title found in player responses; falling back to title from initial data.",
		"ERROR: [youtube] aiQrEDQJQy4: Sign in to confirm you're not a bot. This helps protect our community.",
		"WARNING: [youtube] The provided YouTube account cookies are no longer valid. They have likely been rotated in the browser as a security measure.",
	}, "\n")
	if code, _, _ := Classify(rotated); code != "need_login" {
		t.Fatalf("混合报错的主因是人机验证墙，不是限流 / 凭证轮换，实际 %s", code)
	}
	// 伴随证据一个都不能丢：diagnosticTail 与话术层靠它们补信息。
	for name, ok := range map[string]bool{
		"ShouldHoldRetry":       ShouldHoldRetry(rotated),
		"RateLimitEvidence":     RateLimitEvidence(rotated),
		"CookieRotatedEvidence": CookieRotatedEvidence(rotated),
	} {
		if !ok {
			t.Errorf("%s 该认出这段混合报错里的伴随证据", name)
		}
	}

	only429 := "WARNING: HTTP Error 429: Too Many Requests\nERROR: Sign in to confirm you're not a bot"
	if code, _, _ := Classify(only429); code != "need_login" {
		t.Errorf("有 bot wall 时 429 不该盖过它，实际 %s", code)
	}
	// 没有人机验证原话时，限流组仍照常认出来（别的站点要用）。
	if code, _, _ := Classify("WARNING: HTTP Error 429: Too Many Requests"); code != "rate_limited" {
		t.Errorf("纯限流应判 rate_limited，实际 %s", code)
	}
	if code, _, _ := Classify("ERROR: Sign in to confirm you're not a bot"); code != "need_login" {
		t.Errorf("单独的人机验证墙仍应是 need_login，实际 %s", code)
	}
}

// 12-12 新增：PO token 边车的 BotGuard 失败以前没有任何判据，救援轮那条
// WARNING 会被 "Sign in to confirm" 盖掉，界面只看到一个「登录态」问题。
// 五种真实原话（yt-dlp 插件 / bgutil Rust 边车）都要判成同一个码。
func TestClassifyPotProviderFailure(t *testing.T) {
	for _, raw := range []string{
		`WARNING: [youtube] [pot] Error fetching PO Token from "bgutil:cli" provider: PoTokenProviderError('_get_pot_via_cli failed with returncode 1')`,
		"ERROR bgutil_ytdlp_pot_provider::session::botguard: Failed to initialize BotGuard worker: http: error sending request for url (https://www.youtube.com/api/jnn/v1/Create)",
		"Failed while generating POT. Error: Token generation failed: Cannot get BotGuard expiry info",
		"ERROR rustypipe_botguard: http: error sending request for url (https://www.youtube.com/api/jnn/v1/Create)",
		`WARNING: [youtube] [pot] Error fetching PO Token from "bgutil:cli" provider` + "\n" +
			"ERROR: [youtube] abc: Sign in to confirm you're not a bot",
	} {
		code, text, advice := Classify(raw)
		if code != "pot_bgutil_failed" {
			t.Errorf("边车失败没认出来（%s）：%q", code, raw[:min(60, len(raw))])
			continue
		}
		if !strings.Contains(text, "BotGuard") || !strings.Contains(advice, "别连着重试") {
			t.Errorf("组件故障话术要指向 BotGuard 与处置：%q / %q", text, advice)
		}
		if !PotProviderFailed(raw) {
			t.Error("PotProviderFailed 与 Classify 用同一份判据，不该不一致")
		}
	}
	if PotProviderFailed("ERROR: [youtube] abc: Sign in to confirm you're not a bot") {
		t.Error("单纯的人机验证墙不是边车故障")
	}
	if vText, vAdvice := Verdict("pot_bgutil_failed"); vText == "" || vAdvice == "" {
		t.Error("Verdict 要覆盖新码，否则 engine 的话术回退成空串")
	}
}

// 12-13 顺序修正的回归：一次失败里 "HTTP Error 429" 与求解器 / PO token 硬证据
// 同现时，必须恒定认出硬证据（rescueApplies 白名单里的码），不能因为首个命中
// 落在限流组就把整段说成「被限流，歇几十分钟」。
func TestClassifySolverEvidenceBeatsRateLimit(t *testing.T) {
	const rate = "WARNING: [youtube] Unable to download webpage: HTTP Error 429: Too Many Requests"
	cases := []struct{ name, evidence, want string }{
		{"求解器崩溃", `WARNING: [youtube] [jsc] Error solving 2 challenge requests using "node" provider: TypeError: a.addOnDisposeCallback is not a function`, "js_solver_outdated"},
		{"缺 Data Sync ID", "WARNING: [youtube] Unable to fetch GVS PO Token for web client: Missing required Data Sync ID for account", "pot_data_sync"},
		{"只剩图片", "WARNING: Only images are available for download. use --list-formats to see them", "no_media_formats"},
		{"强制 SABR", "[debug] YouTube is forcing SABR streaming", "sabr_only"},
	}
	for _, c := range cases {
		for _, order := range []string{rate + "\n" + c.evidence, c.evidence + "\n" + rate} {
			code, text, advice := Classify(order)
			if code != c.want {
				t.Errorf("%s（429 与证据同现）应归为 %s，实际 %s", c.name, c.want, code)
			}
			if strings.Contains(text, "被限流") || strings.Contains(advice, "几十分钟") {
				t.Errorf("%s 不该给限流话术：%q / %q", c.name, text, advice)
			}
		}
	}
	// 没有硬证据时限流组照常命中，别把 429 整组改哑。
	if code, _, _ := Classify(rate); code != "rate_limited" {
		t.Errorf("纯限流仍应判 rate_limited，实际 %s", code)
	}
}

// probeOnce 只留 tail(raw, 4000)：同一故障的 429 行被裁掉前后，判定必须是
// 同一个码，不能「时好时坏」。这是 A 项顺序漂移真正的用户可见后果。
func TestClassifySolverEvidenceStableAcrossTailTruncation(t *testing.T) {
	const evidence = "WARNING: [youtube] Unable to fetch GVS PO Token for web client: Missing required Data Sync ID for account"
	full := "WARNING: [youtube] Unable to download webpage: HTTP Error 429: Too Many Requests\n" +
		strings.Repeat("[debug] 无关的诊断行 0123456789\n", 700) + evidence +
		"\nERROR: [youtube] abc: Requested format is not available"
	if len([]rune(full)) <= 4000 {
		t.Fatal("用例没造出超过 4000 rune 的报错，裁不出 429 行")
	}
	rs := []rune(full)
	tailed := string(rs[len(rs)-4000:])
	if strings.Contains(tailed, "HTTP Error 429") {
		t.Fatal("尾部没把 429 行裁掉，这个用例测不到漂移")
	}
	withRate, _, _ := Classify(full)
	noRate, _, _ := Classify(tailed)
	if withRate != "pot_data_sync" || noRate != "pot_data_sync" {
		t.Errorf("裁掉伴随的 429 前后应同为 pot_data_sync，实际 %s / %s", withRate, noRate)
	}
}

// 12-13 交叉复查回归：限流「各站说法」这五条必须留在更具体的判据之后。
// 上移八条求解器硬证据时曾把它们一起带到表头，五组混合报错被首个命中抢成
// rate_limited —— 本轮要修的「限流掩盖根因」在这些子串上被重新引入。
func TestClassifySpecificCodesBeatRateLimitWording(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"要求验证+操作频繁", "ERROR: 请完成验证，稍后再试\nWARNING: 操作频繁，请稍后再试", "need_verify"},
		{"安全验证+rate limit exceeded", "ERROR: 安全验证\nERROR: GraphQL: Rate limit exceeded", "need_verify"},
		{"B站 412+操作频繁", "ERROR: HTTP Error 412: Precondition Failed\nWARNING: 操作频繁", "ip_blocked"},
		{"cookie 新鲜度+操作频繁", "ERROR: Fresh cookies are needed\nWARNING: 操作频繁", "cookies_stale"},
		{"403+too many requests", "ERROR: HTTP Error 403: Forbidden\nWARNING: too many requests", "forbidden"},
	}
	for _, c := range cases {
		for _, raw := range []string{c.raw, flipLines(c.raw)} {
			if code, _, _ := Classify(raw); code != c.want {
				t.Errorf("%s 应判 %s，实际 %s（首个命中的相对顺序被改坏了）", c.name, c.want, code)
			}
		}
	}
	// 五条说法本身仍要能单独认出限流，别为了修顺序把它们改哑。
	for _, raw := range []string{
		"ERROR: 操作频繁，请稍后再试",
		"ERROR: too many requests",
		"ERROR: This content isn't available. Try again later",
		"ERROR: GraphQL: Rate limit exceeded",
		"ERROR: You have exceeded the rate limit. Try again later",
	} {
		if code, _, _ := Classify(raw); code != "rate_limited" {
			t.Errorf("纯限流说法 %q 应判 rate_limited，实际 %s", raw, code)
		}
	}
}

// flipLines 把两行报错倒过来，钉住「首个命中按表顺序、不按 raw 里出现先后」。
func flipLines(raw string) string {
	lines := strings.Split(raw, "\n")
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return strings.Join(lines, "\n")
}

func TestShouldHoldRetrySharedEvidence(t *testing.T) {
	for _, raw := range []string{
		"HTTP Error 429: Too Many Requests",
		"GraphQL: Rate limit exceeded",
		"操作频繁，请稍后再试",
		"This content isn't available. Try again later",
		"The provided YouTube account cookies are no longer valid",
		"have likely been rotated in the browser",
	} {
		if !ShouldHoldRetry(raw) {
			t.Errorf("该认出停手证据：%q", raw)
		}
	}
	if ShouldHoldRetry("ERROR: [youtube] abc: Sign in to confirm you're not a bot") {
		t.Error("单纯的人机验证墙不是限流证据")
	}
	if !CookieRotatedEvidence("cookies are no longer valid") {
		t.Error("该认出 cookies 轮换")
	}
	if CookieRotatedEvidence("HTTP Error 429: Too Many Requests") {
		t.Error("纯限流不该被当成 cookies 轮换")
	}
}

func TestVerdictCoversRotatedCookies(t *testing.T) {
	text, advice := Verdict("cookies_rotated")
	if text == "" || advice == "" || !strings.Contains(advice, "重新导出") {
		t.Errorf("Verdict(cookies_rotated) 缺话术：%q / %q", text, advice)
	}
}

// no_format 的话术不再断言「所选画质不存在」——这次故障里画质根本没被选中，
// 是站点一个媒体格式都没给。表里那句要同时覆盖两种可能，并把人引向日志。
func TestNoFormatWordingDoesNotBlameQualityOnly(t *testing.T) {
	code, text, advice := Classify("ERROR: Requested format is not available")
	if code != "no_format" {
		t.Fatalf("code=%s", code)
	}
	if !strings.Contains(text, "站点没给") {
		t.Errorf("结论要覆盖「站点没给格式」：%q", text)
	}
	if !strings.Contains(advice, "WARNING") || !strings.Contains(advice, "解析链路") {
		t.Errorf("处置要让人去看日志里的 WARNING：%q", advice)
	}
}
