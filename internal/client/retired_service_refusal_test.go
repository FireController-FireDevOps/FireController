package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestRetiredServiceRefusalPreservesTypedKnownOutcome(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		calls.Add(1)
		write(w, http.StatusGone, map[string]any{"error": map[string]any{"code": "feature_removed", "message": "Do not reflect remote input"}, "request_id": "request-one"})
	}))
	defer srv.Close()
	c := newClient(t, srv)
	check := func(err error, name string) {
		t.Helper()
		var failure *client.Error
		if !errors.As(err, &failure) || failure.Code != "feature_removed" || failure.Status != http.StatusGone || failure.OutcomeUnknown ||
			!strings.Contains(failure.Message, name) || !strings.Contains(failure.Action, "Do not retry") || strings.Contains(failure.Message, "remote input") {
			t.Fatalf("retired result: %+v", err)
		}
	}
	_, err := c.CollectHistory(t.Context(), "retired", client.HistorySelection{PullNumbers: []int64{47}}, 0)
	check(err, "History collection")
	_, err = c.HistoryCollection(t.Context(), collectionID, 0)
	check(err, "History collection")
	_, err = c.ApplyCoordinationImport(t.Context(), "retired", strings.Repeat("a", 64), coordinationDocument(t))
	check(err, "Coordination import")
	_, err = c.ApplyMapImport(t.Context(), "retired", strings.Repeat("a", 64), preparedMapJSON(t, preparedMapDocument()))
	check(err, "Project Map import")
	_, err = c.MapImportHistory(t.Context(), "source", client.PageOptions{Limit: 1})
	check(err, "Project Map import")
	// An arbitrary 410 from a still-supported endpoint is not a retirement.
	_, err = c.Job(t.Context(), "job-one")
	var failure *client.Error
	if !errors.As(err, &failure) || strings.Contains(failure.Action, "Do not retry") {
		t.Fatal("retired guidance escaped onto live route", err)
	}
	if calls.Load() != 6 {
		t.Fatalf("unexpected request/retry count: %d", calls.Load())
	}
}
