package server

import (
	"os"
	"testing"

	"nagi/internal/config"
)

// TestMain 把整个包的默认项目根挪进临时目录（engine 包 #82 的同款沙箱）。
// 服务器包的测试会构造引擎、触发 save()/ClearList()/SweepStale()——没有这道
// 沙箱，任何一个没自带 SetRoot 的测试都会把**真实项目根**的 data/tasks.json
// 写成测试状态。10-31 实证：跑一遍 go test，把正在运行的服务的 15 条台账
// 清成了空表（并行测试对全局 Root 的 Set/恢复竞态，时序踩中真实根）。
// 各测试自己的 SetRoot 照旧覆盖它，跑完一起删。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nagi-server-root")
	if err != nil {
		panic(err)
	}
	old := config.Root
	config.SetRoot(dir)
	code := m.Run()
	config.SetRoot(old)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
