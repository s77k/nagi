// Package proc runs external programs without flashing a console window.
package proc

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"

	"nagi/internal/guard"
)

// RunTree 起 cmd 并等它结束；ctx 到期时杀**整棵进程树**而不是只杀直子。
// Windows 的 TerminateProcess 不连带子进程：onefile 的 yt-dlp/gallery-dl _bootloader
// 会再起 python 子进程，yt-dlp 还会拉 node/ffmpeg。只杀直子时孙进程握着管道写端，
// EOF 永远不来，cmd.Wait 会挂到远超预算（孤儿继续耗网）。engine 的 startChild
// 早已用 KillTree 收尾，这里是给"起完就等输出"的探测/解析路补同一道闸。
func RunTree(ctx context.Context, cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	guard.Go("子进程超时看门狗", func() {
		select {
		case <-ctx.Done():
			KillTree(cmd.Process.Pid)
		case <-done:
		}
	})
	err := cmd.Wait()
	close(done)
	return err
}

// RunQuiet executes a command with args (never through a shell) and returns
// its exit code and combined output. Timeout maps to code 124 like timeout(1).
// env 为 nil 时继承宿主环境；版本探测这类要对便携性负责的调用方应当显式传入
// 自己的 env——宿主被剥干净（env -i/干净容器）时，onefile 打包的 yt-dlp 解包
// 需要 TMP，没有就会直接 PYI 报错（10-31 便携拷贝实测）。
func RunQuiet(name string, args []string, timeout time.Duration, env []string) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.Command(name, args...)
	if env != nil {
		cmd.Env = env
	}
	Hide(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := RunTree(ctx, cmd)
	text := strings.TrimSpace(DecodeText(buf.String()))
	if ctx.Err() == context.DeadlineExceeded {
		return 124, text
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), text
		}
		return 127, err.Error()
	}
	return 0, text
}
