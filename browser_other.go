//go:build !windows

package main

import (
	"os/exec"
	"runtime"

	"nagi/internal/proc"
)

func launch(pageURL string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", pageURL)
	} else {
		cmd = exec.Command("xdg-open", pageURL)
	}
	proc.Hide(cmd)
	return cmd.Start()
}

func notifyOpenFailure(pageURL string, cause error) {}
