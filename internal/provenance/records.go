// Package provenance 收拢 data/provenance/*.json 出处记录的读取骨架。
//
// 原先 engine/repairDests、engine/hasRecordFor、server/handleFiles 各写了一遍
// 「ReadDir → 滤 .json → ReadFile → Unmarshal → 跳过坏文件」的循环，只在解码
// 目标（struct / map）和后续处理上分叉。过滤口径一旦只改其中一处，三处对
// 「什么算一条记录」的判断就会漂：素材库显示一条、引擎却认为没记录，于是
// 重试时补出重复出处。这里把口径钉成一份，调用方只负责各自的后处理。
//
// 包刻意不 import config：调用方传目录进来，迭代器自身可独立测试，也避免
// 与 config.ProvenanceDir() 形成依赖环。
package provenance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Entry 是一条出处记录。ID 是去掉 .json 后的文件名，与 /api/cover、
// DELETE /api/files/{id} 用的记录编号一致；Data 是解码后的原始对象，调用方
// 按需取字段并自行加工（例如把 output 折成当前绝对路径）。
type Entry struct {
	ID   string // 去掉 .json 后的记录编号，与封面/删除接口一致
	Name string // 磁盘上的原始文件名，按原名读写时保真大小写
	Data map[string]any
}

// Each 按 os.ReadDir 的顺序（文件名升序）遍历 dir 下的 *.json 记录，逐个交给
// fn；fn 返回 false 时立即停止。以下情形一律跳过，与原三处逐字一致：
// 目录不存在或读不了、子目录、后缀不是 .json（大小写不敏感）、文件读失败、
// 内容不是 JSON 对象或解析失败。额外跳过 JSON 字面量 null —— 它解析成 nil
// map，旧 handleFiles 会对 nil map 写 rec["id"] 而 panic（HTTP handler 虽有
// recover，/api/files 仍会整块 500），这里从口径上断掉。
//
// 返回值为实际交给 fn 的记录数，便于调用方判断「一条都没有」的分支。
func Each(dir string, fn func(Entry) bool) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, ent := range entries {
		ext := filepath.Ext(ent.Name())
		if ent.IsDir() || !strings.EqualFold(ext, ".json") || len(ent.Name()) == len(ext) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		var rec map[string]any
		if json.Unmarshal(raw, &rec) != nil || rec == nil {
			continue
		}
		n++
		if !fn(Entry{
			ID:   strings.TrimSuffix(ent.Name(), ext),
			Name: ent.Name(),
			Data: rec,
		}) {
			return n
		}
	}
	return n
}

// Field 取记录里的字符串字段；缺字段、类型不符、空串一律返回 ""。
// 三处调用方都在做同一件断言，收在这里免得各处对 nil 的处理不一致。
func Field(e Entry, key string) string {
	v, _ := e.Data[key].(string)
	return v
}
