package instancehealth

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestAliveRequiresReadinessAddress(t *testing.T) {
	var pings atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		pings.Add(1)
	}))
	defer receiver.Close()

	// The configured monitor URL is private and HTTPS, but LoadAlive only
	// validates/loads it. No request is sent to this synthetic address.
	path := filepath.Join(t.TempDir(), "health-alive.url")
	if err := os.WriteFile(path, []byte("https://monitor.invalid/private-ping\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if alive, err := LoadAlive(path, "https://controller.invalid/readyz"); err != nil || alive == nil {
		t.Fatal("valid configuration refused", err)
	}

	for _, ready := range []string{"", " \t"} {
		t.Run("missing readiness="+ready, func(t *testing.T) {
			if alive, err := LoadAlive(path, ready); err != errAliveReadyConfig || alive != nil {
				t.Error("missing readiness accepted by configuration loader")
			}
			// Bypassing the loader must not send a successful heartbeat.
			before := pings.Load()
			alive := NewAlive(receiver.URL, ready, receiver.Client())
			if err := alive.Ping(t.Context()); err != errAliveNotReady {
				t.Errorf("Ping = %v, want readiness failure", err)
			}
			if got := pings.Load() - before; got != 0 {
				t.Errorf("monitor contacted %d times without readiness", got)
			}
		})
	}
}
