//go:build !windows

package power

import (
	"errors"
	"os/exec"
	"strconv"
)

// ScheduleShutdown powers off after delaySec seconds (Linux/macOS best effort).
func ScheduleShutdown(delaySec int) error {
	if delaySec < 60 {
		delaySec = 60
	}
	if p, err := exec.LookPath("systemctl"); err == nil {
		return exec.Command(p, "poweroff").Run()
	}
	if p, err := exec.LookPath("shutdown"); err == nil {
		return exec.Command(p, "-h", "+"+strconvMinutes(delaySec)).Run()
	}
	return errors.New("此系统不支持自动关机")
}

// Suspend is unsupported outside Windows; the UI reports the error.
func Suspend() error { return errors.New("此系统不支持自动睡眠") }

func strconvMinutes(sec int) string {
	m := sec / 60
	if m < 1 {
		m = 1
	}
	return strconv.Itoa(m)
}
