//go:build windows

package proc

import (
	"context"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// createNoWindow suppresses the console entirely. HideWindow alone only hides
// it after creation, which Windows Terminal (the default terminal host on
// Win11) still surfaces as a popped-up window.
const createNoWindow = 0x08000000

// Hide keeps child console windows (yt-dlp / ffmpeg / node / taskkill) invisible.
func Hide(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// KillTree kills the whole process tree: cancelling yt-dlp must also take down
// the ffmpeg child it spawned, otherwise ffmpeg keeps burning bandwidth.
func KillTree(pid int) {
	if pid <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	Hide(cmd)
	_ = cmd.Run()
}
