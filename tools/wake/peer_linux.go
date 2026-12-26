package main

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func peerUID(conn syscall.RawConn) (uid int, err error) {
	controlErr := conn.Control(func(fd uintptr) {
		var peer *unix.Ucred
		if peer, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			uid = int(peer.Uid)
		}
	})
	if controlErr != nil {
		return 0, controlErr
	}
	return uid, err
}
