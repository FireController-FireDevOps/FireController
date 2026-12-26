package instancehealth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAliveOnlyAfterAnAnsweringAddress(t *testing.T) {
	var pings int
	ready := http.StatusOK
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(ready) })
	mux.HandleFunc("POST /ping", func(http.ResponseWriter, *http.Request) { pings++ })
	receiver := httptest.NewServer(mux)
	defer receiver.Close()
	alive := NewAlive(receiver.URL+"/ping", receiver.URL+"/readyz", receiver.Client())
	alive.pause = time.Millisecond
	if err := alive.Ping(t.Context()); err != nil || pings != 1 {
		t.Fatal(pings, err)
	}
	ready = http.StatusServiceUnavailable
	if err := alive.Ping(t.Context()); err != errAliveNotReady || pings != 1 {
		t.Fatal(pings, err)
	}
}
