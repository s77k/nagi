package proxy

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
)

// round 必须按 detectionKey 分轮：换设置（改代理地址、切 AutoProxy）的调用者不准
// join 别人正在飞的轮次 —— 否则他要陪旧键的探测睡满整段墙钟，拿回去的还是旧设置
// 的结论。同理，迟到的收尾也不准把别人的键盖进缓存、清掉新轮的指针（卫护）。
// 这里不跑 -race，用确定性 sleep 编排：第一轮睡 300ms，150ms 后换键起第二轮。

// stubDetectProbe 按候选值分流：含 "win-one" 的睡 d1，含 "win-two" 的立刻成功并计数。
func stubDetectProbe(t *testing.T, d1 time.Duration, probedTwo *int32) func() {
	t.Helper()
	old := probeFn
	probeFn = func(ctx context.Context, value string) (string, string) {
		switch {
		case strings.Contains(value, "win-one"):
			select {
			case <-time.After(d1):
			case <-ctx.Done():
				return "", ""
			}
			return value, "Google"
		case strings.Contains(value, "win-two"):
			atomic.AddInt32(probedTwo, 1)
			return value, "Google"
		}
		return "", ""
	}
	return func() { probeFn = old }
}

// resetDetectState 清掉缓存与轮指针。Detect 在别的测试里都是同步跑完的，
// 进来时不会有飞着的轮次；走时也把状态还干净，别污染后面的测试。
func resetDetectState(t *testing.T) {
	t.Helper()
	clear := func() {
		mu.Lock()
		cached, cachedTS, cachedKey, flight = model.ProxyInfo{}, time.Time{}, "", nil
		mu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func TestDetectRoundsStayKeyedToTheirSettings(t *testing.T) {
	oldDom := domesticProbeFn
	domesticProbeFn = func(string) (int64, bool) { return 5, true }
	defer func() { domesticProbeFn = oldDom }()

	var probedTwo int32
	defer stubDetectProbe(t, 300*time.Millisecond, &probedTwo)()
	resetDetectState(t)

	s1 := config.Defaults()
	s1.Proxy, s1.AutoProxy = "win-one", false
	s2 := config.Defaults()
	s2.Proxy, s2.AutoProxy = "win-two", false

	// 第一轮（win-one）在后台飞，300ms 才落地。
	done := make(chan model.ProxyInfo, 1)
	go func() { done <- Detect(s1, false) }()
	time.Sleep(150 * time.Millisecond) // 让它先占住 flight；负载抖动下 50ms 会失手，3 倍容错

	// 换键起第二轮：既不能 join 第一轮（否则陪睡 150ms+，还拿回 win-one 的结论），
	// 也不能被第一轮的结果抢先盖了缓存。
	start := time.Now()
	info2 := Detect(s2, false)
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Errorf("换键后不该 join 别人的轮次，自己却等了 %v", elapsed)
	}
	if info2.Proxy != "http://win-two" {
		t.Errorf("换键后该拿到自己键的结论，got %+v", info2)
	}

	// 第二轮的结论要进缓存：紧接着再问一次不再起探测。
	if n := atomic.LoadInt32(&probedTwo); n != 1 {
		t.Fatalf("win-two 应只探过一次，实际 %d", n)
	}
	if again := Detect(s2, false); again.Proxy != "http://win-two" {
		t.Errorf("缓存命中也该回同一结论，got %+v", again)
	}
	if n := atomic.LoadInt32(&probedTwo); n != 1 {
		t.Errorf("缓存还新鲜却又探了一次：%d", n)
	}

	// 等第一轮收尾，然后钉住卫护：它落地时轮指针早被 win-two 那轮换掉（并已清空），
	// 不得把 win-two 的缓存覆盖成 win-one 的结论。
	got := <-done
	if got.Proxy != "http://win-one" {
		t.Errorf("第一轮自己该拿到 win-one 的结论，got %+v", got)
	}
	mu.Lock()
	keyAfter, cachedAfter, flightAfter := cachedKey, cached, flight
	mu.Unlock()
	if keyAfter != detectionKey(s2) {
		t.Errorf("迟到的 win-one 收尾不该覆盖缓存键，got %q", keyAfter)
	}
	if cachedAfter.Proxy != "http://win-two" {
		t.Errorf("迟到的 win-one 收尾不该覆盖缓存值，got %+v", cachedAfter)
	}
	if flightAfter != nil {
		t.Errorf("两轮都收尾后不该还挂着轮指针")
	}
}

// detect(s) 在锁外裸跑，panic 被上层 recover 后 done 必须关、flight 按卫护清掉：
// 否则同键 joiner 永久挂在 <-pending.done，/api/env 的「出口探测」协程回不来。
func TestDetectPanicReleasesJoiners(t *testing.T) {
	oldDom := domesticProbeFn
	var rounds int32
	entered := make(chan struct{})
	release := make(chan struct{})
	domesticProbeFn = func(string) (int64, bool) {
		if atomic.AddInt32(&rounds, 1) == 1 {
			close(entered)
			<-release
			panic("第一轮故意炸")
		}
		return 5, true
	}
	defer func() { domesticProbeFn = oldDom }()

	var probed int32
	defer stubDetectProbe(t, 0, &probed)() // 探针立刻失败，不吃 20s 预算
	resetDetectState(t)

	s := config.Defaults()
	s.Proxy, s.AutoProxy = "win", false

	leader := make(chan struct{})
	go func() {
		defer close(leader)
		defer func() { _ = recover() }() // 模拟上层 recover，只看清理
		Detect(s, true)
	}()
	<-entered

	joining := make(chan struct{})
	joined := make(chan model.ProxyInfo, 1)
	go func() {
		close(joining)
		joined <- Detect(s, true) // force 仍 join 同键在飞轮
	}()
	<-joining
	time.Sleep(50 * time.Millisecond) // 让 joiner 稳稳落到 <-pending.done
	close(release)

	select {
	case got := <-joined:
		if got.Checked || got.Note != "" || got.Egress != "" {
			t.Errorf("panic 那轮的 joiner 该拿到零值 info（不挂死即可），got %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("panic 后同键 joiner 永久挂在 <-pending.done")
	}
	<-leader
	mu.Lock()
	f, ts, k := flight, cachedTS, cachedKey
	mu.Unlock()
	if f != nil {
		t.Error("卫护里没清掉 flight，后来者起不了新一轮")
	}
	if !ts.IsZero() || k != "" {
		t.Error("panic 轮不该把零值结论写进缓存")
	}

	// 清干净了 ⇒ 下一次调用能重新发起一轮并正常返回。
	got := Detect(s, true)
	if got.Egress != "unknown" {
		t.Errorf("没能重新发起一轮，got %+v", got)
	}
	if n := atomic.LoadInt32(&rounds); n != 2 {
		t.Errorf("detect 跑了 %d 次，期望 2", n)
	}
}
