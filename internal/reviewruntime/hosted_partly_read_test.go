package reviewruntime

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A review whose own text lists more findings than were read must stay
// unfinished: its readable findings alone would pass for the whole review.
func TestRetainHostedPartlyReadReviewIsNotFinished(t *testing.T) {
	f, captures, attempt, record := hostedRetainFixture(t, false)
	review := &record.Snapshot.Reviews[0]
	review.Body = strings.Replace(review.Body, "<details>\n<summary>ℹ️ Review info</summary>", "- **Major** · A finding in a layout nobody knows.\n\n<details>\n<summary>ℹ️ Review info</summary>", 1)
	inventory, err := reviewprovider.ExtractHostedFindings(record.Snapshot, record.Intent, record.PostingActor, record.ProviderActor, record.EarliestPosting)
	if err != nil || !inventory.Complete || !inventory.FindingsMissing() {
		t.Fatalf("the fixture must read in part: complete=%t reason=%s limits=%q %v", inventory.Complete, inventory.Reason, inventory.CoverageLimits, err)
	}
	got, err := RetainHosted(t.Context(), captures, f.engine, attempt, record)
	if err != nil || got.Complete || got.Reason != "finding_inventory_incomplete" || !got.publicationFinished {
		t.Fatalf("a partly read review counted as finished: %+v %v", got, err)
	}
	if count := cliCount(t, f.store, `SELECT count(*) FROM review_execution_evidence WHERE attempt_id=?`, attempt.ID); count != 0 {
		t.Fatalf("evidence rows = %d, want 0", count)
	}
}
