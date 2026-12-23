package jobs_test

import (
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestCombinedWhatChangedReceiptDoesNotReplayThroughSummaryRoute(t *testing.T) {
	a, project, token, worker, base := progressFixture(t)
	const key = "combined-change-original"
	body := map[string]any{
		"expected_revision": 1, "title": "New job title",
		"what_changed": map[string]any{"title": "Faster backups", "body": "They finish sooner."},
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
}
