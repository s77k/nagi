//go:build !windows

package main

// 非 Windows 只有一个形态（见 §2 硬约束），但保留可编译性。

func claimRoot() (owned bool, err error) { return true, nil }
func releaseRoot()                       {}
