package main

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// daemonLockName is the data-directory file whose exclusive lock a serving
// daemon holds for its whole life. A successor started beside it waits here
// before it opens the database, so only one daemon ever writes. The kernel
// releases the lock when the process exits, after the store is closed.
const daemonLockName = "daemon.lock"

// daemonLockCapability is both the fcd argument and its answer that tell the
// deploy helper this image takes the daemon lock (tools/deploy/kubernetes.py).
const daemonLockCapability = "daemon-lock-v1"

// handoverHold bounds how long a request that arrives before the daemon
// serves is held. A deploy handover normally takes a few seconds; past this
// the request gets a retryable 503 instead of hanging.
const handoverHold = 30 * time.Second

// handoverGate accepts connections from the moment the listener is bound.
// Until the daemon is ready it answers /healthz and /readyz itself, so a
// successor beside the old instance reports ready, and holds every other
// request until the real routes are installed (docs/hosting.md#zero-gap-handover).
type handoverGate struct {
	handler  atomic.Pointer[http.Handler]
	prepared atomic.Bool
	ready    chan struct{}
	hold     time.Duration
	budget   time.Duration // to read the body and answer, once open
}

func newHandoverGate(hold time.Duration) *handoverGate {
	return &handoverGate{ready: make(chan struct{}), hold: hold, budget: 10 * time.Second}
}

// standby reports ready once the read-only preflight passed: the successor
// can take traffic, and holds it until the predecessor hands over.
func (g *handoverGate) standby() { g.prepared.Store(true) }

// open installs the daemon's routes and releases every held request.
func (g *handoverGate) open(handler http.Handler) {
	g.handler.Store(&handler)
	close(g.ready)
}

func (g *handoverGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h := g.handler.Load(); h != nil {
		(*h).ServeHTTP(w, r)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		core.WriteJSON(w, 200, map[string]string{"status": "ok"})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/readyz" {
		// Before the preflight passes the old instance must keep the traffic.
		if !g.prepared.Load() {
			core.WriteError(w, core.Fail("service_starting", "The service is preparing to start.", 503))
			return
		}
		core.WriteJSON(w, 200, map[string]string{"status": "starting"})
		return
	}
	// The server's read and write timeouts started when the request arrived;
	// give the hold its own budget, then the handler its usual one.
	control := http.NewResponseController(w)
	extend := func(budget time.Duration) {
		// Without a body the server is already watching the connection for the
		// client leaving, with no deadline. One set here would end that watch
		// mid-request and leave the connection canceled for every later request.
		if r.Body != nil && r.Body != http.NoBody {
			_ = control.SetReadDeadline(time.Now().Add(budget))
		}
		_ = control.SetWriteDeadline(time.Now().Add(budget))
	}
	extend(g.hold + g.budget)
	timer := time.NewTimer(g.hold)
	defer timer.Stop()
	select {
	case <-g.ready:
		extend(g.budget)
		(*g.handler.Load()).ServeHTTP(w, r)
	case <-r.Context().Done():
	case <-timer.C:
		// No handler has consumed the request body. Do not let net/http drain an
		// unfinished upload before it can write this retryable response.
		if r.Body != nil && r.Body != http.NoBody {
			w.Header().Set("Connection", "close")
		}
		w.Header().Set("Retry-After", "1")
		core.WriteError(w, core.Fail("service_starting", "The service is starting. Retry shortly.", 503))
	}
}

// shutdownTimes records how long each stop step of a signalled daemon took.
// The old daemon's shutdown is inside a handover pause, so deploys read this
// line from its log (tools/deploy/kubernetes.py adds it to the receipt).
type shutdownTimes struct {
	mu      sync.Mutex
	started time.Time
	phases  map[string]int64
}

func (s *shutdownTimes) begin() {
	s.mu.Lock()
	s.started = time.Now()
	s.mu.Unlock()
}

// phase starts timing one step; call the result when the step ends.
func (s *shutdownTimes) phase(name string) func() {
	start := time.Now()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.phases == nil {
			s.phases = map[string]int64{}
		}
		s.phases[name] += time.Since(start).Milliseconds()
	}
}

// report logs one line for a signalled stop; startup failures stay quiet.
// It goes to the process log, not the diagnostics stream.
func (s *shutdownTimes) report() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started.IsZero() {
		return
	}
	line, _ := json.Marshal(struct {
		TotalMS  int64            `json:"total_ms"`
		PhasesMS map[string]int64 `json:"phases_ms"`
	}{time.Since(s.started).Milliseconds(), s.phases})
	log.Printf("INFO daemon_shutdown %s", line)
}

type connectionKey struct{}

// unusedConnections serializes the close decision with ConnState's synchronous
// transition to active. Once StateActive returns, the request may start running.
type unusedConnections struct {
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func (u *unusedConnections) state(conn net.Conn, state http.ConnState) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if state == http.StateNew {
		if u.conns == nil {
			u.conns = make(map[net.Conn]struct{})
		}
		u.conns[conn] = struct{}{}
	} else {
		delete(u.conns, conn)
	}
}

func (u *unusedConnections) closeUnused() {
	u.mu.Lock()
	defer u.mu.Unlock()
	for conn := range u.conns {
		// Keep the decision and close together: a snapshot of the map would
		// allow StateActive to return and the handler to begin before Close.
		_ = conn.Close()
		delete(u.conns, conn)
	}
}

func newHandoverServer(signalContext context.Context, handler http.Handler) *http.Server {
	srv := newHTTPServer(signalContext, handler)
	// Shutdown waits five seconds for a connection that never sent a request,
	// such as a browser's spare one, which is our whole deadline. Close those a
	// second into the stop: long enough for a request already on its way.
	var unused unusedConnections
	// Go keeps serving a connection whose context was canceled, by a passed read
	// deadline for example, and every later request on it starts canceled. A
	// proxy reuses its connections, so close such a one after its response.
	var canceled sync.Map
	replies := wholeReplies(handler)
	srv.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, connectionKey{}, conn)
	}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		replies.ServeHTTP(w, r)
		if r.Context().Err() != nil {
			canceled.Store(r.Context().Value(connectionKey{}), nil)
		}
	})
	srv.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateIdle || state == http.StateClosed {
			if _, found := canceled.LoadAndDelete(conn); found && state == http.StateIdle {
				_ = conn.Close()
			}
		}
		unused.state(conn, state)
	}
	srv.RegisterOnShutdown(func() {
		time.Sleep(time.Second)
		unused.closeUnused()
	})
	return srv
}
