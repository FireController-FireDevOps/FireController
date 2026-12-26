package core

import (
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// overloadedResponses counts requests refused as overloaded while their
// caller still waited; instance health alerts when they keep coming.
var overloadedResponses atomic.Uint64

// OverloadedResponses is the number of 503 overloaded responses since start
// whose caller was still there to receive them.
func OverloadedResponses() uint64 { return overloadedResponses.Load() }

// refusalLogsPerMinute keeps a refusal storm from filling the daemon's log.
const refusalLogsPerMinute = 30

var refusalLogs struct {
	sync.Mutex
	minute time.Time
	count  int
}

func refusalLogAllowed(now time.Time) bool {
	refusalLogs.Lock()
	defer refusalLogs.Unlock()
	if minute := now.Truncate(time.Minute); !minute.Equal(refusalLogs.minute) {
		refusalLogs.minute, refusalLogs.count = minute, 0
	}
	refusalLogs.count++
	return refusalLogs.count <= refusalLogsPerMinute
}

// observeOverloadedResponse counts and logs one overloaded refusal. A browser
// drops its page reads on every refresh and page change; the read it canceled
// ends in the same 503, which nobody receives, so it is logged as abandoned
// but is no overload.
func observeOverloadedResponse(w http.ResponseWriter, cause error) {
	if toVisitor(w) {
		return
	}
	request, started := observedRequest(w)
	abandoned := request != nil && request.Context().Err() != nil
	if !abandoned {
		overloadedResponses.Add(1)
	}
	if request == nil || !refusalLogAllowed(time.Now()) {
		return
	}
	// The route pattern carries no identifiers or query values.
	body, _ := json.Marshal(struct {
		Event     string `json:"event"`
		Method    string `json:"method"`
		Route     string `json:"route"`
		Cause     string `json:"cause"`
		Abandoned bool   `json:"abandoned"`
		ElapsedMS int64  `json:"elapsed_ms"`
	}{"request_overloaded", request.Method, request.Pattern, classifyStorageOverload(cause), abandoned, time.Since(started).Milliseconds()})
	select {
	case mutationOverloadLogs <- string(body):
	default:
	}
}

type visitorWriter struct{ http.ResponseWriter }

func (w visitorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ForVisitor marks an answer to a signed-out visitor. Its refusals are neither
// counted nor logged as overload, or anyone could set off a health alert.
func ForVisitor(w http.ResponseWriter) http.ResponseWriter { return visitorWriter{w} }

func toVisitor(w http.ResponseWriter) bool {
	for w != nil {
		if _, ok := w.(visitorWriter); ok {
			return true
		}
		wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = wrapper.Unwrap()
	}
	return false
}

// observedRequest finds the request CompressJSON holds for this response,
// through any response wrappers added after it.
func observedRequest(w http.ResponseWriter) (*http.Request, time.Time) {
	for w != nil {
		if observed, ok := w.(*jsonGzipWriter); ok {
			return observed.request, observed.started
		}
		wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = wrapper.Unwrap()
	}
	return nil, time.Time{}
}
