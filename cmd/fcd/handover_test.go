package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHandoverGateReportsReadyOnlyAfterPreflightAndHoldsRequests(t *testing.T) {
	gate := newHandoverGate(time.Second)
	get := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		gate.ServeHTTP(recorder, httptest.NewRequest("GET", path, nil))
		return recorder
	}
	if code := get("/readyz").Code; code != 503 {
		t.Fatal("ready before the read-only preflight passed", code)
	}
	if code := get("/healthz").Code; code != 200 {
		t.Fatal("not live while preparing", code)
	}
	gate.standby()
	if code := get("/readyz").Code; code != 200 {
		t.Fatal("standby successor did not report ready", code)
	}
	held := make(chan *httptest.ResponseRecorder, 1)
	go func() { held <- get("/api/v1/instance") }()
	select {
	case <-held:
		t.Fatal("request answered before the daemon opened")
	case <-time.After(50 * time.Millisecond):
	}
	gate.open(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	select {
	case response := <-held:
		if response.Code != 204 {
			t.Fatal("held request did not reach the daemon", response.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("held request was not released")
	}
	if code := get("/readyz").Code; code != 204 {
		t.Fatal("open gate still answers readiness itself", code)
	}

	slow := newHandoverGate(20 * time.Millisecond)
	slow.standby()
	recorder := httptest.NewRecorder()
	slow.ServeHTTP(recorder, httptest.NewRequest("GET", "/api/v1/instance", nil))
	if recorder.Code != 503 || recorder.Header().Get("Retry-After") != "1" {
		t.Fatal("expired hold was not a retryable 503", recorder.Code, recorder.Header())
	}
}

// The held request never reaches an application handler, so the server must
// deliver the retryable response without waiting for the rest of its upload.
func TestHandoverExpiredHoldRespondsBeforeIncompleteUpload(t *testing.T) {
	gate := newHandoverGate(30 * time.Millisecond)
	gate.budget = 200 * time.Millisecond
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHandoverServer(t.Context(), gate)
	server.Start()
	defer server.Close()

	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// Keep the upload open: no EOF, no remaining body, and no expectation
	// header that would let net/http skip its ordinary request-body drain.
	if _, err := io.WriteString(conn, "POST /held HTTP/1.1\r\nHost: localhost\r\nContent-Length: 10\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal("expired hold lost its response to an incomplete upload:", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusServiceUnavailable ||
		response.Header.Get("Retry-After") != "1" || !response.Close ||
		!strings.Contains(string(body), "service_starting") {
		t.Fatalf("expected complete retryable response and closed connection, got %d %v %q (%v)", response.StatusCode, response.Header, body, err)
	}
}

// holdDeadlineWriter observes the real writer's deadline update inside the hold
// path, rather than assuming the test request arrived before a timer fired.
type holdDeadlineWriter struct {
	http.ResponseWriter
	observed func()
}

func (w holdDeadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w holdDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
	if err == nil {
		w.observed()
	}
	return err
}

// On 24 Dec 2026 a request held through a handover canceled the ingress's
// pooled connection ten seconds later, and every request reusing it got a 503.
func TestHeldRequestLeavesItsConnectionUsable(t *testing.T) {
	gate := newHandoverGate(5 * time.Second)
	gate.budget = 50 * time.Millisecond
	server := httptest.NewUnstartedServer(nil)
	held := make(chan struct{})
	var once sync.Once
	server.Config = newHandoverServer(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gate.ServeHTTP(holdDeadlineWriter{ResponseWriter: w, observed: func() { once.Do(func() { close(held) }) }}, r)
	}))
	server.Start()
	defer server.Close()
	go func() {
		select {
		case <-held:
		case <-t.Context().Done():
			return
		}
		gate.open(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Second))
			select {
			case <-r.Context().Done():
				w.WriteHeader(503)
			case <-time.After(300 * time.Millisecond):
			}
			_, _ = io.WriteString(w, r.RemoteAddr)
		}))
	}()
	if first, second := getBody(t, server, "/held"), getBody(t, server, "/next"); first != second {
		t.Fatal("the held request's connection was not reused", first, second)
	}
}

func TestCanceledConnectionIsNotReused(t *testing.T) {
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHandoverServer(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Err() != nil {
			w.WriteHeader(503)
		}
		if r.URL.Path == "/cancel" {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now())
			<-r.Context().Done()
		}
		_, _ = io.WriteString(w, r.RemoteAddr)
	}))
	server.Start()
	defer server.Close()
	first := getBody(t, server, "/cancel")
	time.Sleep(50 * time.Millisecond) // the client sees the close
	if second := getBody(t, server, "/next"); second == first {
		t.Fatal("a canceled connection served another request", second)
	}
}

func getBody(t *testing.T, server *httptest.Server, path string) string {
	t.Helper()
	response, err := server.Client().Get(server.URL + path)
	if err != nil {
		t.Fatal(path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 {
		t.Fatal(path, response.StatusCode, string(body), err)
	}
	return string(body)
}

// A controlled Close observes that the same mutex still guards the decision;
// otherwise an active callback could return while Close is outstanding.
type handoverObservedClose struct {
	net.Conn
	observe func()
}

func (c handoverObservedClose) Close() error {
	c.observe()
	return c.Conn.Close()
}

func TestUnusedConnectionCloseIsSerializedWithStateTransition(t *testing.T) {
	var unused unusedConnections
	spare, sparePeer := net.Pipe()
	defer sparePeer.Close()
	active, activePeer := net.Pipe()
	defer active.Close()
	defer activePeer.Close()

	closed := make(chan struct{})
	observed := handoverObservedClose{Conn: spare, observe: func() {
		if unused.mu.TryLock() {
			unused.mu.Unlock()
			t.Error("close ran outside the state transition lock")
		}
		close(closed)
	}}
	// Use a pointer: the function-valued wrapper itself is not comparable.
	unused.state(&observed, http.StateNew)
	unused.state(active, http.StateNew)
	unused.state(active, http.StateActive)
	unused.closeUnused()
	select {
	case <-closed:
	default:
		t.Fatal("unused connection was not closed")
	}
	// A request whose active transition has returned retains its connection.
	if err := activePeer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = active.Write([]byte("x")) }()
	var b [1]byte
	if _, err := io.ReadFull(activePeer, b[:]); err != nil || b[0] != 'x' {
		t.Fatalf("active connection was closed: %q (%v)", b, err)
	}
}

func TestHandoverShutdownClosesSpareButDrainsActiveRequest(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHandoverServer(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		_, _ = io.WriteString(w, "drained")
	}))
	newConn := make(chan struct{}, 2)
	track := server.Config.ConnState
	server.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		track(conn, state)
		if state == http.StateNew {
			newConn <- struct{}{}
		}
	}
	server.Start()
	defer server.Close()
	defer releaseOnce.Do(func() { close(release) })
	spare, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer spare.Close()
	select {
	case <-newConn:
	case <-time.After(time.Second):
		t.Fatal("spare not accepted")
	}
	active, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	if _, err := io.WriteString(active, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("active request did not start")
	}
	shutdown := make(chan error, 1)
	go func() { shutdown <- shutdownHTTPServer(server.Config, 5*time.Second) }()
	if err := spare.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, err := spare.Read(b[:]); err != io.EOF {
		t.Fatalf("spare did not close during drain: %v", err)
	}
	select {
	case err := <-shutdown:
		t.Fatalf("shutdown finished before active request: %v", err)
	default:
	}
	releaseOnce.Do(func() { close(release) })
	if err := active.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(active), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 || string(body) != "drained" {
		t.Fatalf("active response lost during shutdown: %d %q (%v)", response.StatusCode, body, err)
	}
	if err := <-shutdown; err != nil {
		t.Fatal(err)
	}
}
