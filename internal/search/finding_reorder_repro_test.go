package search

import (
	"encoding/json"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// A saved search link must not silently identify a different retained finding.
func TestRetainedSearchFindingPositionAfterManualReorder(t *testing.T) {
	f := newFixture(t)
	request := review(0, "retained-reorder", "Unique platypus evidence.")
	run := &request.Queue[0].Runs[0]
	run.Finalized = true
	run.Found = 2
	run.Findings[0].SourceFindingID = "original-first"
	other := run.Findings[0]
	other.SourceFindingID = "original-second"
	other.Title = "Other independent evidence"
	other.Detail = "Wombat detail."
	run.Findings = append(run.Findings, other)
	f.write("POST", "project_one/reviews/observations", request)
	f.must(f.index.follow(t.Context()))
	old := f.search("one", "platypus", "&kind=finding").Items
	if len(old) != 1 || old[0].Finding == nil || *old[0].Finding != 0 || old[0].SourceFindingID != "original-first" {
		t.Fatalf("initial link: %+v", old)
	}
	read := func() reviews.RunDetailResponse {
		w := f.call("GET", "project_one/reviews/runs/"+old[0].ID, readerToken("one"), nil)
		var out reviews.RunDetailResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("run read: %d %s", w.Code, w.Body)
		}
		return out
	}
	first := read()
	if len(first.Findings) != 2 || first.Findings[0].SourceFindingID != "original-first" {
		t.Fatalf("first run: %+v", first.Findings)
	}
	revision := int64(1)
	request.ExpectedRevision = &revision
	run.Findings[0], run.Findings[1] = run.Findings[1], run.Findings[0]
	f.write("POST", "project_one/reviews/observations", request)
	second := read()
	if second.Run.ID != first.Run.ID || len(second.Findings) != 2 {
		t.Fatalf("retained run changed identity: %+v", second.Run)
	}
	f.must(f.index.follow(t.Context()))
	newLink := f.search("one", "platypus", "&kind=finding").Items
	if len(newLink) != 1 || newLink[0].ID != old[0].ID || newLink[0].Finding == nil || *newLink[0].Finding != 1 || newLink[0].SourceFindingID != old[0].SourceFindingID {
		t.Fatalf("refreshed link: %+v", newLink)
	}
	// The position now names another finding; the source identity does not.
	if got := second.Findings[*old[0].Finding].SourceFindingID; got != "original-second" {
		t.Fatalf("regression fixture did not change the recorded position: %q", got)
	}
	if second.Findings[*newLink[0].Finding].SourceFindingID != old[0].SourceFindingID {
		t.Fatal("retained stable source identity lost")
	}
}
