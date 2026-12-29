package jobs_test

import (
	"context"
	"net/http/httptest"
	"testing"
)

func TestJobSnapshotAuthQueryAndCancellation(t *testing.T) {
	a, _, token, _, base := progressFixture(t)
	for _, suffix := range []string{"/summary", "/status", "/checklist"} {
		t.Run(suffix, func(t *testing.T) {
			path := base + suffix
			primaryError(t, a.call("GET", path+"?unexpected=1", "", "", nil), 401, "unauthorized")
			primaryError(t, a.call("GET", path+"?unexpected=1", token, "", nil), 400, "invalid_query")
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			req := httptest.NewRequestWithContext(ctx, "GET", path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			out := httptest.NewRecorder()
			a.mux.ServeHTTP(out, req)
			primaryError(t, out, 503, "overloaded")
		})
	}
}
