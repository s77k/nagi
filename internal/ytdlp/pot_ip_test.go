package ytdlp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"nagi/internal/config"
)

// 换节点时他手填的地址一个字不变，所以"这一轮出口 PO token 也没用"必须按**实测 IP**
// 分开记：只用地址当键，就会把旧节点的判决套到新节点上，而他撞墙后的真实动作就是
// 换节点立刻重跑（§2 第 11 条）。
func TestRescueVerdictSeparatesByObservedIP(t *testing.T) {
	tempPotRoot(t)
	url := "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	old := "socks5://127.0.0.1:7897@16.162.3.226"
	fresh := "socks5://127.0.0.1:7897@43.198.0.7"

	rememberRescue(url, old)
	if !needsRescue(url, old) {
		t.Error("同一台出口下该记住这条链接需要救援回合")
	}
	if needsRescue(url, fresh) {
		t.Error("同一个手填地址、另一个实测出口 IP，不该继承旧节点的结论")
	}

	// 没实测到 IP 时（第一切、或回显都没答）退化成只用地址，不能因此丢记账。
	noIP := "socks5://127.0.0.1:7897"
	rememberRescue(url, noIP)
	if !needsRescue(url, noIP) {
		t.Error("量不到 IP 时该照旧按地址记账")
	}
}

// dead 命中不许立刻拦：快照纪律是"绝不等网"，他换节点立刻重跑时键里往往还压着
// 旧节点的 IP —— 直接拦就把旧节点的"PO token 也没用"扣到新节点头上。所以命中时
// 先同步补测一次，量到另一个出口就换新键放行（§2 第 11 条：撞墙后的真实动作就是
// 换节点立刻重跑）。
func TestRescueGateReMeasuresBeforeBlockingOnDead(t *testing.T) {
	tempPotRoot(t)
	const raw = "socks5://127.0.0.1:7897"
	const oldKey = raw + "@16.162.3.226"
	markRescueDead(oldKey)

	old := freshEgressIP
	defer func() { freshEgressIP = old }()

	// 补测量到新节点：不拦，键换成新节点的，后续记账自然落在新键上。
	freshEgressIP = func(string) string { return "43.198.0.7" }
	key, dead := rescueGate(raw, oldKey, "16.162.3.226")
	if dead {
		t.Error("补测量到另一个出口，不该拦救援")
	}
	if key != raw+"@43.198.0.7" {
		t.Errorf("该按新节点的键继续救援，got %q", key)
	}

	// 补测还是同一个出口：维持现行判决（拦；PotTried 由调用点照旧打）。
	freshEgressIP = func(string) string { return "16.162.3.226" }
	key, dead = rescueGate(raw, oldKey, "16.162.3.226")
	if !dead || key != oldKey {
		t.Errorf("补测同 IP 该照旧拦且键不变，got key=%q dead=%v", key, dead)
	}

	// 补测也没量到（回显全挂）：不能因为量不到就放行，同样维持现行判决。
	freshEgressIP = func(string) string { return "" }
	key, dead = rescueGate(raw, oldKey, "16.162.3.226")
	if !dead || key != oldKey {
		t.Errorf("量不到 IP 该照旧拦且键不变，got key=%q dead=%v", key, dead)
	}
}

// 12-13 修正（P2 键漂移）：取键函数必须幂等、拼键只有一处，且冷启动的裸键
// 与快照落地后的 addr@IP 在读侧要被认成同一条出口。
func TestRescueKeyForIsIdempotent(t *testing.T) {
	const raw = "socks5://127.0.0.1:7897"
	const ip = "16.162.3.226"
	key := keyedEgress(raw, ip)
	if key != raw+"@"+ip {
		t.Fatalf("拼键口径不对：%q", key)
	}
	if got, gotIP := rescueKeyFor(key); got != key || gotIP != ip {
		t.Errorf("规范键再过一次取键函数不该漂移：%q / %q", got, gotIP)
	}
	if gotKey, gotIP := splitKeyedEgress(key); gotKey != key || gotIP != ip {
		t.Errorf("没认出带 IP 的规范键：%q / %q", gotKey, gotIP)
	}
	if gotKey, _ := splitKeyedEgress("http://user:pass@127.0.0.1:7897"); gotKey != "" {
		t.Error("代理 userinfo 里的 @ 不能被误认成键分隔符")
	}
	aliases := rescueKeyAliases(key)
	if len(aliases) != 2 || aliases[0] != key || aliases[1] != raw {
		t.Errorf("读侧别名该是 [规范键, 裸地址]，实际 %v", aliases)
	}
	if got := keyedEgress(raw, ""); got != raw {
		t.Errorf("量不到 IP 时该退化成裸地址，实际 %q", got)
	}
}

// needsRescue / rememberRescue / rescueGate 与落盘读侧都走同一把键：
// 冷启动按裸地址记的账，快照落地成 addr@IP 后不能变成第二套账、再付 45s 救援。
func TestRescueMemoryUsesOneKeyAcrossAllCallSites(t *testing.T) {
	tempPotRoot(t)
	const raw = "socks5://127.0.0.1:7897"
	const ip = "16.162.3.226"
	const url = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	key, keyedIP := rescueKeyFor(keyedEgress(raw, ip))
	if key != raw+"@"+ip || keyedIP != ip {
		t.Fatalf("取键函数没给出预期规范键：%q / %q", key, keyedIP)
	}

	// 同一把键：写与读一致；另一节点读不到。
	rememberRescue(url, key)
	if !needsRescue(url, key) {
		t.Error("规范键写入后该能按同一把键读到")
	}
	if other := keyedEgress(raw, "43.198.0.7"); needsRescue(url, other) {
		t.Error("换节点后不该继承旧节点的结论")
	}
	// saveLocked 只写规范键一份，把裸地址旧账并进来。
	b, err := os.ReadFile(config.PotSkipFile())
	if err != nil {
		t.Fatalf("读不到 pot_skip.json：%v", err)
	}
	var f struct {
		Egress string   `json:"egress"`
		IDs    []string `json:"ids"`
	}
	if json.Unmarshal(b, &f) != nil || f.Egress != key {
		t.Fatalf("落盘只该有一份规范键账本，实际 %q：%s", f.Egress, b)
	}
	if len(f.IDs) != 1 || f.IDs[0] != "dQw4w9WgXcQ" {
		t.Errorf("冷启动旧账要并进规范键，实际 %v", f.IDs)
	}

	// 冷启动判过「token 没用」（裸键），快照落地成规范键后 rescueGate 仍认得；
	// 补测挂在 dead 命中分支的既有设计不动，这里量不到 IP 时维持拦下。
	markRescueDead(raw)
	if !rescueDead(key) {
		t.Error("裸键的 dead 判决该能被规范键读到，否则又白付 45s 救援")
	}
	old := freshEgressIP
	defer func() { freshEgressIP = old }()
	freshEgressIP = func(string) string { return "" }
	got, dead := rescueGate(raw, key, keyedIP)
	if !dead || got != key {
		t.Errorf("同一出口的 dead 判决该维持现行键并拦下，got %q dead=%v", got, dead)
	}
}

// 落盘文件里是冷启动写的裸地址时，加载也要用同一个取键函数归一到本轮规范键。
func TestRescueLoadNormalizesStoredEgress(t *testing.T) {
	tempPotRoot(t)
	const raw = "socks5://127.0.0.1:7897"
	const url = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	b, _ := json.Marshal(map[string]any{"egress": raw, "ids": []string{"dQw4w9WgXcQ"}})
	path := config.PotSkipFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	ResetRescueMemory()
	key, _ := rescueKeyFor(raw) // 本轮真正会用的那把键（快照可能已有 IP）
	if !needsRescue(url, key) {
		t.Errorf("冷启动落盘的账该归一到本轮规范键 %q，不该重新付一轮普通解析", key)
	}
}

// 补测只准挂在 dead 命中的分支上：没命中时一毫秒网都不该等（平时解析是高频路）。
func TestRescueGatePassesThroughWithoutProbing(t *testing.T) {
	tempPotRoot(t)
	old := freshEgressIP
	defer func() { freshEgressIP = old }()
	freshEgressIP = func(string) string {
		t.Error("dead 没命中就不该发起补测")
		return "9.9.9.9"
	}
	const raw = "socks5://127.0.0.1:7897"
	const key = raw + "@16.162.3.226"
	got, dead := rescueGate(raw, key, "16.162.3.226")
	if dead || got != key {
		t.Errorf("没 dead 命中该原样放行，got key=%q dead=%v", got, dead)
	}
}
