package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

func TestOverloadedResponsesUseFinalStatus(t *testing.T) {
	// Make the test independent of the preceding tests' per-minute log quota.
	refusalLogs.Lock()
	minute, count := refusalLogs.minute, refusalLogs.count
	refusalLogs.minute, refusalLogs.count = time.Time{}, 0
	refusalLogs.Unlock()
	defer func() {
		refusalLogs.Lock()
		refusalLogs.minute, refusalLogs.count = minute, count
		refusalLogs.Unlock()
	}()

	output := make(mutationTestLog, cap(mutationOverloadLogs)+2)
	prior := mutationOverloadLogger.Writer()
	mutationOverloadLogger.SetOutput(output)
	defer mutationOverloadLogger.SetOutput(prior)
	drain := func(marker string) []string {
		t.Helper()
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case mutationOverloadLogs <- marker:
		case <-timer.C:
			t.Fatal("diagnostic drain could not be queued")
		}
		var lines []string
		for {
			select {
			case line := <-output:
				line = strings.TrimSpace(line)
				if line == marker {
					return lines
				}
				lines = append(lines, line)
			case <-timer.C:
				t.Fatal("diagnostic drain did not complete")
			}
		}
	}
	marker := "request refusal diagnostic drain " + NewID("test")
	drain(marker + " before")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /invalid", func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, &Error{Code: "overloaded", Message: "busy", Status: http.StatusServiceUnavailable, Details: make(chan struct{})})
	})
	mux.HandleFunc("GET /valid", func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, Fail("overloaded", "busy", http.StatusServiceUnavailable))
	})
	handler := CompressJSON(mux)
	serve := func(path string, wantStatus int, wantCode string, wantCount uint64) {
		t.Helper()
		before := OverloadedResponses()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		var response struct {
			Error Error `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != wantStatus || response.Error.Code != wantCode {
			t.Fatalf("unexpected %s response: status=%d body=%s err=%v", path, w.Code, w.Body.String(), err)
		}
		if got := OverloadedResponses() - before; got != wantCount {
			t.Errorf("%s counted %d request refusals, want %d", path, got, wantCount)
		}
	}
	serve("/invalid", http.StatusInternalServerError, "internal_error", 0)
	serve("/valid", http.StatusServiceUnavailable, "overloaded", 1)
	lines := drain(marker + " after")
	if len(lines) != 1 {
		t.Fatalf("got %d diagnostics for one delivered 503: %v", len(lines), lines)
	}
	var event struct{ Event, Route string }
	if err := json.Unmarshal([]byte(lines[0]), &event); err != nil || event.Event != "request_overloaded" || event.Route != "GET /valid" {
		t.Fatalf("unexpected diagnostic: %s err=%v", lines[0], err)
	}
}
