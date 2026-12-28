package reviewexec

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
)

// Exercise several kinds of damage in one snapshot. Both readers must
// present the same choices, in the same order, with the same fix tokens.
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
		return nil
	})
}
