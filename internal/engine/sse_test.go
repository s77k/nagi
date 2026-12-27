package engine

import (
	"sync"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 这两条守的是"直播一录几小时"时的推送体积。实测（12 秒采样）：
// 进度事件单条 10.6 KB，其中 9.5 KB 是日志尾巴 —— 而日志本来就有自己的事件通道，
// 等于同一份内容每秒重复发两三遍；日志事件本身又是 32 次/12 秒、每次 8 KB。
// 加在一起 37 KB/s，一小时就是上百 MB 纯推给浏览器。

// evCounter 数收到的事件。Unsubscribe 不关闭通道（emit 那边靠 default 丢事件），
// 所以监听 goroutine 只能一直挂着，计数必须自己加锁。
type evCounter struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *evCounter) add(k string) {
	c.mu.Lock()
	c.n[k]++
	c.mu.Unlock()
}

func (c *evCounter) get(k string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[k]
}

func subscribeCounting(t *testing.T, e *Engine) (*evCounter, func()) {
	t.Helper()
	ch := e.Subscribe()
	counts := &evCounter{n: map[string]int{}}
	go func() {
		for ev := range ch {
			counts.add(ev.Kind)
		}
	}()
	return counts, func() { e.Unsubscribe(ch) }
}

func TestProgressEventsDoNotCarryTheLog(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.mu.Lock()
	e.tasks["a"] = &Task{ID: "a", Status: "running",
		Log: []string{"第一行", "第二行"}, Meta: model.Meta{Live: true}}
	e.mu.Unlock()

	counts, stop := subscribeCounting(t, e)
	e.update("a", func(t *Task) { t.BytesDone = 1024 })
	time.Sleep(120 * time.Millisecond)
	stop()

	if counts.get("progress") == 0 {
		t.Fatal("没有收到 progress 事件")
	}
	// 事件已经发出去了，只能从"同一时刻的公开副本"侧面确认日志没被塞进去：
	// publicCopyLite 是这条路径唯一用的构造函数，直接验它。
	cp := publicCopy(e.tasks["a"])
	if len(cp.Log) == 0 {
		t.Fatal("用例前置条件不成立：任务本来就该有日志")
	}
	lite := publicCopyLite(e.tasks["a"])
	if len(lite.Log) != 0 {
		t.Errorf("进度事件不该带日志，实际 %d 行（每条约 500 B，直播时每秒重复发好几遍）", len(lite.Log))
	}
	// 但 REST 接口那一路必须还带，否则卡片上的「看日志」就没内容了。
	if len(cp.Log) == 0 {
		t.Error("/api/tasks 返回的副本必须保留日志")
	}
}

func TestLogEventsAreThrottled(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.mu.Lock()
	e.tasks["a"] = &Task{ID: "a", Status: "running"}
	e.mu.Unlock()

	counts, stop := subscribeCounting(t, e)
	// 模拟录制时刷屏：1 秒内 20 行输出。
	for i := 0; i < 20; i++ {
		e.setLog("a", []string{"line"})
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	first := counts.get("log")

	// 隔过节流窗口后应当还能再发：状态一直是新的，不存在"最后一帧丢掉"。
	time.Sleep(logEmitInterval)
	e.setLog("a", []string{"line"})
	time.Sleep(150 * time.Millisecond)
	stop()

	if first > 3 {
		t.Errorf("1 秒 20 行只该发 1 次左右，实际发了 %d 次", first)
	}
	if first == 0 {
		t.Fatal("一行都没发出去，节流过头了")
	}
	if counts.get("log") <= first {
		t.Errorf("过了节流窗口应当能再发一次：%d → %d", first, counts.get("log"))
	}
}
