//go:build !(linux || darwin)

package main

import "context"

// Without flock the daemon cannot fence a second instance; such platforms
// run one daemon per data directory by operator configuration.
func acquireDaemonLock(context.Context, string) (func(), bool, error) { return func() {}, false, nil }

func daemonLockHeld(string) bool { return false }
