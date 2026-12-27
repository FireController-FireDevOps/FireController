package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// replyParts posts to a server running handler and returns the raw parts the
// reply arrived in, as a proxy in front would read them.
func replyParts(t *testing.T, handler http.HandlerFunc) []string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newHTTPServer(context.Background(), handler)
	go func() { _ = srv.Serve(listener) }()
	defer srv.Close()
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = io.WriteString(conn, "POST /mcp HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
		t.Fatal(err)
	}
	var parts []string
	buffer := make([]byte, 64<<10)
	for {
		n, err := conn.Read(buffer)
		if n > 0 {
			parts = append(parts, string(buffer[:n]))
		}
		if err == io.EOF {
			return parts
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func readReply(t *testing.T, parts []string) (*http.Response, string) {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(strings.NewReader(strings.Join(parts, ""))), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, string(body)
}

// A proxy can drop the connection right after the first part of a quick reply,
// so an agent's reply, which is flushed before its end marker, must be whole.
func TestQuickReplyArrivesWhole(t *testing.T) {
	parts := replyParts(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "data: {}\n\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Millisecond)
	})
	response, body := readReply(t, parts)
	if len(parts) != 1 || response.StatusCode != http.StatusAccepted || body != "data: {}\n\n" ||
		response.ContentLength != int64(len(body)) || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("reply came in %d parts: %q", len(parts), parts)
	}
}

func TestSlowReplyStillStreams(t *testing.T) {
	parts := replyParts(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, "first ")
		w.(http.Flusher).Flush()
		time.Sleep(10 * wholeReplyWait)
		_, _ = io.WriteString(w, "second")
	})
	if _, body := readReply(t, parts); len(parts) < 2 || !strings.Contains(parts[0], "first") ||
		strings.Contains(parts[0], "second") || body != "first second" {
		t.Fatalf("reply came as %q", parts)
	}
}

func TestLargeOrEmptyReplyIsUnchanged(t *testing.T) {
	large := strings.Repeat("x", wholeReplyBytes)
	if _, body := readReply(t, replyParts(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, large)
		_, _ = io.WriteString(w, "end")
	})); body != large+"end" {
		t.Fatalf("large reply has %d bytes", len(body))
	}
	if response, body := readReply(t, replyParts(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})); response.StatusCode != http.StatusNoContent || body != "" {
		t.Fatalf("empty reply is %d %q", response.StatusCode, body)
	}
	if parts := replyParts(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "half")
		panic(http.ErrAbortHandler)
	}); len(parts) != 0 {
		t.Fatalf("aborted reply sent %q", parts)
	}
}

// Match net/http's per-write errors against a real response writer, not the
// recorder (which does not enforce Content-Length). An error on a later
// write must not discard the bytes already accepted by the handler.
func TestWholeReplyCommittedContentLengthWriteErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		status int
		length string
		body   string
		first  error
		later  error
	}{
		{"post", http.MethodPost, http.StatusOK, "1", "a", nil, http.ErrContentLength},
		{"head", http.MethodHead, http.StatusOK, "1", "", nil, http.ErrContentLength},
		{"zero", http.MethodPost, http.StatusOK, "0", "", http.ErrContentLength, http.ErrContentLength},
		{"no content", http.MethodPost, http.StatusNoContent, "0", "", http.ErrBodyNotAllowed, http.ErrBodyNotAllowed},
		{"not modified", http.MethodPost, http.StatusNotModified, "0", "", http.ErrBodyNotAllowed, http.ErrBodyNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, buffered := range []bool{false, true} {
				t.Run(fmt.Sprintf("buffered=%v", buffered), func(t *testing.T) {
					type result struct {
						n   int
						err error
					}
					done := make(chan []result, 1)
					var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.ReadAll(r.Body)
						w.Header().Set("Content-Length", tc.length)
						w.WriteHeader(tc.status)
						// Late header edits must not change the committed bound.
						w.Header().Set("Content-Length", "99")
						var got []result
						for _, text := range []string{"a", "b", "c", ""} {
							n, err := io.WriteString(w, text)
							got = append(got, result{n, err})
						}
						done <- got
					})
					if buffered {
						handler = wholeReplies(handler)
					}
					srv := httptest.NewServer(handler)
					defer srv.Close()
					req, err := http.NewRequest(tc.method, srv.URL, strings.NewReader("{}"))
					if err != nil {
						t.Fatal(err)
					}
					res, err := srv.Client().Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					body, err := io.ReadAll(res.Body)
					if err != nil || string(body) != tc.body || res.StatusCode != tc.status {
						t.Fatalf("response body=%q status=%d err=%v; want body=%q status=%d", body, res.StatusCode, err, tc.body, tc.status)
					}
					got := <-done
					for i, want := range []error{tc.first, tc.later, tc.later, nil} {
						wantN := 0
						if i == 0 && want == nil {
							wantN = 1
						}
						if got[i].n != wantN || !errors.Is(got[i].err, want) {
							t.Fatalf("write %d = (%d, %v), want (%d, %v)", i, got[i].n, got[i].err, wantN, want)
						}
					}
				})
			}
		})
	}
}
