package reviewexec

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
)

// The full scan, the project list and the background check must present
// the same choices in the same order, with the same fix tokens.
func TestRecordHoldsBatchMatchesFullScan(t *testing.T) {
	f := newFixFixture(t)
	zero, on := int64(0), true
	if _, err := f.e.ConfigurePullScheduling(t.Context(), f.scope(t, attemptProject, f.admin, true), "pause", 4, PullSchedulingRequest{ExpectedRevision: &zero, Paused: &on, Reason: "Waiting"}); err != nil {
		t.Fatal(err)
	}
	roundGrant(t, f.attemptFixture, 2, "hosted", 0, 1, 2, "grant-hosted")
	f.damage(t, "UPDATE review_pull_scheduling SET paused='lost' WHERE pull_number=4")
	f.damage(t, "UPDATE review_round_controls SET maximum='lost' WHERE channel='hosted' AND pull_number=2")
	f.damage(t, "INSERT INTO review_route_policy_invalidations(project_id,target_pull_number,route_id) VALUES(?,4,'route-four')", attemptProject)
	background, err := f.e.RecordHolds(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	f.read(t, func(ctx context.Context, tx *sql.Tx) error {
		want, err := f.e.recordHolds(ctx, tx, attemptProject, 0)
		if err != nil {
			return err
		}
		got, err := f.e.collectRecordHolds(ctx, tx, attemptProject, 0, true)
		if err != nil {
			return err
		}
		if len(want) != 3 || !reflect.DeepEqual(want, got) {
			t.Fatalf("full scan %+v, batch %+v", want, got)
		}
		if !reflect.DeepEqual(want, background) {
			t.Fatalf("full scan %+v, background %+v", want, background)
		}
		return nil
	})
}

func TestBatchRoundValidationKeepsPendingAndDamagedLanes(t *testing.T) {
	f := newFixFixture(t)
	roundGrant(t, f.attemptFixture, 2, "hosted", 0, 1, 3, "hosted")
	roundGrant(t, f.attemptFixture, 2, "cli", 0, 1, 3, "cli")
	receipt := f.enqueue(t, attemptProject, "queued", "cli", 2, 1)
	roundBind(t, f.attemptFixture, receipt.ID)
	check := func(hosted bool, holds int) {
		t.Helper()
		f.read(t, func(ctx context.Context, tx *sql.Tx) error {
			candidates, err := listHoldCandidates(ctx, tx, attemptProject, []int64{2, 4})
			if err != nil {
				return err
			}
			if got := candidates[2].rounds; got != [2]bool{true, hosted} {
				t.Fatalf("lanes requiring detailed checks: %v", got)
			}
			full, err := f.e.recordHolds(ctx, tx, attemptProject, 0)
			if err != nil {
				return err
			}
			batch, err := f.e.collectRecordHolds(ctx, tx, attemptProject, 0, true)
			if err != nil {
				return err
			}
			if len(full) != holds || !reflect.DeepEqual(full, batch) {
				t.Fatalf("full %+v batch %+v", full, batch)
			}
			return nil
		})
	}
	check(false, 0)
	// A binary value with the same bytes is still a damaged history entry.
	f.damage(t, "UPDATE review_round_changes SET body_json=CAST(body_json AS BLOB) WHERE channel='hosted'")
	check(true, 1)
	f.damage(t, "DELETE FROM review_round_controls WHERE channel='hosted'")
	check(true, 1)
	// The control and histories decode, but the pending operation requires
	// the grant action as well. Never clear that lane on control evidence alone.
	f.damage(t, "UPDATE review_round_changes SET action='close' WHERE channel='cli'")
	check(true, 2)
}
