//go:build windows

package power

import (
	"fmt"
	"os/exec"
	"strconv"
	"time"

	"nagi/internal/guard"
	"nagi/internal/proc"
)

// shutdownReason is shown by Windows on the countdown dialog so the user knows
// which app asked for the shutdown.
const shutdownReason = "nagi：任务已取完"

// ScheduleShutdown asks Windows to power off after delaySec seconds. The delay
// honours the system's shutdown policy; there is no in-app cancel — the setting
// is off by default and the countdown lives in OS land.
func ScheduleShutdown(delaySec int) error {
	if delaySec < 0 {
		delaySec = 0
	}
	if delaySec > 24*3600 {
		delaySec = 24 * 3600
	}
	cmd := exec.Command("shutdown", "/s", "/t", strconv.Itoa(delaySec), "/c", shutdownReason)
	proc.Hide(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v %s", err, string(out))
	}
	return nil
}

// Suspend puts the machine to sleep. SetSuspendState is preferred over raw APIs
// because it honours the system's hibernate/standby policy.
//
// The request is deliberately not waited on: once the machine suspends, the
// child process never returns, so blocking here would hang the app. We give it
// a moment to fail loudly, then report success.
func Suspend() error {
	script := "[Console]::OutputEncoding=[Text.Encoding]::UTF8;" +
		"Add-Type -AssemblyName System.Windows.Forms;" +
		"[System.Windows.Forms.Application]::SetSuspendState('Suspend',$false,$false)"
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	proc.Hide(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	guard.Go("睡眠命令回收", func() { _ = cmd.Wait() })
	time.Sleep(1500 * time.Millisecond)
	return nil
}
