//go:build !linux && !darwin && !freebsd

package main

// Do not send a thread ID through a transport without an authenticated peer.
// The already queued wake remains available when the chat is next opened.
func codexPeerIsUser(uintptr, int) bool { return false }
