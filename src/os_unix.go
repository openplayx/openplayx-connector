//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func privateUmask()                { syscall.Umask(0o077) }
func protectStateDir(string) error { return nil }
func detachCommand(cmd *exec.Cmd)  { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
func lockFile(path string, nonblock bool) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	flags := syscall.LOCK_EX
	if nonblock {
		flags |= syscall.LOCK_NB
	}
	if err = syscall.Flock(int(file.Fd()), flags); err != nil {
		file.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); file.Close() }, nil
}

// restoreOwnership keeps a service-owned directory readable by the service
// after a root CLI command wrote files into it.
func restoreOwnership(directory string) {
	if os.Geteuid() != 0 {
		return
	}
	info, err := os.Stat(directory)
	if err != nil {
		return
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid == 0 {
		return
	}
	_ = chownTree(directory, int(stat.Uid), int(stat.Gid))
}

// ownerOf returns the uid that owns path, or -1.
func ownerOf(path string) int {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(stat.Uid)
	}
	return -1
}

// isMount reports whether path lives on another file system than its parent.
// In a container that tells a volume from the image, whose files are lost
// with the container.
func isMount(path string) bool {
	var own, parent syscall.Stat_t
	return syscall.Stat(path, &own) == nil && syscall.Stat(filepath.Dir(path), &parent) == nil && own.Dev != parent.Dev
}

func syncDir(directory string) error {
	descriptor, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer descriptor.Close()
	return descriptor.Sync()
}

func desktopInstallMarker() (func(), error) { return func() {}, nil }

// freeSpace returns the bytes available to unprivileged writers.
func freeSpace(directory string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(directory, &stat); err != nil {
		return 0, err
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), nil
}

// dropPrivileges permanently switches every thread to an ordinary account.
func dropPrivileges(uid, gid int) error {
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return err
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	if err := syscall.Setuid(uid); err != nil {
		return err
	}
	if syscall.Setuid(0) == nil {
		return syscall.EPERM
	}
	return nil
}
