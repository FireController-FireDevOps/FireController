package main

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type trackedAppServerConn struct {
	net.Conn
	closes   atomic.Int64
	deadline time.Time
}

func (c *trackedAppServerConn) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

func (c *trackedAppServerConn) SetDeadline(at time.Time) error {
	c.deadline = at
	return c.Conn.SetDeadline(at)
}

// Read only the ordinary upgrade and send the one syntactically valid server
// response needed to reach an idle, initialized fake peer.
func fakeAppServerUpgrade(conn net.Conn, reader *bufio.Reader) error {
	req, err := http.ReadRequest(reader)
	if err != nil {
		return err
	}
	accept := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	_, err = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(accept[:]))
	return err
}

func initializeFakeAppServer(conn net.Conn, reader *bufio.Reader) error {
	if err := fakeAppServerUpgrade(conn, reader); err != nil {
		return err
	}
	rpc := &appServerRPC{conn: conn, reader: reader}
	if _, err := rpc.read(); err != nil {
		return err
	}
	const response = `{"jsonrpc":"2.0","id":1,"result":{}}`
	if _, err := conn.Write(append([]byte{0x81, byte(len(response))}, response...)); err != nil {
		return err
	}
	_, err := rpc.read() // initialized notification
	return err
}

func TestAppServerExplicitCancellationAfterDial(t *testing.T) {
	for _, phase := range []string{"upgrade", "rpc"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, server := net.Pipe()
				defer client.Close()
				defer server.Close()
				ctx, cancel := context.WithCancel(t.Context()) // no I/O deadline
				defer cancel()
				ready := make(chan error, 1)
				go func() {
					reader := bufio.NewReader(server)
					if phase == "upgrade" {
						_, err := http.ReadRequest(reader)
						ready <- err
						return // leave the socket open without writing a response
					}
					if err := initializeFakeAppServer(server, reader); err != nil {
						ready <- err
						return
					}
					rpc := &appServerRPC{conn: server, reader: reader}
					_, err := rpc.read() // ordinary read-only request, no response
					ready <- err
				}()
				result := make(chan error, 1)
				go func() {
					rpc, err := initializeAppServer(ctx, client)
					if err == nil {
						defer rpc.Close()
						err = rpc.call("thread/loaded/list", map[string]any{}, nil)
					}
					result <- err
				}()
				synctest.Wait()
				select {
				case err := <-ready:
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("ordinary request never reached the idle peer")
				}
				cancel()
				synctest.Wait()
				select {
				case err := <-result:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("canceled %s returned %v", phase, err)
					}
				default:
					t.Fatalf("canceled %s remained blocked", phase)
				}
			})
		})
	}
}

func TestAppServerKeepsCallerDeadlineAndDropsCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer server.Close()
		observed := &trackedAppServerConn{Conn: client}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		deadline, _ := ctx.Deadline()
		defer cancel()
		// A peer that never reads blocks the HTTP upgrade write itself.
		if rpc, err := initializeAppServer(ctx, observed); rpc != nil ||
			(!errors.Is(err, context.DeadlineExceeded) && !isAppServerTimeout(err)) {
			t.Fatalf("deadline did not stop upgrade: rpc=%v err=%v", rpc, err)
		}
		if !observed.deadline.Equal(deadline) || time.Now().Before(deadline) {
			t.Fatalf("I/O deadline=%v now=%v want=%v", observed.deadline, time.Now(), deadline)
		}
	})

	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer server.Close()
		observed := &trackedAppServerConn{Conn: client}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			reader := bufio.NewReader(server)
			_, _ = http.ReadRequest(reader)
			// A complete ordinary non-upgrade response ends initialization.
			_, _ = fmt.Fprint(server, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
		}()
		if rpc, err := initializeAppServer(ctx, observed); rpc != nil || err == nil {
			t.Fatalf("unexpected initialization: rpc=%v err=%v", rpc, err)
		}
		cancel()
		synctest.Wait()
		if n := observed.closes.Load(); n != 1 {
			t.Fatalf("failed upgrade left cancellation callback registered: closes=%d", n)
		}
	})
}

func TestAppServerNormalCloseDropsCancellationCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer server.Close()
		observed := &trackedAppServerConn{Conn: client}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ready := make(chan error, 1)
		go func() {
			ready <- initializeFakeAppServer(server, bufio.NewReader(server))
		}()
		rpc, err := initializeAppServer(ctx, observed)
		if err != nil {
			t.Fatal(err)
		}
		if err := <-ready; err != nil {
			t.Fatal(err)
		}
		if err := rpc.Close(); err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()
		if n := observed.closes.Load(); n != 1 {
			t.Fatalf("normal close left cancellation callback registered: closes=%d", n)
		}
	})
}

func isAppServerTimeout(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}
