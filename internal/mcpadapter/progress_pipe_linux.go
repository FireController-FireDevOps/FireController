//go:build linux

package mcpadapter

import (
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"syscall"
	"time"
)

// Linux procfs reopens a pipe on a separate file description, unlike Dup or
// F_SETFL on the inherited descriptor, which would change the external host's
// blocking mode as well. If procfs or deadline support is absent, fail closed.
func reopenProgressPipe(output *os.File) *os.File {
	original, err := output.Stat()
	if err != nil || original.Mode()&os.ModeNamedPipe == 0 {
		return nil
	}
	file, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", output.Fd()), os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	info, err := file.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || !os.SameFile(original, info) ||
		file.SetWriteDeadline(time.Time{}) != nil {
		_ = file.Close()
		return nil
	}
	return file
}

// Node child_process.spawn uses a connected Unix stream socket for child
// stdio on Linux. MSG_DONTWAIT bounds this one optional send without changing
// shared file-description flags or waiting for readiness. Never use RawConn.Write
// here, since it can wait for the socket to become writable.
func socketProgressSender(output *os.File) func([]byte) (int, error) {
	info, err := output.Stat()
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return nil
	}
	raw, err := output.SyscallConn()
	if err != nil {
		return nil
	}
	supported := false
	if err = raw.Control(func(fd uintptr) {
		kind, kerr := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_TYPE)
		peer, perr := unix.Getpeername(int(fd))
		_, local := peer.(*unix.SockaddrUnix)
		supported = kerr == nil && kind == unix.SOCK_STREAM && perr == nil && local
	}); err != nil || !supported {
		return nil
	}
	return func(data []byte) (n int, err error) {
		controlErr := raw.Control(func(fd uintptr) {
			n, err = unix.SendmsgN(int(fd), data, nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
		})
		if controlErr != nil {
			return 0, controlErr
		}
		// A nonblocking send that wrote nothing can be dropped like a
		// zero-byte pipe deadline. Never retry or drop a partial frame.
		if n == 0 && (errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK)) {
			return 0, os.ErrDeadlineExceeded
		}
		return n, err
	}
}
