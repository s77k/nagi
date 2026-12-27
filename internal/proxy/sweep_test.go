package proxy

import (
	"context"
	"testing"
	"time"
)

// 早退要同时满足两件事，两条各有一个用例：
//   1. 结论不变 —— 胜者永远是"优先级最高的那个成功者"，不能因为谁先跑完就变；
//   2. 时间省下来 —— 胜负一定之后不再等剩下的候选。
// 只测第 2 条会放过"抢跑改了结果"这种真事故。

// stubProbe 按候选值决定行为：value 里带 "win" 的成功，带数字的是要睡的毫秒数。
func stubProbe(t *testing.T, sleep map[string]time.Duration) func() {
	t.Helper()
	old := probeFn
	probeFn = func(ctx context.Context, value string) (string, string) {
		if d, ok := sleep[value]; ok {
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return "", ""
			}
		}
		if len(value) >= 3 && value[:3] == "win" {
			return value, "Google"
		}
		return "", ""
	}
	return func() { probeFn = old }
}

func cands(vals ...string) []candidate {
	out := make([]candidate, 0, len(vals))
	for _, v := range vals {
		out = append(out, candidate{source: "测试", value: v})
	}
	return out
}

// 胜负一定之后就该收手。sweep 的硬保证是时间，不是探测个数：胜者一确定立即
// cancel，还在飞的探测被 ctx 当场剪断（win-late 那 2 秒就是这么省掉的）；
// 槽位外排队的候选再过 ctx.Err() 检查时不再起飞。elapsed < 1s 钉的就是这两条。
// 探了几个不钉：12 支协程同时起飞，谁赶在 cancel 前过检查是调度竞态，probed
// 只是展示文案用的信息字段（环境体检「N 个候选，X 秒」）。候选数多于槽位
// （真实 15/8）是为了让「排队 → 再检查 ctx」这条路径真实存在。
func TestSweepStopsOnceDecided(t *testing.T) {
	vals := []string{}
	for i := 0; i < 12; i++ {
		vals = append(vals, "fail-"+string(rune('a'+i)))
	}
	vals[0] = "win-first" // 最高优先级，立刻成功
	vals[10] = "win-late" // 要睡 2 秒（cancel 及时的话这点等待被 ctx 当场剪掉，落在哪一波都不影响耗时）

	restore := stubProbe(t, map[string]time.Duration{"win-late": 2 * time.Second})
	defer restore()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	start := time.Now()
	win, _, _ := sweep(ctx, cancel, cands(vals...))
	elapsed := time.Since(start)

	if win != 0 {
		t.Errorf("胜者应是优先级最高的成功者，实际 %d", win)
	}
	if elapsed > time.Second {
		t.Errorf("胜负已定却还在等后面的候选：耗时 %v", elapsed)
	}
}

// 结论不能因为快慢而改变：第 0 项慢但成功，第 1 项瞬间成功 —— 仍然必须是 0 赢。
// 这条是防止"早退"退化成"谁先回来谁赢"。
func TestSweepKeepsPriorityOverSpeed(t *testing.T) {
	restore := stubProbe(t, map[string]time.Duration{"win-slow": 150 * time.Millisecond})
	defer restore()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	win, _, _ := sweep(ctx, cancel, cands("win-slow", "win-fast"))
	if win != 0 {
		t.Errorf("先跑完的低优先级候选抢走了结果，胜者=%d", win)
	}
}

// 前面全失败、只有最后一个成功时，必须等前面的都出结果 —— 不能提前放弃。
func TestSweepWaitsForHigherPriorityBeforeSettling(t *testing.T) {
	restore := stubProbe(t, map[string]time.Duration{"fail": 150 * time.Millisecond})
	defer restore()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	win, results, _ := sweep(ctx, cancel, cands("fail", "fail", "win-last"))
	if win != 2 {
		t.Fatalf("只有最后一项可达，胜者应是 2，实际 %d", win)
	}
	if results[0] != "" || results[1] != "" {
		t.Error("失败的候选被当成了成功")
	}
}

// 全军覆没时不该早退（没有任何可定的胜负），而且要把每个候选都探过。
func TestSweepProbesEverythingWhenAllFail(t *testing.T) {
	restore := stubProbe(t, nil)
	defer restore()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	list := cands("fail-a", "fail-b", "fail-c")

	win, _, probed := sweep(ctx, cancel, list)
	if win != -1 {
		t.Errorf("全部失败却选出了胜者 %d", win)
	}
	if probed != len(list) {
		t.Errorf("全失败时应当把每个候选都探一遍：%d / %d", probed, len(list))
	}
}
