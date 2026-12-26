package jobs_test

import (
	"context"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
)

func TestWorkerReadValidationOrderAndCancellation(t *testing.T) {
	a, p, token, w, _, _, _ := primaryFixture(t)
	base := "/api/v1/projects/" + p + "/workers/"
	before := pauseCounts(t, a)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, path := range []string{"/primary-job", "/pause", "/role-brief", "/wake-location", "/primary-job/history", "/pause/history"} {
		t.Run(path, func(t *testing.T) {
			bad := base + "bad%20id" + path
			primaryError(t, a.call("GET", bad+"?unknown", "", "", nil), 401, "unauthorized")
			primaryError(t, a.call("GET", bad+"?unknown", token, "", nil), 400, "invalid_query")
			primaryError(t, a.call("GET", bad, token, "", nil), 400, "validation_failed")
			primaryError(t, a.call("GET", base+"missing"+path, token, "", nil), 404, "worker_not_found")
			req := httptest.NewRequestWithContext(ctx, "GET", base+w+path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			out := httptest.NewRecorder()
			a.mux.ServeHTTP(out, req)
			primaryError(t, out, 503, "overloaded")
		})
	}
	if !reflect.DeepEqual(before, pauseCounts(t, a)) {
		t.Fatal("failed read changed state")
	}
}

func TestWorkerHistoryOnlyValidatesReturnedRows(t *testing.T) {
	a, p, token, w, _, _, _ := primaryFixture(t)
	path := pausePath(p, w)
	progressOK(t, a.call("PUT", path, token, "first", pauseRequest(0, true, "waiting")), 200)
	progressOK(t, a.call("PUT", path, token, "second", pauseRequest(1, false, "")), 200)
	// Simulate a corrupt pause bit on the fixture's older row only.
	if _, err := a.store.DB().Exec(`PRAGMA ignore_check_constraints=ON;
		UPDATE worker_pause_history SET paused=2, reason='' WHERE revision=1;
		PRAGMA ignore_check_constraints=OFF`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", path, nil)
	req.SetPathValue("project_id", p)
	req.Header.Set("Authorization", "Bearer "+token)
	scope, err := a.store.Scope(req, "read")
	if err != nil {
		t.Fatal(err)
	}
	history := path + "/history?limit=1"
	first := a.call("GET", history, token, "", nil)
	progressOK(t, first, 200)
	var page pausePage
	decodeResponse(t, first, &page)
	if len(page.Items) != 1 || page.Items[0].Revision != 2 || !page.HasMore || page.Cursor != a.store.Cursor(scope, "worker-pause:"+p+":"+w+":revision-desc", "2") {
		t.Fatal(page)
	}
	primaryError(t, a.call("GET", history+"&cursor="+url.QueryEscape(page.Cursor), token, "", nil), 500, "storage_unavailable")
}
