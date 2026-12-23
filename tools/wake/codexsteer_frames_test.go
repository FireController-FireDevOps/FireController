package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppServerReadMessageRefusesInvalidFrames(t *testing.T) {
	long := append([]byte{0x89, 126, 0, 126}, bytes.Repeat([]byte{'p'}, 126)...)
	for _, c := range []struct {
		name  string
		frame []byte
		want  string
	}{
		{"control frame over 125 bytes", long, "invalid app-server control frame"},
		{"fragmented control frame", []byte{0x09, 1, 'p'}, "invalid app-server control frame"},
		{"continuation without a start", []byte{0x80, 1, 'a'}, "continuation without a fragmented text message"},
		{"text inside a fragmented message", []byte{0x01, 1, 'a', 0x81, 1, 'b'}, "text frame interrupted"},
		{"binary frame", []byte{0x82, 1, 'a'}, "unsupported app-server frame opcode"},
		{"reserved opcode", []byte{0x83, 0}, "unsupported app-server frame opcode"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := &frameSink{}
			rpc := &appServerRPC{conn: w, reader: bufio.NewReader(bytes.NewReader(c.frame))}
			got, err := rpc.readMessage(maxAppServerMessageBytes)
			if got != nil || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("read = %q, %v; want error %q", got, err, c.want)
			}
			if w.written.Len() != 0 {
				t.Fatal("answered an invalid frame")
			}
		})
	}
}

type frameSink struct {
	net.Conn
	written bytes.Buffer
}

func (w *frameSink) Write(p []byte) (int, error) { return w.written.Write(p) }

// listenAppServer accepts one connection and lets serve answer the upgrade.
func listenAppServer(t *testing.T, serve func(net.Conn, *http.Request)) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "s.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		request, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		serve(conn, request)
	}()
	return socket
}

func TestDialAppServerRefusesWrongWebSocketAccept(t *testing.T) {
	socket := listenAppServer(t, func(conn net.Conn, _ *http.Request) {
		fmt.Fprint(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: bm90IHRoZSBhbnN3ZXI=\r\n\r\n")
		_, _ = conn.Read(make([]byte, 1))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	rpc, err := dialAppServer(ctx, socket)
	if err == nil {
		rpc.Close()
		t.Fatal("accepted an upgrade that did not answer this request's key")
	}
	if !strings.Contains(err.Error(), "app-server upgrade") {
		t.Fatalf("err = %v", err)
	}
}

func TestDialAppServerStopsOnCancelWithoutDeadline(t *testing.T) {
	held := make(chan struct{})
	t.Cleanup(func() { close(held) })
	socket := listenAppServer(t, func(net.Conn, *http.Request) { <-held })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		rpc, err := dialAppServer(ctx, socket)
		if err == nil {
			rpc.Close()
		}
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a cancelled dial succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel did not end a blocked upgrade read")
	}
}
