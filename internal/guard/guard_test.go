package guard

import (
	"testing"
	"time"
)

// Wrap 必须把 panic 吃掉：windowsgui 进程没有 stderr，未捕获的 panic 会
// 让整个程序（含在录的任务）无声消失。
func TestWrapRecoversPanic(t *testing.T) {
	ran := false
	Wrap("单测", func() {
		ran = true
		panic("boom")
	})()
	if !ran {
		t.Fatal("fn 根本没执行")
	}
}

// Go 起的是新协程；panic 之后 fn 里的 defer 仍必须跑完 —— 各处 WaitGroup
// 与"运行中"标志位都挂在那些 defer 上，漏一个就会把调用方挂死。
func TestGoRecoversAndRunsDeferredCleanup(t *testing.T) {
	done := make(chan struct{})
	Go("单测", func() {
		defer close(done)
		panic("boom")
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("panic 后协程没跑完，WaitGroup 会挂死")
	}
}
