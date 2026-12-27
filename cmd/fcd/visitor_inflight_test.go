package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/publicview"
)

func TestVisitorPageRechecksVisibilityDuringFill(t *testing.T) {
	for _, change := range []string{"hide job", "turn off page"} {
		t.Run(change, func(t *testing.T) {
			f := newVisitorFixture(t)
			f.publish(true, map[string]any{"jobs": true})
			// Stop after the visitor's initial access check, before the inner page is read.
			reading, proceed := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(proceed) })
			defer resume()
			start := sync.OnceFunc(func() { close(reading) })
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				start()
				select {
				case <-proceed:
					f.mux.ServeHTTP(w, r)
				case <-r.Context().Done():
				}
			})
			mux := http.NewServeMux()
			publicview.New(f.store, inner, nil).Register(mux)
			page := func() *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/public/projects/public-project/view/jobs?status=active", nil))
				return w
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- page() }()
			select {
			case <-reading:
			case w := <-done:
				t.Fatalf("no inner read: %d %s", w.Code, w.Body)
			case <-time.After(5 * time.Second):
				t.Fatal("no inner read")
			}
			edit := map[string]any{"expected_revision": 1, "title": "PRIVATE new title"}
			if change == "hide job" {
				edit["show_visitors"] = false
			} else {
				f.publish(true, nil)
			}
			f.call("PATCH", "jobs/"+visitorJob(1), edit)
			resume()
			first, next := <-done, page()
			for _, w := range []*httptest.ResponseRecorder{first, next} {
				if strings.Contains(w.Body.String(), "PRIVATE new title") {
					t.Errorf("page returned a title written after access ended")
				}
			}
			if change == "hide job" && next.Code != http.StatusOK || change == "turn off page" && next.Code != http.StatusNotFound {
				t.Fatalf("new read returned %d: %s", next.Code, next.Body)
			}
		})
	}
}
