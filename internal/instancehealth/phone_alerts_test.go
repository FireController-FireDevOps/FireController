package instancehealth

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAliveOnlyAfterAnAnsweringAddress(t *testing.T) {
	var pings, ready atomic.Int32
	ready.Store(http.StatusOK)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(int(ready.Load())) })
	mux.HandleFunc("POST /ping", func(http.ResponseWriter, *http.Request) { pings.Add(1) })
	receiver := httptest.NewServer(mux)
	defer receiver.Close()
	alive := NewAlive(receiver.URL+"/ping", receiver.URL+"/readyz", receiver.Client())
	alive.pause = time.Millisecond
	if err := alive.Ping(t.Context()); err != nil || pings.Load() != 1 {
		t.Fatal(pings.Load(), err)
	}
	ready.Store(http.StatusServiceUnavailable)
	if err := alive.Ping(t.Context()); err != errAliveNotReady || pings.Load() != 1 {
		t.Fatal(pings.Load(), err)
	}
}
