package ytdlp

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"nagi/internal/config"
	"nagi/internal/model"
)

// 钉住导出签名：server 域并行接入 ProbeWithContext 时按这个形状调用，
// 原来的 Probe 仍是不带 ctx 的薄包装，其它调用点零改动。
var (
	_ func(string, config.Settings, time.Duration) (*model.Preview, map[string]any, *model.ProbeError)                  = Probe
	_ func(context.Context, string, config.Settings, time.Duration) (*model.Preview, map[string]any, *model.ProbeError) = ProbeWithContext
)

// sleeperEnv 让测试二进制自己扮成「跑很久的 yt-dlp」：TestMain 在 m.Run 之前
// 拦下，随后 probeOnce 的 ctx 一取消，proc.RunTree 的 KillTree 就该把它收掉。
// config.ChildEnvFor 只剥代理 / PYTHON / TMP 那几组，这个变量会照常传给子进程。
const sleeperEnv = "NAGI_TEST_PROBE_SLEEPER"

func TestMain(m *testing.M) {
	if os.Getenv(sleeperEnv) == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func sleeperSettings() config.Settings {
	return config.Settings{YtdlpCmd: []string{os.Args[0], "-test.run=^$"}}
}

// /api/parse 断开客户端仍跑满的根因：probeOnce 以前用
// context.WithTimeout(context.Background(), timeout)，请求 ctx 根本进不来。
// 现在 ctx 取消后必须及时返回，且**不能**被当成「解析超时」话术。
func TestProbeWithContextReturnsPromptlyOnCancel(t *testing.T) {
	tempPotRoot(t)
	t.Setenv(sleeperEnv, "1")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, _, fail := ProbeWithContext(ctx, "https://example.com/watch?v=x", sleeperSettings(), 30*time.Second)
	elapsed := time.Since(start)
	if elapsed > 6*time.Second {
		t.Errorf("客户端取消后应及时收掉 yt-dlp 进程树，实际等了 %s", elapsed)
	}
	if fail == nil {
		t.Fatal("取消也要回一个 ProbeError，不能回 (nil,nil,nil) 让调用方当成功")
	}
	if fail.Code == "timeout" || strings.Contains(fail.Error, "解析超时") || strings.Contains(fail.Advice, "重试或换节点") {
		t.Errorf("客户端取消不是解析超时：%s / %s / %s", fail.Code, fail.Error, fail.Advice)
	}
	if fail.Code != "canceled" {
		t.Errorf("该单独归为 canceled，实际 %s", fail.Code)
	}
}

// 12-13 复查修正：取消过的 ctx 不能污染救援记忆（rescuePass 曾无差别
// markRescueDead + forgetRescue，导致同出口后续被 rescueGate 判 dead，
// 还落盘删掉 pot_skip.json 里的 needsRescue 条目）。
func TestRescuePassCancelDoesNotPoisonRescueMemory(t *testing.T) {
	tempPotRoot(t)
	const url = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	const egress = "socks5://127.0.0.1:7897@16.162.3.226"
	rememberRescue(url, egress)
	before, err := os.ReadFile(config.PotSkipFile())
	if err != nil {
		t.Fatalf("先落一份 needsRescue 账本：%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, fail := rescuePass(ctx, url, config.Settings{}, time.Second, egress)
	if fail == nil || fail.Code != "canceled" {
		t.Fatalf("取消的救援轮该回 canceled，实际 %+v", fail)
	}
	if rescueDead(egress) {
		t.Error("取消不是「这条出口 token 没用」的证据，不该置 dead")
	}
	if !needsRescue(url, egress) {
		t.Error("取消不该抹掉已有的救援记忆")
	}
	after, err := os.ReadFile(config.PotSkipFile())
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("取消不该改写 pot_skip.json：err=%v 前=%s 后=%s", err, before, after)
	}
}

// 直接走 probeViaYtdlp：取消时不 merge 成第一遍的诊断，也不碰记忆。
func TestProbeViaYtdlpCancelDoesNotMerge(t *testing.T) {
	tempPotRoot(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, fail := probeViaYtdlp(ctx, "https://example.com/watch?v=x", config.Settings{}, time.Second)
	if fail == nil || fail.Code != "canceled" || strings.Contains(fail.Error, "解析超时") {
		t.Errorf("取消该原样返回 canceled，不该 merge 成超时/其它诊断：%+v", fail)
	}
}

// 区分两种到期：自己的预算跑完仍然是「解析超时」，别被上面的取消分支吞掉。
func TestProbeWithContextDeadlineIsStillTimeout(t *testing.T) {
	tempPotRoot(t)
	t.Setenv(sleeperEnv, "1")
	_, _, fail := ProbeWithContext(context.Background(), "https://example.com/watch?v=x",
		sleeperSettings(), time.Second)
	if fail == nil || fail.Code != "timeout" || fail.Error != "解析超时" {
		t.Errorf("预算到期仍应报解析超时，实际 %+v", fail)
	}
}
