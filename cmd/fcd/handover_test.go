package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/core"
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
	server.Config = newHTTPServer(t.Context(), gate)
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
	server.Config = newHTTPServer(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	server.Config = newHTTPServer(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

// A successor started on the same data directory reports ready, holds
// requests and opens nothing until the serving daemon exits; then it serves
// the held request (docs/hosting.md#zero-gap-handover).
func TestSuccessorWaitsForDaemonLockAndServesHeldRequests(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("daemon lock needs flock")
	}
	dir := filepath.Join(t.TempDir(), "private")
	start := func(ctx context.Context, listen string) (*output, *output, chan int) {
		stdout := &output{ready: make(chan struct{})}
		stderr := &output{ready: make(chan struct{})}
		done := make(chan int, 1)
		go func() { done <- run(ctx, []string{"--data-dir", dir, "--listen", listen}, stdout, stderr) }()
		return stdout, stderr, done
	}
	oldCtx, stopOld := context.WithCancel(t.Context())
	defer stopOld()
	oldOut, oldErr, oldDone := start(oldCtx, "127.0.0.1:0")
	select {
	case <-oldOut.ready:
	case code := <-oldDone:
		t.Fatalf("first daemon stopped: %d %s", code, oldErr.String())
	case <-time.After(15 * time.Second):
		t.Fatal("first daemon did not start", oldErr.String())
	}

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	_ = free.Close()
	newCtx, stopNew := context.WithCancel(t.Context())
	newOut, newErr, newDone := start(newCtx, address)
	defer func() {
		stopNew()
		<-newDone
	}()
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	deadline := time.Now().Add(5 * time.Second)
	for {
		response, err := client.Get("http://" + address + "/readyz")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("successor never reported standby ready", newErr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	held := make(chan int, 1)
	go func() {
		response, err := client.Get("http://" + address + "/healthz?held")
		if err != nil {
			held <- -1
			return
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		held <- response.StatusCode
	}()
	instance := make(chan int, 1)
	go func() {
		response, err := client.Get("http://" + address + "/api/v1/instance")
		if err != nil {
			instance <- -1
			return
		}
		_ = response.Body.Close()
		instance <- response.StatusCode
	}()
	select {
	case <-newOut.ready:
		t.Fatal("successor served while the first daemon held the lock")
	case code := <-newDone:
		t.Fatalf("successor stopped while waiting: %d %s", code, newErr.String())
	case <-instance:
		t.Fatal("successor answered an API request before the handover")
	case <-time.After(300 * time.Millisecond):
	}
	<-held // liveness is answered by the gate itself

	handover := time.Now()
	stopOld()
	if code := <-oldDone; code != 0 {
		t.Fatalf("first daemon exit %d: %s", code, oldErr.String())
	}
	select {
	case code := <-instance:
		// Unauthenticated, so the daemon itself answers with a refusal.
		if code != 401 {
			t.Fatal("held request was not served by the successor", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("held request not released after the handover", newErr.String())
	}
	t.Logf("handover after first daemon exit: %s", time.Since(handover))
	var first, second map[string]string
	if json.Unmarshal([]byte(oldOut.String()), &first) != nil || json.Unmarshal([]byte(newOut.String()), &second) != nil || first["instance_id"] != second["instance_id"] {
		t.Fatal("successor did not open the same installation", oldOut.String(), newOut.String())
	}
}

func TestSuccessorWithUnusableOperatorFileLeavesPredecessorServing(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("daemon lock needs flock")
	}
	dir := filepath.Join(t.TempDir(), "private")
	ctx, stop := context.WithCancel(t.Context())
	stdout := &output{ready: make(chan struct{})}
	stderr := &output{ready: make(chan struct{})}
	done := make(chan int, 1)
	go func() { done <- run(ctx, []string{"--data-dir", dir, "--listen", "127.0.0.1:0"}, stdout, stderr) }()
	select {
	case <-stdout.ready:
	case code := <-done:
		t.Fatalf("first daemon stopped: %d %s", code, stderr.String())
	case <-time.After(15 * time.Second):
		t.Fatal("first daemon did not start", stderr.String())
	}
	// Missing files, and files the successor's own user may not open.
	denied := filepath.Join(t.TempDir(), "denied")
	if err := os.WriteFile(denied, []byte("synthetic"), 0); err != nil {
		t.Fatal(err)
	}
	attempts := [][2]string{}
	for _, option := range []string{"--review-catalog", "--github-token-file", "--github-webhook-secret-file"} {
		attempts = append(attempts, [2]string{option, filepath.Join(t.TempDir(), "missing")})
		if os.Geteuid() != 0 {
			attempts = append(attempts, [2]string{option, denied})
		}
	}
	for _, unusable := range attempts {
		option := unusable[0]
		out := &output{ready: make(chan struct{})}
		diagnostics := &output{ready: make(chan struct{})}
		attempt, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		code := run(attempt, []string{"--data-dir", dir, "--listen", "127.0.0.1:0", option, unusable[1]}, out, diagnostics)
		if code != 3 || attempt.Err() != nil || diagnostics.String() == "" {
			t.Errorf("%s: successor did not refuse before the handover: %d %s", option, code, diagnostics.String())
		}
		cancel()
	}
	select {
	case code := <-done:
		t.Fatalf("first daemon stopped: %d %s", code, stderr.String())
	default:
	}
	stop()
	if code := <-done; code != 0 {
		t.Fatalf("first daemon exit %d: %s", code, stderr.String())
	}
}

// The deploy helper runs `fcd daemon-lock-v1` in a disposable pod; an image
// that answers takes the daemon lock, an older one refuses the argument.
func TestDaemonLockCapabilityAnswersWithoutState(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{daemonLockCapability}, &stdout, &stderr); code != 0 || stdout.String() != daemonLockCapability+"\n" {
		t.Fatalf("capability not reported: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
}

// After a schema change the source scan cannot run beside the predecessor;
// the daemon migrates, serves, then scans, and keeps serving when it passes.
func TestSchemaChangeValidatesSourceAfterServing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = ensureDaemonSchemas(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if _, err = store.DB().Exec(`UPDATE metadata SET value='12' WHERE key='schema:instance_health'`); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	if err = backup.ValidateSource(t.Context(), dir); !errors.Is(err, backup.ErrSnapshotSchemaOutdated) {
		t.Fatal("fixture is not an outdated source", err)
	}
	backups := filepath.Join(t.TempDir(), "backups")
	if err = os.Mkdir(backups, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stdout := &output{ready: make(chan struct{})}
	stderr := &output{ready: make(chan struct{})}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"--data-dir", dir, "--listen", "127.0.0.1:0", "--backup-destination", backups, "--backup-interval", "1h", "--backup-keep", "1"}, stdout, stderr)
	}()
	select {
	case <-stdout.ready:
	case code := <-done:
		t.Fatalf("daemon stopped: %d %s", code, stderr.String())
	case <-time.After(15 * time.Second):
		t.Fatal("daemon did not serve", stderr.String())
	}
	select {
	case code := <-done:
		t.Fatalf("migrated source was refused after serving: %d %s", code, stderr.String())
	case <-time.After(1500 * time.Millisecond):
	}
	stop()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if err = backup.ValidateSource(t.Context(), dir); err != nil {
		t.Fatal("daemon did not migrate the source", err)
	}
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
	server.Config = newHTTPServer(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
