package server

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nagi/internal/config"
)

// restoreUpdateState 把全局 updateHub 里这一项的状态在测试结束后还原，
// 免得本测试的 failed / applying 留给同包其它测试。
func restoreUpdateState(t *testing.T, name string) {
	t.Helper()
	old := updates.get(name)
	t.Cleanup(func() {
		updates.set(name, func(c *updateComp) { *c = *old })
	})
}

// 起始置 checking 不能把 applying 覆写：覆写了 beginApply 的闸就失效，
// 两个升级会并发对同一组 .bak / os.Rename 动手，回滚路径互相覆盖。
func TestBeginUpdateCheckDoesNotOverrideApplying(t *testing.T) {
	const name = "yt-dlp"
	restoreUpdateState(t, name)

	updates.set(name, func(c *updateComp) { c.State, c.Note = "applying", "" })
	if beginUpdateCheck(name) {
		t.Error("正在 applying 时，检查必须整轮跳过")
	}
	if c := updates.get(name); c.State != "applying" {
		t.Errorf("起始置位把 applying 刷成了 %q", c.State)
	}

	updates.set(name, func(c *updateComp) { c.State, c.Note = "idle", "" })
	if !beginUpdateCheck(name) {
		t.Error("idle 时应允许开始检查")
	}
	if c := updates.get(name); c.State != "checking" {
		t.Errorf("idle 起始应置 checking，实际 %q", c.State)
	}
}

// guard.Go 会吞掉检查协程里的 panic 保住进程，但末尾那次状态复位不会执行 ——
// 没有 defer 兜底，组件就永久停在 checking，/api/updates 一直「检查中」。
func TestSettleUpdateCheckResetsStuckChecking(t *testing.T) {
	const name = "ffmpeg"
	restoreUpdateState(t, name)

	func() {
		defer settleUpdateCheck(name)
		updates.set(name, func(c *updateComp) { c.State, c.Note = "checking", "" })
		panic("模拟 ghTag 内部 panic")
	}()
	if c := updates.get(name); c.State != "failed" {
		t.Errorf("panic 后状态应落 failed，实际 %q（界面会一直显示检查中）", c.State)
	}

	// applying 是升级流程置的，检查链的兜底一律不许覆盖。
	updates.set(name, func(c *updateComp) { c.State, c.Note = "applying", "" })
	func() {
		defer settleUpdateCheck(name)
		panic("检查协程炸了")
	}()
	if c := updates.get(name); c.State != "applying" {
		t.Errorf("兜底把 applying 覆盖成 %q", c.State)
	}

	// 正常路径：末尾 set 已落 idle，defer 不该动它。
	updates.set(name, func(c *updateComp) { c.State, c.Note = "idle", "" })
	func() { defer settleUpdateCheck(name) }()
	if c := updates.get(name); c.State != "idle" {
		t.Errorf("正常返回时兜底不该改状态，实际 %q", c.State)
	}
}

// /api/updates 会起最多五个子进程（各 20 秒超时）去问版本，属于"能被跨站 <img>
// 轰"的 GET —— 与 /api/env?force=1 同类，必须要求 X-nagi。UI 的 api() 每个请求
// 都带这个头，扩展只打 /api/ping，加这道闸对正常使用零成本。
func TestUpdatesRequiresNagiHeader(t *testing.T) {
	_, ts := contractServer(t)
	// 预置一份新鲜的空版本缓存：带头的请求就不会真去起子进程（本机有没有
	// yt-dlp / ffmpeg 取决于环境，测试不该依赖它）。
	versionCacheMu.Lock()
	oldCache, oldAt := versionCache, versionCacheAt
	versionCache, versionCacheAt = map[string]string{}, time.Now()
	versionCacheMu.Unlock()
	t.Cleanup(func() {
		versionCacheMu.Lock()
		versionCache, versionCacheAt = oldCache, oldAt
		versionCacheMu.Unlock()
	})

	if code, _, _ := call(t, ts, "GET", "/api/updates", "", nil); code != http.StatusForbidden {
		t.Errorf("缺 X-nagi 头的 /api/updates 应回 403，实际 %d", code)
	}
	if code, _, _ := call(t, ts, "GET", "/api/updates", "", map[string]string{"X-nagi": "test"}); code != http.StatusOK {
		t.Errorf("带 X-nagi 头的 /api/updates 应回 200，实际 %d", code)
	}
}

// 升级暂存目录在 data/tmp 里，而扫描器把整个 data/tmp 当一项报出来 —— 升级途中点
// 「清理临时文件」不能把下载到一半的包删掉（那次升级就白下一遍，而且是在用户明确
// 点了清理之后悄悄失败）。升级结束后同一个目录必须能被清掉，否则进程被硬杀留下的
// 包会一直压着几十 MB。
func TestCleanupTempKeepsUpgradeStageWhileApplying(t *testing.T) {
	_, ts := contractServer(t)
	restoreUpdateState(t, "yt-dlp")

	stage := stageDir("yt-dlp")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(stage, "yt-dlp.exe")
	if err := os.WriteFile(pkg, []byte("downloading"), 0o644); err != nil {
		t.Fatal(err)
	}

	updates.set("yt-dlp", func(c *updateComp) { c.State = "applying" })
	if code, _, _ := call(t, ts, "POST", "/api/cleanup/temp", "", map[string]string{"X-nagi": "test"}); code != http.StatusOK {
		t.Fatalf("清理接口回 %d", code)
	}
	if _, err := os.Stat(pkg); err != nil {
		t.Fatalf("正在升级时暂存件被清理掉了：%v", err)
	}

	updates.set("yt-dlp", func(c *updateComp) { c.State = "idle" })
	if code, _, _ := call(t, ts, "POST", "/api/cleanup/temp", "", map[string]string{"X-nagi": "test"}); code != http.StatusOK {
		t.Fatalf("清理接口回 %d", code)
	}
	if _, err := os.Stat(stage); err == nil {
		t.Fatal("没在升级的暂存目录该被清掉")
	}
}

// 五个二进制都探测不到（正是「识别出故障」时）out 为空，旧写法不刷
// versionCacheAt、读侧又要求 len(versionCache)>0，于是每次 GET /api/updates
// 都重起 4 个子进程。这里钉住「空结果也进 60 秒缓存」：直接把缓存设成
// 「新鲜的空结果」，若命中，cachedVersions 提前返回、时间戳不会被刷新，
// 也就不会去起任何子进程。
func TestCachedVersionsReusesEmptyResult(t *testing.T) {
	versionCacheMu.Lock()
	oldCache, oldAt := versionCache, versionCacheAt
	mark := time.Now().Add(-30 * time.Second)
	versionCache = map[string]string{}
	versionCacheAt = mark
	versionCacheMu.Unlock()
	t.Cleanup(func() {
		versionCacheMu.Lock()
		versionCache, versionCacheAt = oldCache, oldAt
		versionCacheMu.Unlock()
	})

	cachedVersions(config.Defaults())

	versionCacheMu.Lock()
	at := versionCacheAt
	versionCacheMu.Unlock()
	if !at.Equal(mark) {
		t.Error("空结果没被缓存（时间戳被刷新），GET /api/updates 会每次重起 4 个子进程")
	}
}
