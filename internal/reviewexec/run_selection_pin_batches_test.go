package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestRunSourcePinsReadCompleteConfiguredOrderInOneSnapshot(t *testing.T) {
	f := attemptProjectionFixture(t, false)
	order := make([]int64, 102)
	for i := range order {
		order[i] = 2 + int64(i)
	}
	req := reviews.ObservationRequest{
		ExpectedRevision: adjudicationRevision(0), RepositoryID: 801, Source: "pin-batch-fixture", ObservedAt: stamp(),
		Queue: []reviews.PullInput{projectionPull(order[0]), projectionPull(order[100]), projectionPull(order[101])},
	}
	w := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "seed-pin-batches", encoded(req))
	if w.Code != 201 {
		t.Fatal("ordinary observation did not publish", w.Code)
	}
	if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		full, err := reviews.PinSelectionSourceMetadata(ctx, tx, attemptProject, order)
		if err != nil {
			return err
		}
		wantNumbers := []int64{order[0], order[100], order[101]}
		want, err := reviews.PinSourceMetadata(ctx, tx, attemptProject, wantNumbers)
		if err != nil {
			return err
		}
		if len(want) != len(wantNumbers) || !reflect.DeepEqual(full, want) {
			t.Fatalf("batch pins differ from the exact same snapshot, got %d want %d", len(full), len(want))
		}
		empty, err := reviews.PinSelectionSourceMetadata(ctx, tx, attemptProject, order[1:100])
		if err != nil {
			return err
		}
		if empty == nil || len(empty) != 0 {
			t.Fatal("enabled projection did not distinguish absent facts from disabled pins")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRunSelectionPublishesLongVerifiedPrefixInOneSnapshot(t *testing.T) {
	f := attemptProjectionFixture(t, false)
	order := make([]int64, 103)
	for i := range order {
		order[i] = int64(i + 1)
	}
	revision := int64(1)
	if _, err := f.e.Configure(t.Context(), f.scope(t, attemptProject, f.admin, true), "long-selection-order", Configuration{
		ExpectedRevision: &revision, CapabilityID: "test-capability", Mode: "independent", Queue: order, Channels: []string{"cli"},
	}); err != nil {
		t.Fatal(err)
	}
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?,'selection-worker','Selector')`, attemptProject)
	req := reviews.ObservationRequest{
		ExpectedRevision: adjudicationRevision(0), RepositoryID: 801, Source: "long-selection-fixture", ObservedAt: stamp(),
		Queue: []reviews.PullInput{projectionPull(1), projectionPull(101), projectionPull(102), projectionPull(103)},
	}
	w := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "seed-long-selection", encoded(req))
	if w.Code != 201 {
		t.Fatal("ordinary observation did not publish", w.Code)
	}
	var prior int64
	if err := f.store.DB().QueryRow(`SELECT revision FROM review_workspace WHERE project_id=?`, attemptProject).Scan(&prior); err != nil {
		t.Fatal(err)
	}
	want := int64(102)
	reader := &refreshTestReader{pull: func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
		p := reviewprovider.Pull{
			RepositoryID: 801, Number: n, Title: fmt.Sprintf("Fresh PR %d", n), State: "open",
			HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), BaseRef: "main", ChangedFiles: 1,
		}
		if n < want {
			p.State, p.Merged = "closed", true
		}
		return p, nil
	}}
	receipt, _ := selectionEnqueue(t, f, "long-selection", "cli", &want)
	selectionNext(t, f, reader)
	selected := selectionRead(t, f, receipt.ID)
	if selected.State != "selected" || selected.OperationID == "" {
		t.Fatalf("long prefix was not admitted: %+v", selected)
	}
	op, err := f.e.ReadOperation(t.Context(), selectionScope(t, f, attemptProject, f.writer, "read"), selected.OperationID)
	if err != nil || op.PullNumber != want || op.HeadSHA != strings.Repeat("a", 40) || reader.calls.Load() != want+1 {
		t.Fatal("selection did not use exactly the asserted candidate", op, reader.calls.Load(), err)
	}
	var current int64
	if err := f.store.DB().QueryRow(`SELECT revision FROM review_workspace WHERE project_id=?`, attemptProject).Scan(&current); err != nil || current != prior+1 {
		t.Fatalf("source prefix did not settle in one snapshot: %d -> %d (%v)", prior, current, err)
	}
	for _, n := range []int64{1, 101, 102, 103} {
		var v int64
		var title string
		err := f.store.DB().QueryRow(`SELECT version_revision,title FROM review_pull_versions
			WHERE project_id=? AND number=? ORDER BY version_revision DESC LIMIT 1`, attemptProject, n).Scan(&v, &title)
		wantTitle, wantRevision := fmt.Sprintf("Fresh PR %d", n), current
		if n == 103 {
			wantTitle, wantRevision = projectionPull(n).Title, prior
		}
		if err != nil || title != wantTitle || v != wantRevision {
			t.Fatalf("PR %d: expected publication revision %d and title %q, got revision %d and title %q (%v)", n, wantRevision, wantTitle, v, title, err)
		}
	}
	if count := attemptCount(t, f.store, `SELECT count(*) FROM review_execution_attempts`); count != 0 {
		t.Fatal("local selection incorrectly performed a review", count)
	}
}
