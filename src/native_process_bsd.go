//go:build !windows && !linux

package main

import (
	"os/exec"
	"syscall"
)

func prepareNative(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
