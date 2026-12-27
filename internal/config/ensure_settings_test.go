package config

import (
	"encoding/json"
	"os"
	"testing"
)

// 11-29 全修 P2：排查时盘上 data/settings.json 根本不存在，程序一直按
// Defaults() 跑，界面显示的 26 个值和文档里的「26 个键」都对不上。
// 首次启动要补齐一份，但绝不能覆盖用户后来改过的配置。
func TestEnsureSettingsFileCreatesOnceAndNeverOverwrites(t *testing.T) {
	tempRoot(t)
	s := Defaults()
	created, err := EnsureSettingsFile(s)
	if err != nil {
		t.Fatalf("首次落盘失败：%v", err)
	}
	if !created {
		t.Fatal("首次调用应当真的创建文件")
	}
	raw, err := os.ReadFile(SettingsFile())
	if err != nil {
		t.Fatalf("读不到落盘的设置：%v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("落盘内容不是合法 JSON：%v", err)
	}
	if len(doc) != 26 {
		t.Errorf("应当把 26 个键全部落盘，实际 %d 个", len(doc))
	}
	if doc["po_token"] != true || doc["auto_proxy"] != true {
		t.Errorf("默认值没写对：po_token=%v auto_proxy=%v", doc["po_token"], doc["auto_proxy"])
	}

	// 用户改过之后，重启不许把它冲回默认。
	if err := os.WriteFile(SettingsFile(), []byte(`{"proxy":"http://127.0.0.1:9999"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	created, err = EnsureSettingsFile(s)
	if err != nil || created {
		t.Errorf("文件已存在时该原地不动：created=%v err=%v", created, err)
	}
	if got := Load(); got.Proxy != "http://127.0.0.1:9999" {
		t.Errorf("用户的值被覆盖了：%q", got.Proxy)
	}
}
