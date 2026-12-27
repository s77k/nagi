package engine

import "testing"

// save() 在 e.mu 里拷出任务列表、出了锁才做 json.MarshalIndent。旧写法是浅拷贝：
// Log 还共用同一块底层数组，StageSpans 干脆就是同一张 map。worker 在锁内
// append(t.Log) 或写 t.StageSpans[...] 时，编码器正在读同一块内存。
// map 那一半不是"读到脏值"这么简单 —— Go 把它当 fatal error 直接终止进程，
// recover() 拦不住，长直播录到一半人就没了（同构复现见 PROJECT-STATE.md §16.2）。
//
// 这条测试是确定性的：不去赌时序，直接问快照和源对象是不是一块内存。
// 浅拷贝版本下它必红（Log[0] 会被改脏）。
func TestSaveSnapshotDetachesMutableState(t *testing.T) {
	src := &Task{ID: "x"}
	src.Log = make([]string, 0, 8)
	src.Log = append(src.Log, "第一行")
	src.StageSpans = map[string]float64{"open": 1}

	snap := saveSnapshot(src)
	src.Log = append(src.Log, "第二行")
	src.StageSpans["download"] = 2
	src.Log[0] = "被改过了"

	if len(snap.Log) != 1 {
		t.Fatalf("快照的长度跟着源对象变了：%q", snap.Log)
	}
	if snap.Log[0] != "第一行" {
		t.Fatalf("快照和源共用底层数组，读到的是改写后的值：%q", snap.Log[0])
	}
	if &snap.Log[0] == &src.Log[0] {
		t.Fatal("快照的 Log 仍指向源对象的底层数组")
	}
	if _, ok := snap.StageSpans["download"]; ok {
		t.Fatal("快照的 StageSpans 就是源对象那张 map，编码时会和写入撞车")
	}
}

// publicCopy 走同一份detach逻辑：给 UI 的那份也不能和在跑的任务共享内存，
// SSE 那个 goroutine 同样是在锁外 marshal。
func TestPublicCopyAlsoDetaches(t *testing.T) {
	src := &Task{ID: "y", StageSpans: map[string]float64{"open": 1}}
	for i := 0; i < 40; i++ {
		src.Log = append(src.Log, "行")
	}
	cp := publicCopy(src)
	src.StageSpans["download"] = 2
	src.Log[0] = "脏"

	if len(cp.Log) != 15 {
		t.Fatalf("给前端的日志尾巴应是 15 行，实际 %d", len(cp.Log))
	}
	if cp.Log[0] != "行" {
		t.Fatalf("Log 没断开：%q", cp.Log[0])
	}
	if _, ok := cp.StageSpans["download"]; ok {
		t.Fatal("StageSpans 没断开")
	}
}
