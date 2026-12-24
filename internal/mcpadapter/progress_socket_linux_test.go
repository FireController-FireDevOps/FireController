//go:build linux

package mcpadapter

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Node's default child_process.spawn pipe is actually an inherited blocking
// Unix stream socket; exercise the actual external host, not a Go-created pipe.
func TestStdioProgressNodeSpawnSocket(t *testing.T) {
	const child = "FC_TEST_NODE_SPAWN_PROGRESS"
	if os.Getenv(child) == "1" {
		info, err := os.Stdout.Stat()
		if err != nil || info.Mode()&os.ModeSocket == 0 {
			t.Fatalf("Node child stdout not socket: %v", err)
		}
		if err = os.Stdout.SetWriteDeadline(time.Time{}); !errors.Is(err, os.ErrNoDeadline) {
			t.Fatalf("Node stdout unexpectedly deadline-capable: %v", err)
		}
		writer, cleanup := newProgressStdioWriter(os.Stdout)
		if writer.tryProgress == nil {
			t.Fatal("socket progress fallback unavailable")
		}
		if _, err := writer.Write(progressFrame); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(resultFrame); err != nil {
			t.Fatal(err)
		}
		cleanup()
		os.Exit(0)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is not installed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	script := `const {spawn}=require('node:child_process');const child=spawn(process.argv[1],['-test.run=^TestStdioProgressNodeSpawnSocket$'],{stdio:['ignore','pipe','inherit']});child.stdout.pipe(process.stdout);child.on('error',()=>process.exitCode=1);child.on('close',(code)=>process.exitCode=code??1);`
	cmd := exec.CommandContext(ctx, node, "-e", script, os.Args[0])
	cmd.Env = append(os.Environ(), child+"=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	wire, err := cmd.Output()
	if err != nil {
		t.Fatalf("Node spawn failed: %v %s", err, stderr.String())
	}
	if !bytes.Equal(wire, append(append([]byte{}, progressFrame...), resultFrame...)) {
		t.Fatalf("Node wire received %q", wire)
	}
}

func TestStdioProgressFullBlockingUnixSocketDropsWithoutChangingFlags(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fds[0])
	output := os.NewFile(uintptr(fds[1]), "blocking-socket")
	defer output.Close()
	flags, err := unix.FcntlInt(output.Fd(), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_NONBLOCK != 0 {
		t.Fatalf("fixture not blocking: %d %v", flags, err)
	}
	writer, cleanup := newProgressStdioWriter(output)
	defer cleanup()
	if writer.tryProgress == nil {
		t.Fatal("socket fallback unavailable")
	}
	chunk := make([]byte, 4096)
	filled := 0
	for range 1024 {
		n, err := unix.SendmsgN(fds[1], chunk, nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
		filled += n
		if errors.Is(err, unix.EAGAIN) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if filled == 0 || filled >= 1024*len(chunk) {
		t.Fatalf("did not fill socket: %d", filled)
	}
	started := time.Now()
	if n, err := writer.Write(progressFrame); n != len(progressFrame) || err != nil {
		t.Fatalf("full socket progress %d %v", n, err)
	}
	if time.Since(started) > stdioProgressWriteBudget {
		t.Fatal("nonblocking socket send waited")
	}
	total := 0
	for {
		n, _, err := unix.Recvfrom(fds[0], chunk, unix.MSG_DONTWAIT)
		if errors.Is(err, unix.EAGAIN) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		total += n
	}
	if total != filled {
		t.Fatalf("late progress bytes %d vs %d", total, filled)
	}
	if _, err = writer.Write(resultFrame); err != nil {
		t.Fatal(err)
	}
	n, _, err := unix.Recvfrom(fds[0], chunk, unix.MSG_DONTWAIT)
	if err != nil || !bytes.Equal(chunk[:n], resultFrame) {
		t.Fatalf("result differs: %d %v", n, err)
	}
	if after, err := unix.FcntlInt(output.Fd(), unix.F_GETFL, 0); err != nil || after != flags {
		t.Fatalf("original socket flags changed: %d != %d, %v", after, flags, err)
	}
}

func TestStdioProgressOversizedUnixSocketDropsBeforeResult(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fds[0])
	output := os.NewFile(uintptr(fds[1]), "blocking-socket")
	defer output.Close()
	if err = unix.SetsockoptInt(fds[1], unix.SOL_SOCKET, unix.SO_SNDBUF, 4096); err != nil {
		t.Fatal(err)
	}
	writer, cleanup := newProgressStdioWriter(output)
	defer cleanup()
	if writer.tryProgress == nil {
		t.Fatal("socket fallback unavailable")
	}
	frame := []byte(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"` + strings.Repeat("x", 1<<20) + `","progress":1}}` + "\n")
	if n, err := writer.Write(frame); n != len(frame) || err != nil {
		t.Fatalf("oversized optional progress did not drop: %d %v", n, err)
	}
	if n, err := writer.Write(resultFrame); n != len(resultFrame) || err != nil {
		t.Fatalf("unrelated result unavailable %d %v", n, err)
	}
	received := make([]byte, len(resultFrame)+1)
	n, _, err := unix.Recvfrom(fds[0], received, unix.MSG_DONTWAIT)
	if err != nil || !bytes.Equal(received[:n], resultFrame) {
		t.Fatalf("result corrupted: %d %v", n, err)
	}
}
