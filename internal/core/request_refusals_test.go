package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Only a refusal somebody received is an overload: on 22 Dec 2026 canceled
// page reads opened the overload alert on an idle server.
func TestOverloadedResponsesSkipAbandonedRequests(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /read/{id}", func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, storageError(context.Canceled))
	})
	handler := CompressJSON(mux)
	serve := func(ctx context.Context) uint64 {
		before := OverloadedResponses()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/read/private", nil).WithContext(ctx))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatal("refusal changed its response", w.Code)
		}
		return OverloadedResponses() - before
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if n := serve(gone); n != 0 {
		t.Fatal("a request its caller abandoned counted as refused", n)
	}
	if n := serve(t.Context()); n != 1 {
		t.Fatal("a refusal its caller received was not counted", n)
	}
}

// Anyone can keep the public pages busy, so that must not open the alert.
func TestOverloadedResponsesSkipVisitors(t *testing.T) {
	before := OverloadedResponses()
	handler := CompressJSON(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteError(ForVisitor(w), Fail("overloaded", "busy", http.StatusServiceUnavailable))
	}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/public", nil))
	if n := OverloadedResponses() - before; w.Code != http.StatusServiceUnavailable || n != 0 {
		t.Fatal("a visitor's refusal was counted", w.Code, n)
	}
}
