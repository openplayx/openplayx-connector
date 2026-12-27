//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// nativeCommand runs the program through "service-exec", which relaxes the
// umask: media files have to be readable by the user's other programs.
func nativeCommand(path string, args []string) (string, []string) {
	executable, err := os.Executable()
	if err != nil {
		return path, args
	}
	return executable, append([]string{"service-exec", path}, args...)
}

func cmdServiceExec(args []string) error {
	if len(args) == 0 {
		return errors.New("internal command")
	}
	syscall.Umask(0o022)
	return syscall.Exec(args[0], args, os.Environ())
}

func adoptNative(*exec.Cmd) func() { return func() {} }

func endNative(cmd *exec.Cmd, force bool) {
	signal := syscall.SIGTERM
	if force {
		signal = syscall.SIGKILL
	}
	_ = syscall.Kill(-cmd.Process.Pid, signal)
}

func processCommand(pid int) string {
	if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		return strings.ReplaceAll(string(raw), "\x00", " ")
	}
	raw, _ := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	return string(raw)
}

func endLeftover(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	for deadline := time.Now().Add(nativeStopTime); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
