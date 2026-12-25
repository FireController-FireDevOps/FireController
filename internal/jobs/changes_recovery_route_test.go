package jobs_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestCombinedWhatChangedReceiptDoesNotReplayThroughSummaryRoute(t *testing.T) {
	a, project, token, worker, base := progressFixture(t)
	const key = "combined-change-original"
	body := map[string]any{
		"expected_revision": 1, "title": "New job title",
		"what_changed": map[string]any{"expected_revision": 0, "title": "Faster backups", "body": "They finish sooner."},
	}
	original := a.callWorker("PATCH", base, token, worker, key, body)
	progressOK(t, original, 200)
	var first client.JobReceipt
	decodeResponse(t, original, &first)
	if first.Revision != 2 || first.Outcome != "updated" {
		t.Fatalf("combined original = %+v", first)
	}

	// An older daemon may expose the separate summary route even though it
	// cannot decode a newer combined job edit. Its mutation key is different:
	// translating the request is not recovery of the original jobs.edit receipt.
	wrongRoute := a.callWorker("PUT", base+"/summary", token, worker, key,
		map[string]any{"expected_job_revision": 1, "expected_revision": 0,
			"title": "Faster backups", "body": "They finish sooner."})
	if wrongRoute.Code != 409 {
		t.Fatalf("stale alternate route returned %d: %s", wrongRoute.Code, wrongRoute.Body)
	}
	// Even with current guards and identical prose, this is its own receipt.
	currentRoute := a.callWorker("PUT", base+"/summary", token, worker, key,
		map[string]any{"expected_job_revision": 2, "expected_revision": 1,
			"title": "Faster backups", "body": "They finish sooner."})
	progressOK(t, currentRoute, 200)
	var separate struct {
		Revision    int64  `json:"revision"`
		JobRevision int64  `json:"job_revision"`
		Outcome     string `json:"outcome"`
	}
	decodeResponse(t, currentRoute, &separate)
	if separate.Revision != 1 || separate.JobRevision != 2 || separate.Outcome != "unchanged" {
		t.Fatalf("separate summary receipt = %+v", separate)
	}
	for _, operation := range []string{"jobs.edit", "jobs.summary"} {
		var count int
		if err := a.store.DB().QueryRow(
			"SELECT count(*) FROM receipts WHERE project_id=? AND operation=? AND key=?", project, operation, key,
		).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s receipts = %d, %v", operation, count, err)
		}
	}
	retry := a.callWorker("PATCH", base, token, worker, key, body)
	progressOK(t, retry, 200)
	var replay client.JobReceipt
	decodeResponse(t, retry, &replay)
	if replay != first {
		t.Fatalf("original operation receipt lost: first=%+v replay=%+v", first, replay)
	}
	if got := summaryRead(t, a, base, token); got.Revision != 1 || got.JobRevision != 2 ||
		got.Title != "Faster backups" || got.Body != "They finish sooner." {
		t.Fatalf("recovery changed committed summary: %+v", got)
	}
	// Simulate a historical receipt for exactly the pre-CAS normalized wire.
	legacy := `{"Request":{"what_changed":{"title":"Faster backups","body":"They finish sooner."},"expected_revision":1,"title":"New job title","brief":null,"worker_id":null,"status":null},"Worker":` + fmt.Sprintf("%q", worker) + `}`
	hash := sha256.Sum256([]byte(legacy))
	if _, err := a.store.DB().Exec("UPDATE receipts SET fingerprint=? WHERE project_id=? AND operation='jobs.edit' AND key=?", hex.EncodeToString(hash[:]), project, key); err != nil {
		t.Fatal(err)
	}
	delete(body["what_changed"].(map[string]any), "expected_revision")
	progressOK(t, a.callWorker("PATCH", base, token, worker, key, body), 200)
	body["what_changed"].(map[string]any)["expected_revision"] = nil
	if r := a.callWorker("PATCH", base, token, worker, key, body); r.Code != 400 {
		t.Fatalf("explicit null replayed omitted legacy guard: %d %s", r.Code, r.Body)
	}
	delete(body["what_changed"].(map[string]any), "expected_revision")
	body["expected_revision"] = 2
	// Fresh omission is intentionally supported for existing callers, and
	// retains the unchanged result when the supplied prose matches.
	legacyFresh := a.callWorker("PATCH", base, token, worker, "fresh-legacy-key", body)
	progressOK(t, legacyFresh, 200)
	var unchanged client.JobReceipt
	decodeResponse(t, legacyFresh, &unchanged)
	if unchanged.Revision != 2 || unchanged.Outcome != "unchanged" {
		t.Fatal(unchanged)
	}
}

func TestCombinedWhatChangedGuardsIndependentSummaryRevision(t *testing.T) {
	a, _, token, worker, base := progressFixture(t)
	// The caller observed both initial revisions (job 1, summary 0).
	patch := map[string]any{"expected_revision": 1, "title": "Stale combined title",
		"what_changed": map[string]any{"expected_revision": 0, "title": "Stale note", "body": "Stale body"}}
	// A separate writer changes only the summary, leaving job revision 1.
	progressOK(t, a.callWorker("PUT", base+"/summary", token, worker, "other-summary",
		map[string]any{"expected_job_revision": 1, "expected_revision": 0, "title": "Newer note", "body": "Newer body"}), 200)
	before := progressState(t, a)
	summary := summaryRead(t, a, base, token)
	if summary.JobRevision != 1 || summary.Revision != 1 {
		t.Fatal(summary)
	}
	r := a.callWorker("PATCH", base, token, worker, "combined-stale", patch)
	if r.Code != 409 || !strings.Contains(r.Body.String(), "summary_revision_conflict") || !strings.Contains(r.Body.String(), `"current_revision":1`) {
		t.Fatalf("lost summary CAS: %d %s", r.Code, r.Body)
	}
	if !reflect.DeepEqual(before, progressState(t, a)) || summary != summaryRead(t, a, base, token) {
		t.Fatal("conflict changed job, summary, history, events or receipts")
	}
	patch["what_changed"].(map[string]any)["expected_revision"] = 1
	fresh := a.callWorker("PATCH", base, token, worker, "combined-fresh", patch)
	progressOK(t, fresh, 200)
	got := summaryRead(t, a, base, token)
	if got.JobRevision != 2 || got.Revision != 2 || got.Title != "Stale note" {
		t.Fatal(got)
	}
	progressOK(t, a.callWorker("PUT", base+"/summary", token, worker, "later-summary",
		map[string]any{"expected_job_revision": 2, "expected_revision": 2, "title": "Later", "body": "Later body"}), 200)
	replay := a.callWorker("PATCH", base, token, worker, "combined-fresh", patch)
	progressOK(t, replay, 200)
	if replay.Body.String() != fresh.Body.String() || summaryRead(t, a, base, token).Title != "Later" {
		t.Fatal("exact replay altered later summary or receipt")
	}
	// Legacy callers still deliberately replace the latest summary without
	// an independent guard. A stale job revision remains a conflict.
	legacy := map[string]any{"expected_revision": 1, "what_changed": map[string]any{"title": "Legacy", "body": "Legacy body"}}
	if r := a.callWorker("PATCH", base, token, worker, "legacy-stale-job", legacy); r.Code != 409 || !strings.Contains(r.Body.String(), "revision_conflict") {
		t.Fatalf("legacy omission lost job guard: %d %s", r.Code, r.Body)
	}
	legacy["expected_revision"] = 2
	legacyResult := a.callWorker("PATCH", base, token, worker, "legacy-replace", legacy)
	progressOK(t, legacyResult, 200)
	if got := summaryRead(t, a, base, token); got.JobRevision != 3 || got.Revision != 4 || got.Title != "Legacy" {
		t.Fatal(got)
	}
	progressOK(t, a.callWorker("PUT", base+"/summary", token, worker, "after-legacy",
		map[string]any{"expected_job_revision": 3, "expected_revision": 4, "title": "After legacy", "body": "New body"}), 200)
	legacyReplay := a.callWorker("PATCH", base, token, worker, "legacy-replace", legacy)
	progressOK(t, legacyReplay, 200)
	if legacyReplay.Body.String() != legacyResult.Body.String() || summaryRead(t, a, base, token).Title != "After legacy" {
		t.Fatal("legacy exact replay altered later summary or receipt")
	}
}

func TestCombinedSummaryRejectsUnknownNestedFields(t *testing.T) {
	a, _, token, worker, base := progressFixture(t)
	for _, key := range []string{"unknown", "TITLE", "Expected_Revision"} {
		note := map[string]any{"title": "Title", "body": "Body", "expected_revision": 0, key: "bad"}
		// A valid explicit revision must not let nested unknown fields through.
		r := a.callWorker("PATCH", base, token, worker, "unknown-"+key, map[string]any{"expected_revision": 1, "what_changed": note})
		if r.Code != 400 || !strings.Contains(r.Body.String(), "Use one strict JSON") {
			t.Fatalf("unknown field %s admitted: %d %s", key, r.Code, r.Body)
		}
	}
}
