package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func codexPeerIsCurrentUser(fd uintptr) bool {
	cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	return err == nil && cred != nil && cred.Uid == uint32(os.Geteuid())
}
