package model

import (
	"encoding/json"
	"testing"
)

// 全仓 grep 的消费结论：下面这些字段只被后端逻辑（或针对 Go 字段的单测）读，
// web/app.js 与 extension/popup.js 对它们的 JSON key 零命中。留着字段、只把
// tag 收成 "-"，免得 /api/env 的 ProxyInfo 与 /api/parse 的 preview 继续往外
// 送一堆没人读的排障内情，也免得以后谁照着 JSON 猜契约。
//
//   - VCodec / HasDRM：gating/gating.go:96、ytdlp/ytdlp.go:98,709
//   - Availability：gating/gating.go:75
//   - Raw / PotTried：server/parse_diag.go 的诊断分流；/api/parse 的 "raw" 是
//     parse_diag.go 自己拼的 map，不来自 ProbeError 的序列化
//   - DomesticDirect / DomesticMS：proxy/proxy.go:783 的境内直连分流
//
// mustKeep 只覆盖本包这三个结构的公开键，别把它读成全仓契约。其余一律没动的
// 键（settingsResp.Rebased/RebaseFailed、FinishReport.Remuxed/Salvaged、
// Task.Verified/VerifyDelta/VerifyNote）有前端与测试消费者，分别由
// server/settings_move_test.go、engine/finish_test.go、engine/verify_test.go
// 与 provenance 的显式 map 键各自把关，不在本测试的序列化样本里。
func TestPublicJSONOmitsInternalOnlyFields(t *testing.T) {
	forbidden := []string{
		"vcodec", "has_drm", "availability", "raw", "pot_tried",
		"domestic_direct", "domestic_ms",
	}
	mustKeep := []string{
		"checked", "egress", "elapsed_ms", "probed", // /api/env
		"formats", "gating", "window", "presets", // /api/parse preview
		"code", "error", "advice", // ProbeError 的公开三件套
	}

	// 每个字段都填成"有值"，omitempty 也不会把该出现的键藏起来 —— 否则
	// 断言会在空对象上白过一遍。
	payloads := map[string]any{
		"ProxyInfo": ProxyInfo{
			Source: "system", Proxy: "http://127.0.0.1:7890", Checked: true, Note: "通",
			Egress: "direct", VPN: "TUN", Bypass: "localhost", Probed: 4, ElapsedMS: 1234,
			EgressIPs:      []EgressLine{{Label: "echo", IP: "1.2.3.4"}},
			DomesticDirect: true, DomesticMS: 147,
		},
		"Preview": Preview{
			ID: "abc", Title: "节目", Availability: "needs_auth", LiveCap: "dvr",
			Formats: []Format{{
				FormatID: "137", Label: "1080p", Detail: "x", Height: 1080,
				Kind: "video", VCodec: "avc1.640028", Size: "1MB", HasDRM: true,
			}},
			Gating:  []Hint{{Code: "login", Text: "t", Advice: "a", Action: "login"}},
			Presets: OrderedLabels{{Key: "best", Label: "最佳"}},
			Cookie:  CookieStats{Site: "youtube", Exists: true, Entries: 3},
		},
		"ProbeError": ProbeError{
			Code: "need_login", Error: "被挡", Advice: "重新导出", Raw: "ERROR: ...", PotTried: true,
		},
	}

	seen := map[string]bool{}
	for name, v := range payloads {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s 序列化失败：%v", name, err)
		}
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s 反序列化失败：%v", name, err)
		}
		collectKeys(doc, seen)
		if len(seen) == 0 {
			t.Fatalf("%s 序列化成了空对象，契约测试失去意义", name)
		}
	}
	for _, k := range forbidden {
		if seen[k] {
			t.Errorf("%q 仍在对外 JSON 里：前端 / 扩展 / 测试都不读这个键", k)
		}
	}
	for _, k := range mustKeep {
		if !seen[k] {
			t.Errorf("%q 是对外契约，不该被一起收掉", k)
		}
	}
}

// collectKeys 递归收下嵌套对象（formats / gating / egress_ips…）里的键，
// 免得 vcodec 藏在 formats 数组里就漏过去。
func collectKeys(v any, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, sub := range x {
			out[k] = true
			collectKeys(sub, out)
		}
	case []any:
		for _, sub := range x {
			collectKeys(sub, out)
		}
	}
}
