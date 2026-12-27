package main

import (
	"strings"
	"testing"

	"nagi/internal/config"
)

// 互斥把手按项目根派生：大小写折叠后稳定、不同根不同名。
func TestRootMutexName(t *testing.T) {
	orig := config.Root
	defer func() { config.Root = orig }()

	config.Root = `D:\Work\Nagi`
	a := rootMutexName()
	config.Root = `d:\WORK\nagi` // Windows 不分大小写，得是同一把
	b := rootMutexName()
	if a != b {
		t.Fatalf("大小写不同被判成两把：%q vs %q", a, b)
	}
	if !strings.HasPrefix(a, "Local\\nagi.root.") {
		t.Fatalf("名字形状不对：%q", a)
	}
	config.Root = `D:\Work\Nagi-copy`
	if rootMutexName() == a {
		t.Fatal("不同项目根拿到了同一把互斥")
	}
}

// 把手就是存活证明：第一次能拿到，同进程第二次必须看到"已存在"。
// 若项目根的互斥已被运行中的 nagi.exe 握着（go test 与服务同根跑），第一次
// claim 就该是 false——那正是闸在正确工作，跳过而不是报错。
func TestClaimRootExclusive(t *testing.T) {
	releaseRoot()
	owned, err := claimRoot()
	if err != nil {
		t.Skipf("互斥 API 不可用：%v", err)
	}
	if !owned {
		t.Skip("项目根互斥被运行中的实例持有——闸在工作，跳过本测")
	}
	owned, err = claimRoot()
	if err != nil {
		t.Fatalf("第二次 claim 报错：%v", err)
	}
	if owned {
		t.Fatal("同一根被同进程连续拿到两次——闸没起作用")
	}
}

// TestRestartCount 钉住进程重启的**次数上限**。
// 这条必须钉死：窗口打不开时我们会重新拉起自己，计数一旦失灵就是无限重启 ——
// 真缺 WebView2 Runtime 的机器上会变成反复拉起进程，比掉回浏览器糟得多。
// 用环境变量记次数（子进程天然继承），所以这三个用例覆盖的是「读得对不对」：
// 空 / 非法 / 负数 一律当作 0（没重启过），正常数字原样返回。
func TestRestartCount(t *testing.T) {
	cases := []struct {
		env  string
		want int
	}{
		{"", 0},
		{"0", 0},
		{"1", 1},
		{"2", 2},
		{"abc", 0},
		{"-1", 0},
		{"3.5", 0},
	}
	for _, c := range cases {
		t.Setenv("NAGI_RESTART", c.env)
		if got := restartCount(); got != c.want {
			t.Errorf("NAGI_RESTART=%q -> %d，期望 %d", c.env, got, c.want)
		}
	}
	// 边界：达到上限后不再重启（循环条件 attempt <= maxWindowRestart）
	if maxWindowRestart < 1 {
		t.Error("maxWindowRestart 至少要是 1，否则等于完全不重试")
	}
	if maxWindowRestart > 3 {
		t.Errorf("maxWindowRestart=%d 偏大：真缺运行时会让人干等太久", maxWindowRestart)
	}
}
