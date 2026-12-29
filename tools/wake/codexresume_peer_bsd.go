//go:build darwin || freebsd

package main

import (
	"golang.org/x/sys/unix"
)

func codexPeerIsUser(fd uintptr, uid int) bool {
	cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	return err == nil && cred != nil && cred.Uid == uint32(uid)
}
