// Package reviews exposes the administrator import and scoped read API for the
// immutable native review observation workspace.
package reviews

import (
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Readers connect review routes to the daemon's live state.
type Readers struct {
	// WakeMergeGate signals a committed review change.
	WakeMergeGate func()
	Health        ObservationHealthReader
}

// Register mounts the review observation write boundary and its provider-free
// project-scoped read routes.
func Register(mux apiroutes.Registrar, store *core.Store, external ...Readers) {
	var readers Readers
	if len(external) > 0 {
		readers = external[0]
	}
	registerSubagentReports(mux, store, readers.WakeMergeGate)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/reviews/deferred", deferredFindings(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/reviews/activity", activity(store))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/reviews/transfer/preview", previewTransfer(store))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/reviews/transfer/apply", applyTransfer(store))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/reviews/import/preview", previewImport(store))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/reviews/import/apply", applyImport(store))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/reviews/observations", func(w http.ResponseWriter, r *http.Request) {
		appendObservation(store, w, r)
	})
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/reviews/queue/edits", editQueue(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/reviews/queue", queue(store, readers.Health))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/reviews/queue/active", activeQueue(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/reviews/pulls/{number}", pull(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/reviews/pulls/{number}/runs", runs(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/reviews/pulls/{number}/attempts", attempts(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/reviews/runs/{run_id}", runDetail(store))
}
