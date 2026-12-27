package ytdlp

import (
	"encoding/json"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/proxy"
)

// rescueBudget is the PO-token round's own timeout, independent of the probe
// budget. The rescue pass skips the watch page and talks to the player API
// directly, so it either answers in a few seconds or the egress is hopeless —
// letting it inherit the full 240 s doubled the worst-case wait for a link that
// was going to fail anyway.
const rescueBudget = 45 * time.Second

// maxRescueIDs bounds the persisted list; a few dozen blocked links is all a
// session ever needs, and the file should stay readable by eye.
const maxRescueIDs = 200

// youtubeID picks the 11-character video id out of the URL shapes YouTube uses.
var youtubeID = regexp.MustCompile(`(?:v=|youtu\.be/|/shorts/|/live/|/embed/)([A-Za-z0-9_-]{11})`)

// potState carries everything learned about the PO-token rescue pass: which
// videos needed it, and which egress made that verdict. Both are keyed by
// egress on purpose — switching proxy nodes invalidates the whole history, and
// a stale "this one is blocked" note would keep skipping the fast path forever.
type potState struct {
	mu      sync.Mutex
	needs   map[string]bool
	deadFor map[string]bool
	loaded  bool
}

var pot = &potState{}

type potFile struct {
	Egress string   `json:"egress"`
	IDs    []string `json:"ids"`
	// Saved 是这份结论落盘的时刻（Unix 秒）。救援结论只是缓存：出口会漂、
	// bot 判定会变，14 天后整份作废重探 —— 也顺带兜住"文件被手改过却没触发
	// 任何清缓存动作"的情况（此前失效条件偏窄的账，10-31 收）。
	Saved float64 `json:"saved_at,omitempty"`
}

// rescueTTLSec 救援记忆的有效期。过期不是错：多花一次普通解析回合而已。
const rescueTTLSec = 14 * 86400

func videoKey(target string) string {
	if m := youtubeID.FindStringSubmatch(target); m != nil {
		return m[1]
	}
	return ""
}

// rescueKeyFor 是全包**唯一**的救援记忆取键函数：needsRescue、rememberRescue、
// forgetRescue、markRescueDead、rescueDead、rescueGate 与落盘加载都只认它的结果。
//
// 12-13 修正（P2 键漂移）：以前 probeViaYtdlp 现算一遍 "addr@IP"（快照可能是空
// 的，冷启动首解析退化成裸 addr），rescueGate 又在补测到新节点时手工拼一次，而
// pot.saveLocked 按单一 egress 覆盖整份 pot_skip.json —— 同一出口于是有两套账，
// 刚判过「token 没用」又要再付 45s 救援。现在键的拼装只剩 keyedEgress 一处，
// 取键只剩本函数一处，读侧统一走 rescueKeyAliases 兼容冷启动的裸键。
//
// ⚠ 纯快照读（proxy.FirstEgressIP → EgressSnapshot，**绝不等网**）：不许把 4s
// 同步补测挪到这条热路径；唯一允许的补测仍在 rescueGate 的 dead 命中分支（§7.8）。
// 入参既可以是选路后的裸出口地址，也可以是已经带实测 IP 的规范键；后者原样
// 返回，保证幂等 —— 调用方在本轮里算一次、传下去，不会二次读快照把键改回去。
func rescueKeyFor(egress string) (key, keyedIP string) {
	egress = strings.TrimSpace(egress)
	if k, ip := splitKeyedEgress(egress); k != "" {
		return k, ip
	}
	if ip := proxy.FirstEgressIP(egress); ip != "" {
		return keyedEgress(egress, ip), ip
	}
	return egress, ""
}

// keyedEgress 是 "addr@IP" 的唯一拼装点；ip 为空时退化成裸地址。
func keyedEgress(raw, ip string) string {
	raw = strings.TrimSpace(raw)
	if ip == "" {
		return raw
	}
	return raw + "@" + ip
}

// splitKeyedEgress 认出已带实测 IP 的规范键（IPv4 / IPv6 都算）。代理地址本身
// 可能带 '@'（userinfo），所以只认尾段能解析成 IP 的那种。
func splitKeyedEgress(s string) (string, string) {
	i := strings.LastIndex(s, "@")
	if i <= 0 || i == len(s)-1 {
		return "", ""
	}
	ip := s[i+1:]
	if net.ParseIP(ip) == nil {
		return "", ""
	}
	return s, ip
}

// rescueKeyAliases 给出读侧要认的等价键：addr@IP 与冷启动时还没量到 IP 的裸
// addr 是同一条出口的两套账。写侧只写规范键，靠 saveLocked 把旧账并进去。
// dead 侧认裸键是安全的：rescueGate 命中后仍会先同步补测一次出口，换过节点
// 就换成新键放行，不会把旧节点的判决扣到新节点上（§2.11 / §7.8 原设计不动）。
func rescueKeyAliases(key string) []string {
	out := []string{key}
	if _, ip := splitKeyedEgress(key); ip != "" {
		out = append(out, key[:len(key)-len(ip)-1])
	}
	return out
}

// loadLocked reads the persisted verdicts once per process. Callers hold mu.
func (p *potState) loadLocked() {
	if p.loaded {
		return
	}
	p.loaded = true
	p.needs = map[string]bool{}
	p.deadFor = map[string]bool{}
	raw, err := os.ReadFile(config.PotSkipFile())
	if err != nil {
		return
	}
	var f potFile
	if json.Unmarshal(raw, &f) != nil {
		return
	}
	if f.Saved > 0 && float64(time.Now().Unix())-f.Saved > rescueTTLSec {
		return // 过期结论当没有：needs 留空，下一轮救援自己会把新结论写回来
	}
	// 文件里存的 egress 可能是冷启动时写的裸地址，也可能已带 IP。用同一个
	// 取键函数把它归一到本轮会用的那把键上，免得重启后又读出第二套账。
	key, _ := rescueKeyFor(f.Egress)
	for _, id := range f.IDs {
		p.needs[key+"\x00"+id] = true
	}
}

func (p *potState) saveLocked(egress string) {
	// 只按规范键写一份 pot_skip.json，但裸地址键里那些冷启动旧账要一起并进来，
	// 否则下一次以带 IP 的键落盘就把它们整份覆盖掉（同一出口两套账的根因）。
	prefixes := make([]string, 0, 2)
	for _, k := range rescueKeyAliases(egress) {
		prefixes = append(prefixes, k+"\x00")
	}
	ids := make([]string, 0, len(p.needs))
	for k := range p.needs {
		for _, pre := range prefixes {
			if strings.HasPrefix(k, pre) {
				ids = append(ids, k[len(pre):])
				break
			}
		}
	}
	if len(ids) > maxRescueIDs {
		ids = ids[len(ids)-maxRescueIDs:]
	}
	raw, err := json.MarshalIndent(potFile{Egress: egress, IDs: ids, Saved: float64(time.Now().Unix())}, "", " ")
	if err != nil {
		return
	}
	// data/ normally exists (EnsureDirs runs at startup), but this is a cache and
	// losing it silently beats failing a parse over a missing folder.
	_ = config.WriteFileAtomic(config.PotSkipFile(), raw, 0o644) // 原子写 + 自己补目录
}

// needsRescue says whether this link is known to parse only with the rescue
// pass, so the plain round can be skipped entirely.
func needsRescue(target, egress string) bool {
	id := videoKey(target)
	if id == "" {
		return false
	}
	pot.mu.Lock()
	defer pot.mu.Unlock()
	pot.loadLocked()
	for _, k := range rescueKeyAliases(egress) {
		if pot.needs[k+"\x00"+id] {
			return true
		}
	}
	return false
}

// rememberRescue records that the rescue pass is what made this link parse.
func rememberRescue(target, egress string) {
	id := videoKey(target)
	if id == "" {
		return
	}
	pot.mu.Lock()
	defer pot.mu.Unlock()
	pot.loadLocked()
	pot.needs[egress+"\x00"+id] = true
	for _, k := range rescueKeyAliases(egress)[1:] {
		delete(pot.needs, k+"\x00"+id)
	}
	pot.saveLocked(egress)
}

// forgetRescue drops the note after the rescue pass itself failed: the link is
// not token-fixable, and keeping it would skip the fast path for nothing.
func forgetRescue(target, egress string) {
	id := videoKey(target)
	if id == "" {
		return
	}
	pot.mu.Lock()
	defer pot.mu.Unlock()
	pot.loadLocked()
	for _, k := range rescueKeyAliases(egress) {
		delete(pot.needs, k+"\x00"+id)
	}
	pot.saveLocked(egress)
}

// markRescueDead says "on this egress, a PO token does not help" — the verdict
// that used to be repaid on every single parse and every retry.
func markRescueDead(egress string) {
	pot.mu.Lock()
	defer pot.mu.Unlock()
	pot.loadLocked()
	pot.deadFor[egress] = true
	for _, k := range rescueKeyAliases(egress)[1:] {
		delete(pot.deadFor, k)
	}
}

func rescueDead(egress string) bool {
	pot.mu.Lock()
	defer pot.mu.Unlock()
	pot.loadLocked()
	for _, k := range rescueKeyAliases(egress) {
		if pot.deadFor[k] {
			return true
		}
	}
	return false
}

// ResetRescueMemory forgets the session verdicts. Call it whenever the egress
// may have changed (settings saved, proxy re-detected) so a node switch gets a
// fresh chance instead of inheriting "token useless".
func ResetRescueMemory() {
	pot.mu.Lock()
	defer pot.mu.Unlock()
	pot.deadFor = nil
	pot.loaded = false
}
