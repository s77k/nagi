package envcheck

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nagi/internal/config"
)

// 这三个用例守的是 §7.2 的两条边界：
//   1. 版本/路径/边车布局这类只在换 exe 时才变的项，可以跨进程复用；
//   2. 出口、cookie、磁盘必须每次现查，缓存它们等于骗用户。
// 所以"省掉几次子进程"和"哪些项绝不能省"要各有一条断言钉住。

// noReverify 把后台重验整个关掉，这样 st.count 数到的就只有首屏那几次调用。
func noReverify(t *testing.T) {
	t.Helper()
	old := reverifyHook
	reverifyHook = func(func()) {}
	t.Cleanup(func() { reverifyHook = old })
}

// syncReverify 把后台重验改成同步跑，好在断言里看到"文件确实被改写"。
func syncReverify(t *testing.T) {
	t.Helper()
	old := reverifyHook
	reverifyHook = func(f func()) { f() }
	t.Cleanup(func() { reverifyHook = old })
}

func slowCalls(st *stub) int {
	return st.count("ytdlp") + st.count("ffmpeg") + st.count("pot")
}

func readSaved(t *testing.T) envSnapshot {
	t.Helper()
	raw, err := os.ReadFile(config.EnvFile())
	if err != nil {
		t.Fatalf("落盘文件不存在：%v", err)
	}
	var snap envSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("落盘文件不是合法 JSON：%v", err)
	}
	return snap
}

func TestSecondStartReusesDiskCache(t *testing.T) {
	st := install(t)
	noReverify(t)

	first := All(config.Settings{}, false)
	if n := slowCalls(st); n == 0 {
		t.Fatal("首次冷启动应当真起一次子进程")
	}
	// 模拟进程重启：进程内缓存清空，落盘缓存还在。
	ResetCache()
	before := slowCalls(st)
	second := All(config.Settings{}, false)

	if got := slowCalls(st); got != before {
		t.Errorf("第二次启动不该再起子进程：又多了 %d 次", got-before)
	}
	if len(first) != len(second) {
		t.Fatalf("清单长度变了：%d → %d", len(first), len(second))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Errorf("第 %d 项不一致：%q → %q", i, first[i].Detail, second[i].Detail)
		}
	}
}

func TestDiskCacheInvalidatedWhenBinaryReplaced(t *testing.T) {
	st := install(t)
	noReverify(t)

	All(config.Settings{}, false)
	ResetCache()
	before := slowCalls(st)

	// 换掉一个 exe：mtime 变了，指纹就该失配。
	exe := filepath.Join(config.Root, "bin", "bgutil-pot.exe")
	future := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(exe, future, future); err != nil {
		t.Skipf("这台机器改不了 mtime：%v", err)
	}
	All(config.Settings{}, false)

	if got := slowCalls(st); got <= before {
		t.Errorf("换了 exe 却没重验：子进程次数 %d → %d", before, got)
	}
}

func TestLiveChecksAreNeverCached(t *testing.T) {
	st := install(t)
	noReverify(t)

	All(config.Settings{}, false)
	ResetCache()
	proxyBefore := st.count("proxy")
	diskBefore := st.total()

	All(config.Settings{}, false)

	if got := st.count("proxy"); got != proxyBefore+1 {
		t.Errorf("出口必须每次现查（缓存它等于骗用户代理还通着）：proxy 调用 %d → %d",
			proxyBefore, got)
	}
	if got := st.total(); got <= diskBefore {
		t.Errorf("cookie/磁盘也该每次现查：总调用 %d → %d", diskBefore, got)
	}
}

func TestForceBypassesDiskCache(t *testing.T) {
	st := install(t)
	noReverify(t)

	All(config.Settings{}, false)
	ResetCache()
	before := slowCalls(st)

	All(config.Settings{}, true)

	if got := slowCalls(st); got <= before {
		t.Errorf("?force=1 必须真重查：子进程次数 %d → %d", before, got)
	}
	if snap := readSaved(t); snap.Fingerprint != fingerprint(config.Settings{}) {
		t.Error("强制重查后落盘的指纹不是当前指纹")
	}
}

func TestReverifyRewritesStaleAnswer(t *testing.T) {
	st := install(t)
	syncReverify(t)

	All(config.Settings{}, false)
	if snap := readSaved(t); snap.Items[1].Version != "7.1" {
		t.Fatalf("首次落盘的版本不对：%q", snap.Items[1].Version)
	}

	// PATH 上换了个新 ffmpeg，size+mtime 指纹没变，只有真跑一遍才发现。
	st.mu.Lock()
	st.out = "ffmpeg version 9.9 测试\n"
	st.mu.Unlock()
	ResetCache()

	All(config.Settings{}, false) // 首屏仍吃旧值，但重验同步跑完

	snap := readSaved(t)
	var got string
	for _, it := range snap.Items {
		if it.ID == "ffmpeg" {
			got = it.Version
		}
	}
	if got != "9.9" {
		t.Errorf("重验发现版本变了却没改写落盘：%q", got)
	}
}

func TestCorruptCacheFileIsIgnored(t *testing.T) {
	st := install(t)
	noReverify(t)

	All(config.Settings{}, false)
	if err := os.WriteFile(config.EnvFile(), []byte("这不是 JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	ResetCache()
	before := slowCalls(st)

	All(config.Settings{}, false)

	if got := slowCalls(st); got <= before {
		t.Error("落盘文件坏了却没回退到真跑一遍")
	}
}
