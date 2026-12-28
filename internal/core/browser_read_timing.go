package core

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

type browserAdmissionKey struct{}

// Keep only the registered pattern. Never retain a URL, query, selector or
// request object in the logger. BeginTx includes obtaining a pool connection.
type browserReadTiming struct {
	route              string
	elapsed, admission time.Duration
	canceled           bool
}

// Browser opening reports are anonymous hints. A client can make them up.
// Accept only a fixed vocabulary, with one counter per pair per log interval.
var openingReports = make(chan string, 64)

func ValidOpeningReport(value string) bool {
	step, code, _ := strings.Cut(value, "/")
	switch step {
	case "instance", "project", "session", "presentation", "worker", "storage":
	default:
		return false
	}
	switch code {
	case "connection_failed", "deadline_exceeded", "invalid_response", "overloaded", "service_restarting", "browser_storage_unavailable", "storage_unavailable", "storage_error", "unavailable", "unexpected":
		return true
	}
	return false
}

func ObserveOpeningReport(r *http.Request) {
	if r.Method != http.MethodHead {
		return
	}
	value := r.Header.Get("X-FC-Opening")
	if ValidOpeningReport(value) {
		select {
		case openingReports <- value:
		default:
		}
	}
}

var browserReadTimings = make(chan browserReadTiming, 128)

func browserReadSample(r *http.Request, started time.Time) (browserReadTiming, bool) {
	admission, _ := r.Context().Value(browserAdmissionKey{}).(*atomic.Int64)
	if admission == nil || !strings.HasPrefix(r.Pattern, "GET /api/v1/projects/{project_id}") || strings.HasSuffix(r.Pattern, "/stream") {
		return browserReadTiming{}, false
	}
	return browserReadTiming{r.Pattern, time.Since(started), time.Duration(admission.Load()), r.Context().Err() != nil}, true
}

func withBrowserTiming(r *http.Request, started time.Time) (*http.Request, func()) {
	var admission atomic.Int64
	r = r.WithContext(context.WithValue(r.Context(), browserAdmissionKey{}, &admission))
	return r, func() {
		if sample, ok := browserReadSample(r, started); ok {
			select {
			case browserReadTimings <- sample:
			default:
			}
		}
	}
}

// Batch even fast completions so operations can distinguish a quiet route
// from a slow one. A stalled log sink can drop samples but can't block reads.
func init() {
	go func() {
		type totals struct {
			count, canceled int
			slowest         browserReadTiming
		}
		routes := map[string]totals{}
		reports := map[string]int{}
		var flush <-chan time.Time
		for {
			select {
			case value := <-openingReports:
				if flush == nil {
					flush = time.After(15 * time.Second)
				}
				reports[value]++
			case s := <-browserReadTimings:
				if flush == nil {
					flush = time.After(15 * time.Second)
				}
				t := routes[s.route]
				t.count++
				if s.canceled {
					t.canceled++
				}
				if t.count == 1 || s.elapsed > t.slowest.elapsed {
					t.slowest = s
				}
				routes[s.route] = t
			case <-flush:
				for route, t := range routes {
					slog.Info("Browser read timing", "route", route, "reads", t.count, "canceled", t.canceled, "slowest_ms", t.slowest.elapsed.Milliseconds(), "slowest_db_admission_ms", t.slowest.admission.Milliseconds())
				}
				for value, n := range reports {
					slog.Info("Browser opening report", "failure", value, "count", n)
				}
				clear(reports)
				clear(routes)
				flush = nil
			}
		}
	}()
}
