package reviewprovider

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// CodeRabbit can omit its publication marker, state its count, and mark an old
// finding as addressed while the review runs (FireController #277). The
// finished check and the baseline then prove the review, as they already did
// for a review without a count.
func TestHostedCountedReviewBesideAnnotatedOldRoot(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-hosted-annotated-counted.json")
	if err != nil {
		t.Fatal(err)
	}
	extract := func(change func(*realHostedCapture)) HostedFindingInventory {
		var c realHostedCapture
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		if change != nil {
			change(&c)
		}
		check := HostedProviderCheck{ID: 164160459875, StartedAt: time.Date(2026, 12, 31, 18, 27, 38, 0, time.UTC), FinishedAt: time.Date(2026, 12, 31, 18, 33, 35, 0, time.UTC)}
		got, err := ExtractHostedFindingsWithBaselineAndCheck(c.Snapshot, c.Baseline, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting, check)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := extract(nil)
	if !got.Complete || got.Publication.SubmittedReview == nil || len(got.Findings) != 1 || got.Findings[0].Path != "internal/permissions/table.go" || len(got.CoverageLimits) != 0 {
		t.Fatalf("complete=%v reason=%s/%s findings=%d limits=%v", got.Complete, got.Reason, got.Publication.Reason, len(got.Findings), got.CoverageLimits)
	}
	// The review before this one may have marked the old finding already.
	if got := extract(func(c *realHostedCapture) {
		c.Baseline.ReviewComments[0].Body += "\n\n✅ Addressed in commits 737a700 to 9fe7ea1"
	}); !got.Complete || len(got.Findings) != 1 {
		t.Errorf("replaced mark: complete=%v reason=%s", got.Complete, got.Reason)
	}
	for name, change := range map[string]func(*realHostedCapture){
		"count disagrees": func(c *realHostedCapture) {
			c.Snapshot.Reviews[1].Body = strings.Replace(c.Snapshot.Reviews[1].Body, "posted: [1]", "posted: [2]", 1)
		},
		"old finding rewritten": func(c *realHostedCapture) {
			c.Snapshot.ReviewComments[0].Body = strings.Replace(c.Snapshot.ReviewComments[0].Body, "Update the retired", "Remove the retired", 1)
		},
		"old finding not in the baseline": func(c *realHostedCapture) { c.Baseline.ReviewComments = []ReviewComment{} },
		"annotated after the finish": func(c *realHostedCapture) {
			c.Snapshot.ReviewComments[0].UpdatedAt = time.Date(2026, 12, 31, 18, 33, 36, 0, time.UTC)
		},
	} {
		if extract(change).Complete {
			t.Errorf("%s: credited an unproven review", name)
		}
	}
}
