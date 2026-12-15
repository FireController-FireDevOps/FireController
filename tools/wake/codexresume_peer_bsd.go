//go:build darwin || freebsd

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func codexPeerIsCurrentUser(fd uintptr) bool {
	cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	return err == nil && cred != nil && cred.Uid == uint32(os.Geteuid())
}
