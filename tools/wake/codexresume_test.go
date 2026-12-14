//go:build unix

package main

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestLocalResumeOnlyUsesSelectedExistingChat(t *testing.T) {
	for _, tc := range []struct {
		target  string
		want    []string
		resumed bool
	}{
		{"loaded", []string{"initialize", "thread/loaded/list"}, false},
		{"unloaded", []string{"initialize", "thread/loaded/list", "thread/resume", "thread/unsubscribe"}, true},
	} {
		t.Run(tc.target, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "s")
			ls, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer ls.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			done := make(chan []string, 1)
			go func() {
				var seen []string
				defer func() { done <- seen }()
				conn, e := ls.Accept()
				if e != nil {
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				reader := bufio.NewReader(conn)
				req, e := http.ReadRequest(reader)
				if e != nil {
					return
				}
				a := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(a[:]))
				rpc := &appServerRPC{conn: conn, reader: reader}
				for {
					raw, e := rpc.read()
					if e != nil {
						return
					}
					var call struct {
						ID     *int
						Method string
						Params map[string]any
					}
					if json.Unmarshal(raw, &call) != nil {
						return
					}
					if call.ID == nil {
						continue
					}
					seen = append(seen, call.Method)
					if (call.Method == "thread/resume" || call.Method == "thread/unsubscribe") && call.Params["threadId"] != tc.target {
						seen = append(seen, "wrong-target")
					}
					if call.Method == "thread/resume" && call.Params["excludeTurns"] != true {
						seen = append(seen, "received-history")
					}
					result := map[string]any{"data": []string{"loaded"}}
					if rpc.write(map[string]any{"id": *call.ID, "result": result}) != nil {
						return
					}
				}
			}()
			got, err := loadCodexThread(ctx, socket, tc.target)
			if err != nil || got != tc.resumed {
				t.Fatalf("resume=%v err=%v", got, err)
			}
			select {
			case seen := <-done:
				if !reflect.DeepEqual(seen, tc.want) {
					t.Fatalf("calls=%v want=%v", seen, tc.want)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}
