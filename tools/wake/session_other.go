//go:build !unix

package main

// There is no Unix session liveness probe on this platform.
func sessionRunning(int) bool { return false }
