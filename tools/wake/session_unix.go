//go:build unix

package main

import "syscall"

func sessionRunning(pid int) bool {
	if pid <= 0 || pid > 1<<31-1 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
