package core

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBrowserReadTimingUsesPatternAndMeasuresAdmission(t *testing.T) {
	s, scope, _ := streamFixture(t)
	s.db.SetMaxOpenConns(1)
	held, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	const pattern = "GET /api/v1/projects/{project_id}/jobs/{job_id}"
	mux := http.NewServeMux()
	var sample browserReadTiming
	var ok bool
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if err := s.Read(r.Context(), scope, func(context.Context, *sql.Tx) error { return nil }); err != nil {
			t.Error(err)
		}
		sample, ok = browserReadSample(r, start)
	})
	handler := CompressJSON(mux)
	r := httptest.NewRequest("GET", "/api/v1/projects/private/jobs/secret?value=private", nil)
	r.Header.Set("X-FC-Browser-Session", "secret")
	before := s.db.Stats().WaitCount
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), r)
	}()
	limit := time.After(time.Second)
	for s.db.Stats().WaitCount == before {
		select {
		case <-limit:
			t.Fatal("read did not wait for a connection")
		case <-time.After(time.Millisecond):
		}
	}
	time.Sleep(2 * time.Millisecond)
	held.Close()
	<-done
	if !ok || sample.route != pattern || sample.admission < time.Millisecond || sample.elapsed < sample.admission || sample.canceled {
		t.Fatalf("timing %+v", sample)
	}
	r.Header.Del("X-FC-Browser-Session")
	handler.ServeHTTP(httptest.NewRecorder(), r)
	if ok {
		t.Error("non-browser sample")
	}
}
