package reviewexec

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func queueSortFixture(t *testing.T) (*attemptFixture, string, string) {
	t.Helper()
	f := newAttemptFixture(t)
	mux := http.NewServeMux()
	f.e.Register(mux)
	opvars.Register(mux, f.store, f.e.SettingStores()...)
	f.handler = mux
	return f, "/api/v1/projects/" + attemptProject + "/reviews/queue-sorting", "/api/v1/projects/" + attemptProject + "/settings/" + settingsmodel.ReviewQueueSort
}

func TestQueueSortingSettingPreservesConfigurationAndRetries(t *testing.T) {
	f, path, setting := queueSortFixture(t)
	f.e.queueSortingWrites = true
	f.configure(t, attemptProject, "test-capability", 0, false)
	get := f.request("GET", path, f.reader, "", "")
	var view queueSortingView
	if get.Code != 200 || json.Unmarshal(get.Body.Bytes(), &view) != nil || view.Mode != "auto" || view.Revision != 1 {
		t.Fatal(get.Code, get.Body.String())
	}
	body := `{"scope":"project","value":"manual","expected_revision":1}`
	for _, token := range []string{f.reader, f.other} {
		if denied := f.request("PUT", setting, token, "denied-sort", body); denied.Code != 403 {
			t.Fatal(denied.Code, denied.Body.String())
		}
	}
	first := f.request("PUT", setting, f.writer, "sort-manual", body)
	if first.Code != 200 {
		t.Fatal(first.Code, first.Body.String())
	}
	retry := f.request("PUT", setting, f.writer, "sort-manual", body)
	if retry.Code != 200 || retry.Body.String() != first.Body.String() {
		t.Fatal("retry", retry.Code, retry.Body.String())
	}
	c, err := f.e.ReadExecutionConfiguration(t.Context(), f.scope(t, attemptProject, f.writer, false))
	if err != nil || c.QueueSortMode != "manual" || !slices.Equal(c.Queue, []int64{2, 4}) || c.Mode != "independent" || c.Paused {
		t.Fatal(c, err)
	}
	if stale := f.request("PUT", setting, f.admin, "stale-sort", `{"scope":"project","value":"auto","expected_revision":1}`); stale.Code != 409 {
		t.Fatal("stale", stale.Code, stale.Body.String())
	}
	if w := f.request("PUT", setting, f.writer, "sort-auto", `{"scope":"project","value":"auto","expected_revision":2}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	c, err = f.e.ReadExecutionConfiguration(t.Context(), f.scope(t, attemptProject, f.writer, false))
	if err != nil || c.Revision != 3 || c.QueueSortMode != "auto" || c.CapabilityID != "test-capability" || !slices.Equal(c.Queue, []int64{2, 4}) {
		t.Fatal(c, err)
	}
	for i, mode := range []string{`"bogus"`, `true`, `7`} {
		w := f.request("PUT", setting, f.writer, fmt.Sprintf("invalid-sort-%d", i), `{"scope":"project","value":`+mode+`,"expected_revision":3}`)
		if w.Code != 400 {
			t.Fatal("expected invalid mode rejection", mode, w.Code, w.Body.String())
		}
	}
	if w := f.request("POST", path, f.writer, "old-route", `{}`); w.Code != 405 {
		t.Fatal("old queue-sorting write route still served", w.Code)
	}
}

func TestQueueSortingSettingReportsCompatibilityGateWithoutWriting(t *testing.T) {
	f, path, setting := queueSortFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	w := f.request("GET", path, f.reader, "", "")
	var got queueSortingView
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Mode != "auto" || got.Writable || got.Reason != "compatible_backup_and_rollback_readers_required" {
		t.Fatal(w.Code, w.Body.String())
	}
	rejected := f.request("PUT", setting, f.admin, "disabled-sorting", `{"scope":"project","value":"manual","expected_revision":1}`)
	if rejected.Code != 409 {
		t.Fatal(rejected.Code, rejected.Body.String())
	}
	var count int
	if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM review_execution_config WHERE project_id=?`, attemptProject).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestQueueSortingHTTPUnconfiguredIsReadOnlyState(t *testing.T) {
	f, path, _ := queueSortFixture(t)
	response := f.request("GET", path, f.reader, "", "")
	var got queueSortingView
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &got) != nil || got.Revision != 0 || got.Writable || got.Reason != "reviews_unconfigured" {
		t.Fatal(response.Code, response.Body.String())
	}
	var count int
	if err := f.store.DB().QueryRow(`SELECT COUNT(*) FROM review_execution_config WHERE project_id=?`, attemptProject).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
