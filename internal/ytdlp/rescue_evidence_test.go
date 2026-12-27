package ytdlp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/errorsx"
	"nagi/internal/model"
)

// 11-29 全修 P0：--no-warnings 一旦回到共享配置，errorsx 里所有针对
// WARNING 的判据立刻变回死规则，界面又只能看到一行泛化 ERROR。
// 只检查真正的选项行，注释里说明「不要加回」的那句话不算命中。
func TestConfKeepsWarningsVisible(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "yt-dlp.conf"))
	if err != nil {
		t.Fatalf("读不到共享 yt-dlp 配置：%v", err)
	}
	// 中文 Windows 上 yt-dlp 用本机 locale（gbk）解码配置文件：注释里只要
	// 出现一个非 ASCII 字节，它就在解析配置阶段直接崩，链接根本没开始解析。
	// 这条是 11-29 全修时自己踩出来的回归，必须用测试钉住。
	for i, c := range b {
		if c > 127 {
			t.Fatalf("yt-dlp.conf 必须纯 ASCII：第 %d 字节是 0x%02x", i, c)
		}
	}
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		if ln == "--no-warnings" {
			t.Fatal("共享配置不能吞掉 WARNING：诊断链路靠它定位求解器/PO token 故障")
		}
	}
}

// 救援轮失败以前被整个丢掉，只回第一遍错误 + PotTried=true，日志里
// 永远看不到 Data Sync ID / SABR / 求解器崩溃。现在必须合并 Raw、按救援轮
// 的证据重新分类、并留下合并标记。
func TestMergeRescueFailureKeepsRealError(t *testing.T) {
	first := &model.ProbeError{
		Code: "need_login", Error: "站点要求登录态", Advice: "导入 cookies",
		Raw: "ERROR: [youtube] Sign in to confirm you're not a bot",
	}
	rescue := &model.ProbeError{
		Code: "no_format", Error: "所选画质不存在", Advice: "改用最佳",
		Raw: strings.Join([]string{
			"WARNING: [youtube] Unable to fetch GVS PO Token: Missing required Data Sync ID",
			"WARNING: [youtube] abc: Signature solving failed: Some formats may be missing",
			"WARNING: Only images are available for download",
			"ERROR: [youtube] abc: Requested format is not available",
		}, "\n"),
	}
	got := mergeRescueFailure("https://www.youtube.com/watch?v=x", first, rescue)
	if !got.PotTried {
		t.Error("救援跑过就要打标记")
	}
	if got.Code != "js_solver_outdated" {
		t.Errorf("该用救援轮的硬证据重新分类，实际 %s", got.Code)
	}
	if !strings.Contains(got.Raw, "PO token 救援轮") ||
		!strings.Contains(got.Raw, "Missing required Data Sync ID") ||
		!strings.Contains(got.Raw, "Requested format is not available") {
		t.Errorf("两轮的原始报错都要留下来：%q", got.Raw)
	}
}

// 反过来：救援轮只有一句泛化的 no_format 时，不能盖掉第一遍更具体的
// need_login（那确实可能是出口风控）。
func TestMergeRescueFailureKeepsSpecificFirstPass(t *testing.T) {
	first := &model.ProbeError{
		Code: "need_login", Error: "站点要求登录态", Advice: "导入 cookies",
		Raw: "ERROR: Sign in to confirm you're not a bot",
	}
	rescue := &model.ProbeError{
		Code: "no_format", Raw: "ERROR: Requested format is not available",
	}
	got := mergeRescueFailure("https://www.youtube.com/watch?v=x", first, rescue)
	if got.Code != "need_login" {
		t.Errorf("泛化的救援轮不该盖掉具体诊断：%s", got.Code)
	}
	if !strings.Contains(got.Raw, "Requested format is not available") {
		t.Errorf("救援轮 Raw 仍要保留：%q", got.Raw)
	}
}

// 12-13 修正：救援轮只带回「429 / cookies 轮换」这类伴随证据时，
// Classify(fail2.Raw) 会给出 rate_limited / cookies_rotated。它们不是硬证据，
// 绝不能盖掉第一遍更具体的 need_login；真实 Raw 与边车证据仍要原样保留。
func TestMergeRescueFailureKeepsFirstPassOnAccompanyingEvidence(t *testing.T) {
	cases := []struct{ name, rescueRaw, wantRescueCode string }{
		{"限流伴随证据", "WARNING: [youtube] Unable to download webpage: HTTP Error 429: Too Many Requests\nERROR: [youtube] abc: Requested format is not available", "rate_limited"},
		{"cookies 轮换伴随证据", "WARNING: The provided YouTube account cookies are no longer valid. They have likely been rotated in the browser as a security measure.", "cookies_rotated"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 先钉住救援轮确实被 Classify 归成了伴随码，否则测不到这次边界。
			if got, _, _ := errorsx.Classify(c.rescueRaw); got != c.wantRescueCode {
				t.Fatalf("用例前提：救援轮应归为 %s，实际 %s", c.wantRescueCode, got)
			}
			first := &model.ProbeError{
				Code: "need_login", Error: "站点要求登录态", Advice: "导入 cookies",
				Raw: "ERROR: Sign in to confirm you're not a bot",
			}
			rescue := &model.ProbeError{Code: c.wantRescueCode, Raw: c.rescueRaw}
			got := mergeRescueFailure("https://www.youtube.com/watch?v=x", first, rescue)
			if got.Code != "need_login" || got.Error != "站点要求登录态" || got.Advice != "导入 cookies" {
				t.Errorf("伴随证据不该盖掉第一遍的诊断：%s / %s / %s", got.Code, got.Error, got.Advice)
			}
			if !got.PotTried {
				t.Error("救援跑过就要打标记")
			}
			if !strings.Contains(got.Raw, "PO token 救援轮") || !strings.Contains(got.Raw, c.rescueRaw) {
				t.Errorf("救援轮 Raw 仍要完整保留：%q", got.Raw)
			}
		})
	}
}

// 12-13 复查修正：救援轮的 timeout / canceled 分支 Raw 为空，
// Classify("") → unknown「未知错误」会把第一遍更具体的诊断冲掉。
// 45s 救援预算到期是常见路径，这里钉住「没有原文就不重分类」。
func TestMergeRescueFailureKeepsFirstPassOnEmptyRescueRaw(t *testing.T) {
	for _, c := range []struct{ name, code string }{
		{"救援预算到期", "timeout"},
		{"客户端取消", "canceled"},
	} {
		t.Run(c.name, func(t *testing.T) {
			first := &model.ProbeError{
				Code: "need_login", Error: "站点要求登录态", Advice: "导入 cookies",
				Raw: "ERROR: Sign in to confirm you're not a bot",
			}
			rescue := &model.ProbeError{Code: c.code}
			got := mergeRescueFailure("https://www.youtube.com/watch?v=x", first, rescue)
			if got.Code != "need_login" || got.Error != "站点要求登录态" || got.Advice != "导入 cookies" {
				t.Errorf("空 Raw 的救援轮不该冲掉第一遍诊断：%s / %s / %s", got.Code, got.Error, got.Advice)
			}
			if strings.Contains(got.Error, "未知错误") || strings.Contains(got.Advice, "查看任务日志末尾") {
				t.Errorf("不该回 unknown 话术：%s / %s", got.Error, got.Advice)
			}
			if !got.PotTried {
				t.Error("救援跑过就要打标记")
			}
			if !strings.Contains(got.Raw, "Sign in to confirm") {
				t.Errorf("第一遍的真实 Raw 要留着：%q", got.Raw)
			}
		})
	}
}

// tail 以前按字节切，会把多字节字符劈成非法 UTF-8（errorsx.Classify 的
// 兜底分支早就修过同一类问题）。
func TestTailKeepsUTF8Intact(t *testing.T) {
	got := tail("日本語テストabc", 4)
	if got != "トabc" || !strings.Contains(got, "ト") {
		t.Errorf("按 rune 保留尾部，实际 %q", got)
	}
}
