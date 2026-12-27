package proxy

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nagi/internal/model"
)

// 把真取换成桩，并清掉缓存 —— 单测不许碰网。
func stubIPFetch(t *testing.T, fn func(candidate, url string) (string, error)) *int32 {
	t.Helper()
	// 上一支测试可能还留着一轮在飞：先等它收尾（它用的还是旧桩，不会联网），
	// 再清表。不等的话，它稍后写进来的结果会落进这一支的表里。
	waitIPProbes()
	var calls int32
	ipMu.Lock()
	old := ipFetch
	ipFetch = func(candidate, url string) (string, error) {
		atomic.AddInt32(&calls, 1)
		return fn(candidate, url)
	}
	ipCache, ipRun = map[string]ipEntry{}, map[string]bool{}
	ipMu.Unlock()
	t.Cleanup(func() {
		waitIPProbes() // 等这一支起的轮次跑完，才把桩换回真函数
		ipMu.Lock()
		ipFetch = old
		ipCache, ipRun = map[string]ipEntry{}, map[string]bool{}
		ipMu.Unlock()
	})
	return &calls
}

func waitIPs(t *testing.T, key string) []model.EgressLine {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if lines := EgressSnapshot(key); len(lines) > 0 {
			return lines
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("后台那一轮一直没填上")
	return nil
}

func TestExtractIPKnowsBothEchoShapes(t *testing.T) {
	cases := []struct{ body, want, why string }{
		{"fl=1176\nh=www.cloudflare.com\nip=16.162.3.226\nvisit_scheme=https\n", "16.162.3.226", "cloudflare trace 那种一行一个键"},
		{"43.198.0.7\n", "43.198.0.7", "纯文本就一个 IP"},
		{"  2001:db8::1  ", "2001:db8::1", "IPv6 也算"},
		{"<html>请求被拒绝</html>", "", "不是 IP 就别硬认"},
		{"ip=not-an-ip", "", "键认出来了但值不是 IP"},
		{"", "", "空回显"},
	}
	for _, c := range cases {
		if got := extractIP(c.body); got != c.want {
			t.Errorf("%s：extractIP(%q)=%q，期望 %q", c.why, c.body, got, c.want)
		}
	}
}

// 核心那条纪律：**绝不在调用点等网**。/api/env 每轮都要问它，冷启动那 ~1.1 s
// （§7.2）不能为"实测出口 IP"付钱。
func TestEgressSnapshotNeverBlocksOnNetwork(t *testing.T) {
	calls := stubIPFetch(t, func(candidate, url string) (string, error) {
		time.Sleep(50 * time.Millisecond)
		if strings.Contains(url, "cloudflare") {
			return "ip=16.162.3.226\n", nil
		}
		return "43.198.0.7\n", nil
	})
	start := time.Now()
	if got := EgressSnapshot("socks5://127.0.0.1:7897"); len(got) != 0 {
		t.Errorf("第一切该立刻回空，却拿到 %v", got)
	}
	if spent := time.Since(start); spent > 30*time.Millisecond {
		t.Errorf("调用点等了 %d ms，这里不该有联网", spent.Milliseconds())
	}
	_ = calls
}

// 填上之后要能用：两个域名各一条、FirstEgressIP 拿第一个有答案的、同一个出口
// 不该起第二轮。
func TestEgressSnapshotFillsAndReusesOneRound(t *testing.T) {
	calls := stubIPFetch(t, func(candidate, url string) (string, error) {
		if strings.Contains(url, "cloudflare") {
			return "ip=16.162.3.226\n", nil
		}
		return "43.198.0.7\n", nil
	})
	const key = "socks5://127.0.0.1:7897"
	EgressSnapshot(key)
	lines := waitIPs(t, key)
	if len(lines) != 2 {
		t.Fatalf("两个回显该各留一条，实得 %v", lines)
	}
	seen := map[string]string{}
	for _, l := range lines {
		seen[l.Label] = l.IP
	}
	if seen["Cloudflare"] != "16.162.3.226" || seen["ipify"] != "43.198.0.7" {
		t.Errorf("IP 对不上：%v", lines)
	}
	if got := FirstEgressIP(key); got == "" {
		t.Error("FirstEgressIP 该拿出实测 IP（救援记忆按它分节点记账）")
	}
	before := atomic.LoadInt32(calls)
	for i := 0; i < 5; i++ {
		EgressSnapshot(key)
	}
	if got := atomic.LoadInt32(calls); got != before {
		t.Errorf("缓存还新鲜却又起了 %d 次探测", got-before)
	}
	// 直连（空地址）要有自己的键，不能和某个代理共用一份答案。
	if ipKey("") != "direct" {
		t.Errorf("空地址的键该是 direct，got %q", ipKey(""))
	}
}

// 两个域名答不上时要老实标出来，而不是显示成"没有出口"。
func TestEgressSnapshotReportsFailuresInsteadOfSilence(t *testing.T) {
	stubIPFetch(t, func(candidate, url string) (string, error) {
		return "<html>nope</html>", nil
	})
	const key = "http://127.0.0.1:7897"
	EgressSnapshot(key)
	lines := waitIPs(t, key)
	for _, l := range lines {
		if l.IP == "" && l.Error == "" {
			t.Errorf("%s 既没 IP 也没说为什么", l.Label)
		}
	}
	if got := FirstEgressIP(key); got != "" {
		t.Errorf("没认出任何 IP 时该回空串，got %q", got)
	}
}

// 11-02 那条 flaky 的回归：上一支测试撒手时，后台那轮可能还在飞。下一支测试的
// setup 必须**先等它收尾再清表** —— 否则它稍后写回来的结果就落在新测试的表里，
// 表现得就像"桩没生效、真 IP 冒进来了"。
func TestNextSetupDrainsPreviousRound(t *testing.T) {
	stubIPFetch(t, func(candidate, url string) (string, error) {
		time.Sleep(60 * time.Millisecond)
		if strings.Contains(url, "cloudflare") {
			return "ip=1.2.3.4\n", nil
		}
		return "5.6.7.8\n", nil
	})
	const key = "socks5://127.0.0.1:7002"
	EgressSnapshot(key) // 起一轮就撒手，不等待（上一支测试的真实样子）

	// 下一支测试的 setup：应该先把上一轮等完，再清表。
	stubIPFetch(t, func(candidate, url string) (string, error) { return "ip=9.9.9.9\n", nil })

	// 没等干净的话，老的那轮会在 60ms 后把结果写回来。
	time.Sleep(250 * time.Millisecond) // 桩睡 60ms，窗口 ≥3 倍才容得下负载抖动
	ipMu.Lock()
	n := len(ipCache)
	ipMu.Unlock()
	if n != 0 {
		t.Fatalf("上一轮的探测结果落进了下一支测试的缓存：%d 条", n)
	}
}

// FirstEgressIPFresh 是同步补测：返回即完成，且结果写回快照缓存 —— 随后的
// FirstEgressIP（纯快照读、不等网）要能立刻看到新值。换节点（桩换值）再一轮，
// 同一个手填地址量出另一个 IP，这正是救援判决分节点记账要用的输入。
func TestFirstEgressIPFreshProbesOnceAndWritesBack(t *testing.T) {
	answer := "1.1.1.1"
	stubIPFetch(t, func(candidate, url string) (string, error) {
		return answer + "\n", nil
	})
	const key = "socks5://127.0.0.1:7897"

	if got := FirstEgressIPFresh(key); got != "1.1.1.1" {
		t.Fatalf("补测该拿到实测 IP，got %q", got)
	}
	if got := FirstEgressIP(key); got != "1.1.1.1" {
		t.Errorf("补测结果该写回快照缓存（FirstEgressIP 纯读就该看到），got %q", got)
	}

	answer = "2.2.2.2" // 他在代理客户端里换节点：地址不变，实测出口变了
	if got := FirstEgressIPFresh(key); got != "2.2.2.2" {
		t.Fatalf("换节点后再补测该拿到新 IP，got %q", got)
	}
	if got := FirstEgressIP(key); got != "2.2.2.2" {
		t.Errorf("第二轮结果也该写回，got %q", got)
	}
}

// 后台那轮被 guard 吞掉 panic 后，ipRun[key] 必须复位：否则这个出口永远"正在跑"，
// EgressSnapshot 再也发起不了新一轮、出口 IP 再也不刷新。这里钉住「标志已复位」
// 与「下一次调用能重新发起一轮」，以及失败轮不许写脏缓存。
func TestEgressSnapshotRecoversAfterProbePanic(t *testing.T) {
	calls := stubIPFetch(t, func(candidate, url string) (string, error) {
		return "ip=16.162.3.226\n", nil
	})
	const key = "socks5://127.0.0.1:7099"

	// 把 ipCache 换成 nil map：后台那轮 probeEgressIPs 正常返回后，写缓存那句
	// 会 panic —— 正落在旧实现"复位 ipRun[key]"之前，被 guard.Go 吞掉。探针自己的
	// panic 会被 probeEgressIPs 里更内层的 guard.Go 吃掉，够不到这一层。
	ipMu.Lock()
	ipCache = nil
	ipMu.Unlock()

	if got := EgressSnapshot(key); len(got) != 0 {
		t.Fatalf("首轮该立刻回空，got %v", got)
	}
	waitIPProbes() // 复位先于 ipWG.Done 执行，等完即可断言
	if got := atomic.LoadInt32(calls); got != 2 {
		t.Fatalf("两个回显该各探一次，实得 %d", got)
	}
	type state struct{ run, written bool }
	got := make(chan state, 1)
	go func() {
		ipMu.Lock()
		defer ipMu.Unlock()
		_, written := ipCache[key]
		got <- state{run: ipRun[key], written: written}
		ipCache = map[string]ipEntry{} // 恢复包变量
	}()
	select {
	case st := <-got:
		if st.run {
			t.Fatal("panic 后 ipRun[key] 没复位，这个出口再也不会重探")
		}
		if st.written {
			t.Error("panic 那轮不该写缓存（ipCache 只在成功路径写入）")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("panic 后 ipMu 没解锁，旧实现会把锁和标志一起卡死")
	}

	// 标志已复位 ⇒ 下一次调用能重新发起一轮，并最终填出结果。
	if got := EgressSnapshot(key); len(got) != 0 {
		t.Fatalf("第二轮该立刻回旧 lines（空），got %v", got)
	}
	lines := waitIPs(t, key)
	if len(lines) != 2 {
		t.Fatalf("两个回显该各留一条，实得 %v", lines)
	}
	if got := atomic.LoadInt32(calls); got != 4 {
		t.Errorf("panic 之后没能重新发起一轮：探测只跑了 %d 次", got)
	}
	if got := FirstEgressIP(key); got != "16.162.3.226" {
		t.Errorf("新轮的实测 IP 该能从快照读出来，got %q", got)
	}
	ipMu.Lock()
	run := ipRun[key]
	ipMu.Unlock()
	if run {
		t.Error("成功轮之后 ipRun[key] 没复位")
	}
}

// 量不到就回空串（调用方维持原键），但快照里要有失败行 —— "量过了、量不出"和
// "还没量"是两回事，与 TestEgressSnapshotReportsFailuresInsteadOfSilence 同口径。
func TestFirstEgressIPFreshReportsFailureAsEmpty(t *testing.T) {
	stubIPFetch(t, func(candidate, url string) (string, error) {
		return "", errors.New("回显全挂")
	})
	const key = "socks5://127.0.0.1:7898"

	if got := FirstEgressIPFresh(key); got != "" {
		t.Fatalf("量不到 IP 该回空串，got %q", got)
	}
	lines := EgressSnapshot(key)
	if len(lines) != 2 {
		t.Fatalf("两个回显该各留一条失败行，实得 %v", lines)
	}
	for _, l := range lines {
		if l.IP == "" && l.Error == "" {
			t.Errorf("%s 既没 IP 也没说为什么", l.Label)
		}
	}
}
