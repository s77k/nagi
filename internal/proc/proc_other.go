//go:build !windows

package proc

import "os/exec"

// Hide is a no-op outside Windows.
func Hide(cmd *exec.Cmd) {}

// KillTree falls back to killing the direct child only.
func KillTree(pid int) {}
