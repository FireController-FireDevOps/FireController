//go:build unix

package main

import (
	"bufio"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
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
			socket := filepath.Join(shortWakeSocketTempDir(t), "s")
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
				var experimental, initialized bool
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
						initialized = initialized || call.Method == "initialized"
						continue
					}
					seen = append(seen, call.Method)
					if call.Method == "initialize" {
						capabilities, _ := call.Params["capabilities"].(map[string]any)
						experimental = len(capabilities) == 1 && capabilities["experimentalApi"] == true
						if !experimental {
							seen = append(seen, "missing-capability")
						}
					} else if !initialized {
						seen = append(seen, "missing-initialized")
					}
					if (call.Method == "thread/resume" || call.Method == "thread/unsubscribe") && call.Params["threadId"] != tc.target {
						seen = append(seen, "wrong-target")
					}
					if call.Method == "thread/resume" && (!experimental || call.Params["excludeTurns"] != true) {
						seen = append(seen, "resume-without-history-exclusion")
						_ = rpc.write(map[string]any{"id": *call.ID, "error": map[string]any{"code": -32600, "message": "metadata-only resume requires experimental API"}})
						continue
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

func shortWakeSocketTempDir(t *testing.T) string {
	t.Helper()
	// Use the short system path, not t.TempDir's test-name component or
	// a potentially deep TMPDIR. MkdirTemp creates a private directory.
	dir, err := os.MkdirTemp("/tmp", "fcw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func TestVerifiedManagedCodexSocketUsesExactPrivateEndpoint(t *testing.T) {
	base, err := filepath.EvalSymlinks(shortWakeSocketTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	aliasDir := filepath.Join(base, "app-server-control")
	privateDir := filepath.Join(base, "p")
	for _, dir := range []string{aliasDir, privateDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(aliasDir, "app-server-control.sock")
	physical := filepath.Join(privateDir, fmt.Sprintf("%x", sha256.Sum256([]byte(alias))))
	if err := os.Symlink(physical, alias); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(alias)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := verifyManagedCodexSocket(alias, info, privateDir); got != "" ||
		!errors.Is(err, errManagedCodexSocketAbsent) || !temporaryWakeResumeFailure(err) {
		t.Fatalf("verified empty endpoint: %q, %v", got, err)
	}
	listener, err := net.Listen("unix", physical)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(physical, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := verifyManagedCodexSocket(alias, info, privateDir)
	if err != nil || got != physical {
		t.Fatalf("managed endpoint: %q, %v", got, err)
	}
	if err := os.Chmod(privateDir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyManagedCodexSocket(alias, info, privateDir); !errors.Is(err, errUnverifiedCodexSocket) || temporaryWakeResumeFailure(err) {
		t.Fatal("non-private daemon directory must remain a permanent error")
	}
	if err := os.Chmod(privateDir, 0700); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(aliasDir, "unrelated.sock")
	if err := os.Symlink(physical, unrelated); err != nil {
		t.Fatal(err)
	}
	info, err = os.Lstat(unrelated)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyManagedCodexSocket(unrelated, info, privateDir); err == nil {
		t.Fatal("unrelated alias accepted")
	}
}

func TestCodexControlSocketRequiresAnAbsoluteKnownHome(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HOME", "")
	if got := codexControlSocket(); got != "" {
		t.Fatalf("no local home should yield no control socket: %q", got)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got, want := codexControlSocket(), filepath.Join(home, ".codex", "app-server-control", "app-server-control.sock"); got != want {
		t.Fatalf("default control socket %q, want %q", got, want)
	}
	configured := t.TempDir()
	t.Setenv("CODEX_HOME", configured)
	if got, want := codexControlSocket(), filepath.Join(configured, "app-server-control", "app-server-control.sock"); got != want {
		t.Fatalf("configured control socket %q, want %q", got, want)
	}
}
