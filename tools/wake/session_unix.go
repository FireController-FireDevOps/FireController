//go:build unix

package main

import "syscall"

func sessionRunning(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}
