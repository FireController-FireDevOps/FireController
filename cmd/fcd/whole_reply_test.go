package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// replyConnection posts to a real handover server. The caller may read the
// HTTP response incrementally without relying on TCP read boundaries.
func replyConnection(t *testing.T, handler http.HandlerFunc) net.Conn {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newHandoverServer(context.Background(), handler)
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = io.WriteString(conn, "POST /mcp HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
		t.Fatal(err)
	}
	return conn
}

func replyParts(t *testing.T, handler http.HandlerFunc) []string {
	t.Helper()
	conn := replyConnection(t, handler)
	defer conn.Close()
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

// Observe the actual handoff to the underlying writer, not TCP segmentation.
type observedWholeReply struct {
	*httptest.ResponseRecorder
	headers int
	writes  []string
	flushes int
	flushed chan struct{}
}

func newObservedWholeReply() *observedWholeReply {
	return &observedWholeReply{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
}

func (w *observedWholeReply) WriteHeader(status int) {
	w.headers++
	w.ResponseRecorder.WriteHeader(status)
}

func (w *observedWholeReply) Write(data []byte) (int, error) {
	w.writes = append(w.writes, string(data))
	return w.ResponseRecorder.Write(data)
}

func (w *observedWholeReply) Flush() {
	w.ResponseRecorder.Flush()
	w.flushes++
	if w.flushes == 1 {
		close(w.flushed)
	}
}

// A quick response remains buffered even if the handler flushes partway
// through it. Advancing virtual time past the deadline after return also
// proves the stopped timer never touches the finished writer.
func TestQuickReplyArrivesWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		underlying := newObservedWholeReply()
		wholeReplies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, "data: {}\n")
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			time.Sleep(time.Millisecond)
			_, _ = io.WriteString(w, "\n")
			if underlying.headers != 0 || len(underlying.writes) != 0 || underlying.flushes != 0 {
				t.Fatal("quick reply escaped before handler finished")
			}
		})).ServeHTTP(underlying, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}")))
		time.Sleep(2 * wholeReplyWait)
		response := underlying.Result()
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || underlying.headers != 1 || len(underlying.writes) != 1 ||
			underlying.flushes != 0 || response.StatusCode != http.StatusAccepted ||
			string(body) != "data: {}\n\n" || response.ContentLength != int64(len(body)) ||
			response.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("quick reply split: status=%d headers=%d writes=%q flushes=%d body=%q err=%v",
				response.StatusCode, underlying.headers, underlying.writes, underlying.flushes, body, err)
		}
	})
}

// The fallback is bounded from the first write, including handlers that
// never explicitly flush. A later Flush cannot extend the original wait.
func TestWholeReplyFallbackStartsWithFirstBufferedWrite(t *testing.T) {
	for _, explicitFlush := range []bool{false, true} {
		name := "no_flush"
		if explicitFlush {
			name = "later_flush"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				underlying := newObservedWholeReply()
				wholeReplies(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					started := time.Now()
					_, _ = io.WriteString(w, "first ")
					if explicitFlush {
						time.Sleep(wholeReplyWait / 2)
						w.(http.Flusher).Flush()
					}
					select {
					case <-underlying.flushed:
						if elapsed := time.Since(started); elapsed != wholeReplyWait {
							t.Fatalf("fallback at %v, want %v", elapsed, wholeReplyWait)
						}
						if underlying.headers != 1 || len(underlying.writes) != 1 || underlying.writes[0] != "first " {
							t.Fatalf("first buffered body not flushed: %q", underlying.writes)
						}
					case <-time.After(2 * wholeReplyWait):
						t.Fatal("fallback did not flush while handler was waiting")
					}
					_, _ = io.WriteString(w, "second")
				})).ServeHTTP(underlying, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}")))
				if underlying.headers != 1 || underlying.flushes != 1 || len(underlying.writes) != 2 ||
					underlying.Body.String() != "first second" {
					t.Fatalf("slow reply not streamed: %q", underlying.writes)
				}
			})
		})
	}
}

func TestSlowReplyStillStreams(t *testing.T) {
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	conn := replyConnection(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, "first ")
		w.(http.Flusher).Flush()
		<-release // The client must receive the first body before we write the second.
		_, _ = io.WriteString(w, "second")
	})
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	first := make([]byte, len("first "))
	if _, err := io.ReadFull(response.Body, first); err != nil || string(first) != "first " {
		t.Fatalf("first body did not arrive while handler waited: %q %v", first, err)
	}
	close(release)
	released = true
	if rest, err := io.ReadAll(response.Body); err != nil || string(rest) != "second" {
		t.Fatalf("rest of streamed reply: %q %v", rest, err)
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
}

// An abort before the fallback deadline must not hand a partial reply to
// the underlying writer. Virtual time distinguishes it from an abort after
// streaming has legitimately started, regardless of scheduler delays.
func TestWholeReplyAbortedBeforeFallbackSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		underlying := newObservedWholeReply()
		recovered := func() (value any) {
			defer func() { value = recover() }()
			wholeReplies(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "half")
				panic(http.ErrAbortHandler)
			})).ServeHTTP(underlying, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}")))
			return nil
		}()
		if recovered != http.ErrAbortHandler {
			t.Fatalf("abort did not propagate: %v", recovered)
		}
		// Even after the original deadline, a stopped timer cannot use the writer.
		time.Sleep(2 * wholeReplyWait)
		if underlying.headers != 0 || len(underlying.writes) != 0 || underlying.flushes != 0 {
			t.Fatalf("aborted reply escaped: headers=%d writes=%q flushes=%d",
				underlying.headers, underlying.writes, underlying.flushes)
		}
	})
}

func TestWholeReplyInformationalDoesNotCommitFinal(t *testing.T) {
	parts := replyParts(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Link", "</one>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Set("X-Info", "second")
		w.WriteHeader(http.StatusProcessing)
		w.Header().Del("X-Info")
		w.Header().Set("X-Final", "before")
		w.WriteHeader(http.StatusCreated)
		w.Header().Set("X-Final", "late")
		_, _ = io.WriteString(w, "created")
	})
	reader := bufio.NewReader(strings.NewReader(strings.Join(parts, "")))
	for _, status := range []int{http.StatusEarlyHints, http.StatusProcessing, http.StatusCreated} {
		response, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != status {
			t.Fatalf("reply status=%d want=%d body=%q err=%v", response.StatusCode, status, body, err)
		}
		switch status {
		case http.StatusEarlyHints:
			if response.Header.Get("Link") != "</one>; rel=preload" || len(body) != 0 {
				t.Fatal(response.Header, string(body))
			}
		case http.StatusProcessing:
			if response.Header.Get("X-Info") != "second" || response.Header.Get("Link") != "" || len(body) != 0 {
				t.Fatal(response.Header, string(body))
			}
		case http.StatusCreated:
			if string(body) != "created" || response.Header.Get("X-Final") != "before" ||
				response.Header.Get("Link") != "" || response.Header.Get("X-Info") != "" {
				t.Fatal(response.Header, string(body))
			}
		}
	}
	// 101 uses the final-status path, unlike the ordinary 1xx replies.
	underlying := newObservedWholeReply()
	wholeReplies(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusSwitchingProtocols)
		w.WriteHeader(http.StatusCreated)
		if underlying.headers != 0 {
			t.Fatal("101 took the interim response path")
		}
	})).ServeHTTP(underlying, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}")))
	if underlying.Code != http.StatusSwitchingProtocols || underlying.headers != 1 {
		t.Fatal("101 final status lost", underlying.Code, underlying.headers)
	}
}

// The native server can choose chunked framing if the real whole-reply
// timer flushes before the handler returns. Permit that only for automatic
// lengths; explicit lengths and codings must still match exactly.
func matchesWholeReplyWireFraming(response *http.Response, length int64, encoding string, automaticMayStream bool) bool {
	gotEncoding := strings.Join(response.TransferEncoding, ",")
	return response.ContentLength == length && gotEncoding == encoding ||
		automaticMayStream && response.ContentLength == -1 && gotEncoding == "chunked"
}

func TestWholeReplyAutomaticFramingMayStream(t *testing.T) {
	for _, tc := range []struct {
		name      string
		headers   http.Header
		length    int64
		encoding  string
		automatic bool
	}{
		{"absent", nil, -1, "chunked", true},
		{"nil", http.Header{"Transfer-Encoding": nil}, -1, "chunked", true},
		{"empty", http.Header{"Transfer-Encoding": []string{}}, -1, "chunked", true},
		{"blank", http.Header{"Transfer-Encoding": []string{""}}, -1, "chunked", true},
		{"explicit length", http.Header{"Content-Length": []string{"4"}}, 4, "", false},
		{"identity", http.Header{"Transfer-Encoding": []string{"identity"}}, -1, "", false},
		{"chunked", http.Header{"Transfer-Encoding": []string{"chunked"}}, -1, "chunked", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			released := false
			defer func() {
				if !released {
					close(release)
				}
			}()
			conn := replyConnection(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				for name, values := range tc.headers {
					w.Header()[name] = values
				}
				_, _ = io.WriteString(w, "body")
				// The network reader observes headers only after the timer
				// flushes, while this handler is still waiting.
				<-release
			})
			response, err := http.ReadResponse(bufio.NewReader(conn), nil)
			close(release)
			released = true
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil || string(body) != "body" || response.StatusCode != http.StatusOK ||
				!matchesWholeReplyWireFraming(response, tc.length, tc.encoding, false) {
				t.Fatalf("unexpected streamed framing: body=%q length=%d encoding=%v err=%v", body, response.ContentLength, response.TransferEncoding, err)
			}
			if tc.automatic && (!matchesWholeReplyWireFraming(response, 4, "", true) ||
				matchesWholeReplyWireFraming(response, 4, "", false)) {
				t.Fatal("automatic framing exception did not require authorization by the caller")
			}
		})
	}
}

func TestWholeReplyExplicitContentLengthSuppression(t *testing.T) {
	for _, tc := range []struct {
		name    string
		present bool
		values  []string
		length  int64
	}{
		{"absent", false, nil, 4},
		{"explicit", true, []string{"4"}, 4},
		{"nil", true, nil, -1},
		{"empty", true, []string{}, -1},
		{"blank", true, []string{""}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				if tc.present {
					w.Header()["Content-Length"] = tc.values
				}
				_, _ = io.WriteString(w, "body")
			})
			// Observe the buffered handoff independently of socket scheduling.
			synctest.Test(t, func(t *testing.T) {
				underlying := newObservedWholeReply()
				wholeReplies(handler).ServeHTTP(underlying, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}")))
				response := underlying.Result()
				defer response.Body.Close()
				if underlying.headers != 1 || underlying.flushes != 0 || len(underlying.writes) != 1 ||
					response.ContentLength != tc.length {
					t.Fatalf("buffered Content-Length = %d, want %d; headers=%v", response.ContentLength, tc.length, response.Header)
				}
				if tc.present {
					values, ok := response.Header["Content-Length"]
					if !ok || len(values) != len(tc.values) || strings.Join(values, ",") != strings.Join(tc.values, ",") {
						t.Fatalf("explicit Content-Length declaration changed: %v", response.Header)
					}
				}
			})
			// The underlying net/http server still chooses the actual wire framing.
			response, body := readReply(t, replyParts(t, handler))
			encoding := ""
			if tc.length < 0 {
				encoding = "chunked"
			}
			if body != "body" || !matchesWholeReplyWireFraming(response, tc.length, encoding, !tc.present) {
				t.Fatalf("wire framing changed: body=%q length=%d encoding=%v", body, response.ContentLength, response.TransferEncoding)
			}
		})
	}
}

func TestWholeReplyBufferedTrailersAndHeaderSnapshot(t *testing.T) {
	for _, declared := range []bool{false, true} {
		name := "late_prefix_only"
		if declared {
			name = "declared_and_prefix"
		}
		t.Run(name, func(t *testing.T) {
			// The instrumented writer proves this is the buffered path even
			// if the real network test runs under scheduler delay.
			synctest.Test(t, func(t *testing.T) {
				underlying := newObservedWholeReply()
				wholeReplies(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if declared {
						w.Header().Add("Trailer", "x-result, X-Removed")
					}
					w.Header().Set("X-Ordinary", "initial")
					_, _ = io.WriteString(w, "body")
					w.Header().Set("X-Ordinary", "late")
					if declared {
						w.Header().Set("X-Result", "one")
						w.Header().Add("X-Result", "two")
						w.Header().Del("X-Removed")
					}
					w.Header().Set(http.TrailerPrefix+"X-Late", "late value")
					if underlying.headers != 0 || underlying.flushes != 0 || len(underlying.writes) != 0 {
						t.Fatal("buffered reply escaped early")
					}
				})).ServeHTTP(underlying, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}")))
				response := underlying.Result()
				response.Body.Close()
				if underlying.headers != 1 || len(underlying.writes) != 1 || response.Header.Get("Content-Length") != "" ||
					response.Header.Get("X-Ordinary") != "initial" || response.Trailer.Get("X-Late") != "late value" {
					t.Fatal("buffered trailer or ordinary header changed", response.Header, response.Trailer)
				}
				if declared && strings.Join(response.Trailer.Values("X-Result"), ",") != "one,two" {
					t.Fatal("declared trailer values lost", response.Trailer)
				}
			})

			response, body := readReply(t, replyParts(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				if declared {
					w.Header().Add("Trailer", "x-result, X-Removed")
				}
				w.Header().Set("X-Ordinary", "initial")
				_, _ = io.WriteString(w, "body")
				w.Header().Set("X-Ordinary", "late")
				if declared {
					w.Header().Set("X-Result", "one")
					w.Header().Add("X-Result", "two")
					w.Header().Del("X-Removed")
				}
				w.Header().Set(http.TrailerPrefix+"X-Late", "late value")
			}))
			if body != "body" || response.ContentLength != -1 ||
				len(response.TransferEncoding) != 1 || response.TransferEncoding[0] != "chunked" ||
				response.Header.Get("X-Ordinary") != "initial" || response.Trailer.Get("X-Late") != "late value" ||
				(declared && strings.Join(response.Trailer.Values("X-Result"), ",") != "one,two") {
				t.Fatalf("wire trailers lost: body=%q headers=%v trailers=%v transfer=%v", body, response.Header, response.Trailer, response.TransferEncoding)
			}
		})
	}
}

func TestWholeReplyStreamingPreservesFinalTrailers(t *testing.T) {
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	conn := replyConnection(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Trailer", "X-Result")
		w.Header().Set("X-Ordinary", "initial")
		w.Header().Set(http.TrailerPrefix+"X-Removed", "old")
		_, _ = io.WriteString(w, "first ")
		w.(http.Flusher).Flush()
		<-release
		w.Header().Set("X-Ordinary", "late")
		w.Header().Set("X-Result", "complete")
		w.Header().Del(http.TrailerPrefix + "X-Removed")
		w.Header().Set(http.TrailerPrefix+"X-Late", "late value")
		_, _ = io.WriteString(w, "second")
	})
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	first := make([]byte, len("first "))
	if _, err := io.ReadFull(response.Body, first); err != nil || string(first) != "first " {
		t.Fatal(string(first), err)
	}
	close(release)
	released = true
	rest, err := io.ReadAll(response.Body)
	if err != nil || string(rest) != "second" || response.ContentLength != -1 ||
		response.Header.Get("X-Ordinary") != "initial" || response.Trailer.Get("X-Result") != "complete" ||
		response.Trailer.Get("X-Late") != "late value" || response.Trailer.Get("X-Removed") != "" {
		t.Fatalf("streamed trailer or header mismatch: body=%q headers=%v trailers=%v err=%v", rest, response.Header, response.Trailer, err)
	}
}

func TestWholeReplyBodyLimitClosesUnfinishedChunkedUpload(t *testing.T) {
	jsonHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := core.ReadJSON(w, r, &struct{}{}); err != nil {
			core.WriteError(w, err)
			return
		}
		t.Error("oversized JSON accepted")
	})
	proxyHandler := limitProxyBodies(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			var limitErr *http.MaxBytesError
			if !errors.As(err, &limitErr) {
				t.Errorf("unexpected proxy body error: %v", err)
			}
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		t.Error("oversized proxy body accepted")
	}))
	for _, tc := range []struct {
		name     string
		handler  http.Handler
		gzip     bool
		size     int
		status   int
		wantBody string
	}{
		{"json", jsonHandler, false, (256 << 10) + 1, http.StatusBadRequest, "validation_failed"},
		{"gzip-json", core.CompressJSON(jsonHandler), true, (256 << 10) + 1, http.StatusBadRequest, "validation_failed"},
		{"proxy", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Model arrival on the external listener without relying on a non-loopback test interface.
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.0.2.1")}))
			proxyHandler.ServeHTTP(w, r)
		}), false, proxyBodyBytes + 1, http.StatusRequestEntityTooLarge, "body too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(wholeReplies(tc.handler))
			// The client deadline must precede any server-side body drain timeout.
			server.Config.ReadTimeout = 15 * time.Second
			server.Start()
			defer server.Close()
			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			accept := ""
			if tc.gzip {
				accept = "Accept-Encoding: gzip\r\n"
			}
			// Send only one chunk over the limit. Intentionally leave the upload open,
			// omitting the terminating zero-size chunk and any remaining request data.
			if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: test\r\nTransfer-Encoding: chunked\r\n%s\r\n%x\r\n%s\r\n", accept, tc.size, strings.Repeat("x", tc.size)); err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("size-limit reply not delivered while upload remains open: %v", err)
			}
			defer resp.Body.Close()
			var body io.Reader = resp.Body
			if tc.gzip {
				if resp.Header.Get("Content-Encoding") != "gzip" {
					t.Fatal("response lost gzip encoding")
				}
				compressed, err := gzip.NewReader(body)
				if err != nil {
					t.Fatal(err)
				}
				defer compressed.Close()
				body = compressed
			}
			data, err := io.ReadAll(body)
			if err != nil || resp.StatusCode != tc.status || !resp.Close || !strings.Contains(string(data), tc.wantBody) {
				t.Fatalf("size-limit response: status=%d close=%v body=%q err=%v", resp.StatusCode, resp.Close, data, err)
			}
		})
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

// An explicit transfer coding controls framing; nil/empty declarations,
// like an absent declaration, do not inhibit net/http's automatic length.
func TestWholeReplyCommittedTransferEncoding(t *testing.T) {
	for _, tc := range []struct {
		name     string
		present  bool
		values   []string
		length   int64
		encoding string
	}{
		{"absent", false, nil, 4, ""},
		{"nil", true, nil, 4, ""},
		{"empty", true, []string{}, 4, ""},
		{"blank", true, []string{""}, 4, ""},
		{"identity", true, []string{"identity"}, -1, ""},
		{"chunked", true, []string{"chunked"}, -1, "chunked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				if tc.present {
					w.Header()["Transfer-Encoding"] = tc.values
				}
				w.WriteHeader(http.StatusOK)
				// Only the coding committed with the status counts.
				if tc.length < 0 {
					w.Header().Del("Transfer-Encoding")
				} else {
					w.Header().Set("Transfer-Encoding", "identity")
				}
				_, _ = io.WriteString(w, "body")
			})
			for _, buffered := range []bool{false, true} {
				t.Run(fmt.Sprintf("buffered=%v", buffered), func(t *testing.T) {
					var serve http.Handler = handler
					if buffered {
						serve = wholeReplies(serve)
					}
					srv := httptest.NewServer(serve)
					defer srv.Close()
					res, err := srv.Client().Post(srv.URL, "application/json", strings.NewReader("{}"))
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					body, err := io.ReadAll(res.Body)
					if err != nil || string(body) != "body" || res.StatusCode != http.StatusOK ||
						!matchesWholeReplyWireFraming(res, tc.length, tc.encoding, buffered && tc.length >= 0) {
						t.Fatalf("wire body=%q status=%d length=%d encoding=%v err=%v; want length=%d encoding=%q",
							body, res.StatusCode, res.ContentLength, res.TransferEncoding, err, tc.length, tc.encoding)
					}
				})
			}
			// Prove the buffered handoff itself does not create a conflicting
			// Content-Length, even if net/http would suppress that conflict.
			synctest.Test(t, func(t *testing.T) {
				underlying := newObservedWholeReply()
				wholeReplies(handler).ServeHTTP(underlying, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
				res := underlying.Result()
				defer res.Body.Close()
				if underlying.headers != 1 || underlying.flushes != 0 || len(underlying.writes) != 1 ||
					res.ContentLength != tc.length {
					t.Errorf("buffered Content-Length=%d want=%d, headers=%v", res.ContentLength, tc.length, res.Header)
				}
			})
		})
	}
}
