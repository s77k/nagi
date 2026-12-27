package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/cookies"
	"nagi/internal/model"
)

// 直播断连自动保存（autoSaveDroppedLive）守的是"什么时候该替用户切一刀"。
// 切错方向的代价都很实在：该切没切 = 白录一场只留 .part；
// 不该切却切了 = 把用户明确丢弃的素材又捡回来。

func newAutoSaveEngine(t *testing.T, id string, live bool) *Engine {
	t.Helper()
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.mu.Lock()
	e.tasks[id] = &Task{ID: id, Status: "running", Site: "youtube",
		Meta: model.Meta{Live: live}}
	e.mu.Unlock()
	return e
}

func TestAutoSaveRefusesWhenUserAskedToStop(t *testing.T) {
	// 点播不切：点播的 .part 靠 --continue 续传，强行转封装只会得到残缺文件。
	if newAutoSaveEngine(t, "a", false).shouldAutoSaveLive("a") {
		t.Error("点播不该被自动保存")
	}

	// 用户主动取消 / 停止并清残留：他明确表达过不要这段素材。
	e := newAutoSaveEngine(t, "a", true)
	e.mu.Lock()
	e.tasks["a"].Status = "canceled"
	e.mu.Unlock()
	if e.shouldAutoSaveLive("a") {
		t.Error("已取消的任务不该自动保存")
	}

	// 已经按过「结束并保存」的：finishSaved 那条路会自己处理，再来一次是重复转封装。
	e = newAutoSaveEngine(t, "b", true)
	e.mu.Lock()
	e.finishing["b"] = true
	e.mu.Unlock()
	if e.shouldAutoSaveLive("b") {
		t.Error("正在走「结束并保存」的任务不该再自动保存一次")
	}
}

// 正常录着的直播、没被用户叫停 —— 这种才是"意外断连"，该切。
func TestAutoSaveAppliesToRunningLive(t *testing.T) {
	if !newAutoSaveEngine(t, "a", true).shouldAutoSaveLive("a") {
		t.Error("正在录的直播意外中断时应当自动保存")
	}
}

// 真断连但一个字节都没写下来时，不能谎报"已保存"。
func TestAutoSaveReportsNothingWhenNoBytesLanded(t *testing.T) {
	tempRoot(t)
	e := newAutoSaveEngine(t, "a", true)
	rep, ok := e.autoSaveDroppedLive("a", config.Defaults(), nil)
	if ok {
		t.Errorf("没有片段却说保存成功：%v", rep)
	}
	// 任务状态不能被这个失败的尝试改坏。
	if task := e.TaskByID("a"); task == nil || task.Status != "running" {
		t.Errorf("尝试保存失败不该动任务状态：%v", task)
	}
}

// 失败处置要补上两条最容易漏的排查项：登录态新不新、出口是什么性质。
func TestEnrichAdviceMentionsCookieFreshnessAndEgress(t *testing.T) {
	tempRoot(t)
	e := newAutoSaveEngine(t, "a", true)

	// 1) 完全没有登录态
	got := e.enrichAdvice("a", "need_login", "原始处置")
	if !strings.Contains(got, "没有") || !strings.Contains(got, "cookies.txt") {
		t.Errorf("缺登录态时应当提醒导出：%q", got)
	}
	if !strings.Contains(got, "原始处置") {
		t.Errorf("原来的处置不该被覆盖掉：%q", got)
	}

	// 2) 有登录态但已经很旧
	dir := config.CookiesDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "youtube.txt")
	if err := os.WriteFile(p, []byte("# Netscape\n.youtube.com\tTRUE\t/\tFALSE\t0\tA\tB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -30)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Skipf("改不了 mtime：%v", err)
	}
	got = e.enrichAdvice("a", "need_login", "")
	if !strings.Contains(got, "天前导出") {
		t.Errorf("登录态过期时应当提醒重新导出：%q", got)
	}

	// 3) 出口那一层：先核对实测出口、先排除本地故障，别再鼓吹换机房 IP
	// （11-29 全修：那句话把人带去反复换节点，真实故障却在求解链路）。
	for _, want := range []string{"实测出口 IP", "cookies", "求解"} {
		if !strings.Contains(got, want) {
			t.Errorf("处置里缺出口排查的关键词 %q：%s", want, got)
		}
	}
	if strings.Contains(got, "换一个机房 IP") || strings.Contains(got, "换住宅 IP") {
		t.Errorf("不该再无条件劝人换机房/住宅 IP：%s", got)
	}
}

// 只补"被挡/断连"这一类，别把每段失败文案都拉长。
func TestEnrichAdviceLeavesUnrelatedCodesAlone(t *testing.T) {
	tempRoot(t)
	e := newAutoSaveEngine(t, "a", true)
	for _, code := range []string{"no_video", "bad_request", "disk_full", "raw"} {
		if got := e.enrichAdvice("a", code, "原始"); got != "原始" {
			t.Errorf("code=%s 不该被加料：%q", code, got)
		}
	}
}

func TestJoinAdvice(t *testing.T) {
	if got := joinAdvice("", "后"); got != "后" {
		t.Errorf("空底不该留下分隔符：%q", got)
	}
	if got := joinAdvice("前", ""); got != "前" {
		t.Errorf("空附加不该留下分隔符：%q", got)
	}
	if got := joinAdvice("前", "后"); got != "前；后" {
		t.Errorf("拼接不对：%q", got)
	}
}

// 站点标签要能取到，取不到就退回 key，别显示空字符串。
func TestSiteLabelFallsBackToKey(t *testing.T) {
	if got := siteLabel("youtube"); got == "" {
		t.Error("已知站点不该取到空标签")
	}
	if got := siteLabel("不存在的站"); got != "不存在的站" {
		t.Errorf("未知站点应退回 key，实际 %q", got)
	}
	// 顺带确认 cookies.Sites 真的能用（enrichAdvice 依赖它）
	if len(cookies.Sites) == 0 {
		t.Error("cookies.Sites 为空，登录态提示会失效")
	}
}
