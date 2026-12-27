package proxy

// 实测出口 IP。
//
// 为什么要它：手填地址（`127.0.0.1:1080`）在代理客户端里换节点后**字符串一个字不变**，
// 而不同域名的分流规则还可能把同一个入口拆成几个出口 —— 10-28 实测看到 43.198.x 与
// 95.40.x/HKG 两个，10-30 复测三个域名又都回到同一个 16.162.3.226。所以"我的出口是 X"
// 这句话必须拿实测值来说，而且要看清"这台客户端现在到底给几个出口"。

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/guard"
	"nagi/internal/model"
)

// ipEchoTargets 各回显一种形态：纯文本 IP 与 cloudflare 那种 `ip=` 行。
var ipEchoTargets = []struct{ url, label string }{
	{"https://www.cloudflare.com/cdn-cgi/trace", "Cloudflare"},
	{"https://api.ipify.org", "ipify"},
}

type ipEntry struct {
	lines []model.EgressLine
	at    time.Time
}

var (
	ipMu    sync.Mutex
	ipCache = map[string]ipEntry{}
	ipRun   = map[string]bool{}
	// ipWG 管"还在飞的那几轮探测"。测试换桩/清缓存前必须先把它们等完，否则
	// 飞着的那轮会在换桩之后才去拿结果，把真联网的结果写进下一个测试的缓存
	// （11-02 那条 flaky 就是这么来的：桩已换回真函数，真 IP 却冒进了下一支）。
	ipWG sync.WaitGroup
)

// waitIPProbes 等所有后台探测收尾。**只给测试用**：生产里调用点从不等待（那正是
// EgressSnapshot 的纪律）。
func waitIPProbes() { ipWG.Wait() }

// ipFetch 是给测试留的缝：真取要走真出口，单测里不许联网。
var ipFetch = func(candidate, url string) (string, error) {
	client, err := ClientFor(candidate, 4*time.Second)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", probeUA)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("来源返回 %d", resp.StatusCode)
	}
	return string(body), nil
}

// EgressSnapshot 返回这台出口最近一轮实测到的 IP。它**不等网**：/api/env 每次轮询都
// 要问，冷启动那 ~1.1 s（§7.2）不该为它付钱，所以缺了就后台补一轮，下一轮自然显示。
func EgressSnapshot(raw string) []model.EgressLine {
	key := ipKey(raw)
	ipMu.Lock()
	e, ok := ipCache[key]
	stale := !ok || time.Since(e.at) > cacheTTL
	if stale && !ipRun[key] {
		ipRun[key] = true
		cand := strings.TrimSpace(raw)
		// 本轮用哪一份取法，在起 goroutine **之前**定下来。以前是 goroutine 里
		// 现读包变量：测试把它换回真函数之后，飞到一半的那轮就真的联网去了。
		fetch := ipFetch
		ipWG.Add(1)
		guard.Go("出口 IP 回显", func() {
			defer ipWG.Done()
			// 整段收尾放进 defer：guard.Go 吞掉 panic 后若不放开 ipRun[key]，这个出口
			// 就永远"正在跑"，EgressSnapshot 再也发起不了新一轮、出口 IP 再也不刷新。
			// 后注册 ⇒ 先于 ipWG.Done 执行，waitIPProbes 等完时标志已复位。
			var lines []model.EgressLine
			probed := false
			defer func() {
				ipMu.Lock()
				defer ipMu.Unlock()
				// 复位排在写缓存之前：连同"拿到锁才写缓存"这段自己炸了也算任何路径。
				ipRun[key] = false
				if probed {
					ipCache[key] = ipEntry{lines: lines, at: time.Now()}
				}
			}()
			lines = probeEgressIPs(cand, fetch)
			probed = true
		})
	}
	ipMu.Unlock()
	return e.lines
}

// FirstEgressIP 给"这一轮出口的救援结论"当键用：换节点后同一个地址会量到不同 IP，
// 于是旧节点那句"PO token 也没用"不会套到新节点上。实测不到 IP 时回空串，键照旧。
func FirstEgressIP(raw string) string {
	for _, l := range EgressSnapshot(raw) {
		if l.IP != "" {
			return l.IP
		}
	}
	return ""
}

// FirstEgressIPFresh 在救援门槛前**同步补测一次**出口 IP，并把结果写回快照缓存。
//
// 为什么要它：救援判决（"这条出口上 PO token 也没用"）按实测 IP 分节点记账，而
// EgressSnapshot 讲究"绝不等网"—— 他换节点后立刻重跑时，快照里往往还压着旧节点
// 的缓存值，dead 判决就会把旧节点的账误扣到新节点头上。调用点（救援门槛）此刻
// 本来就要为一个网络回合付钱了，在这里量一次不违背任何"不等网"纪律；FirstEgressIP
// 与 EgressSnapshot 的口径原样不动。
//
// 纪律：
//   - 取法在 ipMu 里先定下来（fetch := ipFetch），与 EgressSnapshot 的"起轮前定取法"
//     同一条规矩，测试换桩不许被飞着的轮次穿过；
//   - 同步调用，返回即本轮完成 —— 不注册 ipWG（那是给"撒手飞在后台的轮次"用的），
//     也就没有"晚一拍写回来"的问题；
//   - 失败行也照写缓存：与 TestEgressSnapshotReportsFailuresInsteadOfSilence 同口径，
//     "量过了、量不出"和"还没量"是两回事，快照要能说出为什么；
//   - 不与 ipRun 去重：并发期间后台轮次晚一拍落盘只是刷 at（last-writer-wins），
//     两轮量的是同一堵墙，谁的结果都不算错；
//   - 不做任何时间维度的节流（§2.11 死线）：救援门槛本身就是低频路径。
//
// 两个回显目标并发各走一次（墙钟 ≤4s，ClientFor 自带 4s 硬上界），量到就回第一个
// 非空 IP，量不到回 ""（调用方维持原键）。
func FirstEgressIPFresh(raw string) string {
	key := ipKey(raw)
	ipMu.Lock()
	fetch := ipFetch
	ipMu.Unlock()

	lines := probeEgressIPs(strings.TrimSpace(raw), fetch)

	// 失败行也照写：这份缓存的意义是"最近一轮实测到了什么"，不是"最近一次成功"。
	ipMu.Lock()
	ipCache[key] = ipEntry{lines: lines, at: time.Now()}
	ipMu.Unlock()
	for _, l := range lines {
		if l.IP != "" {
			return l.IP
		}
	}
	return ""
}

// ipKey 统一变量名形态再当键：socks5://127.0.0.1:1080 与 socks5://127.0.0.1:1080/
// 不该各存一份。
func ipKey(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "direct"
	}
	return config.NormalizeProxy(v)
}

func probeEgressIPs(candidate string, fetch func(candidate, url string) (string, error)) []model.EgressLine {
	out := make([]model.EgressLine, len(ipEchoTargets))
	var wg sync.WaitGroup
	for i, t := range ipEchoTargets {
		wg.Add(1)
		guard.Go("出口 IP 单点探测", func() {
			defer wg.Done()
			line := model.EgressLine{Label: t.label}
			body, err := fetch(candidate, t.url)
			if err != nil {
				line.Error = err.Error()
			} else if ip := extractIP(body); ip != "" {
				line.IP = ip
			} else {
				line.Error = "没从回显里认出 IP"
			}
			out[i] = line
		})
	}
	wg.Wait()
	return out
}

// extractIP 认两种回显形态：整段就是一个 IP（ipify），或 cloudflare trace 那种
// 一行一个键、里面有 `ip=`。都不认的就回空串，由调用方标成"没认出"。
func extractIP(body string) string {
	s := strings.TrimSpace(body)
	if i := strings.Index(s, "ip="); i >= 0 {
		s = s[i+3:]
	}
	if j := strings.IndexAny(s, " \r\n\t&"); j >= 0 {
		s = s[:j]
	}
	s = strings.TrimRight(s, ".")
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	return ""
}
