package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func unreadableProgress(t *testing.T, f *attemptFixture, channel string, strict bool) (ComparisonState, error) {
	t.Helper()
	var state ComparisonState
	err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) (err error) {
		if strict {
			state, err = channelProgress(ctx, tx, attemptProject, 801, 2, channel)
		} else {
			state, err = f.e.nextReviewProgress(ctx, tx, attemptProject, 801, 2, channel)
		}
		return err
	})
	return state, err
}

// requireStrictProgressRefusal proves the merge check does not pass the PR.
func requireStrictProgressRefusal(t *testing.T, f *attemptFixture, channel string) {
	t.Helper()
	if state, err := unreadableProgress(t, f, channel, true); err == nil && state.Covered && !state.Pending {
		t.Fatal("an unreadable result passed the merge check", state)
	}
}

func TestUnreadableResultLetsNextReviewRun(t *testing.T) {
	for name, statement := range map[string]string{
		"empty result":     `UPDATE review_execution_evidence SET body_json='{}'`,
		"damaged result":   `UPDATE review_execution_evidence SET body_json='"lost"'`,
		"damaged decision": `UPDATE review_adjudication_state SET body_json='{"findings":['`,
	} {
		t.Run(name, func(t *testing.T) {
			f, a, id, _ := coverageFixture(t, 1, false)
			adjudicationDecide(t, f, id, "decide", 0, 0, "accepted")
			adjudicationComplete(t, f, a)
			if state, err := unreadableProgress(t, f, "cli", false); err != nil || !state.Pending {
				t.Fatal("a readable unfinished result did not hold", state, err)
			}
			admissionSQL(t, f, statement)
			// The same damage without the trigger that notices it.
			for _, proof := range []string{"dirty", "pending"} {
				admissionSQL(t, f, `UPDATE review_comparison_proofs SET state='`+proof+`'`)
				if state, err := unreadableProgress(t, f, "cli", false); err != nil || state.Pending || state.Covered {
					t.Fatal(proof, "an unreadable result held the next review", state, err)
				}
				requireStrictProgressRefusal(t, f, "cli")
			}
			// Its next review shows a place in the queue too.
			f.enqueue(t, attemptProject, "next-review", "cli", 2, 1)
			if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				waits, err := laneWaits(ctx, tx, attemptProject, 801, 2, "cli", false)
				if err == nil && !waits {
					t.Error("an unreadable result hid the next review's place")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var detail string
			f.e.reportRecordFault = func(_ context.Context, _, text string) error { detail = text; return nil }
			f.e.reportUnreadable(t.Context())
			if !strings.Contains(detail, "New reviews of the PR go on") {
				t.Fatal("unreadable result not reported", detail)
			}
		})
	}
}

func TestUnreadablePartialResultLetsNextReviewRun(t *testing.T) {
	f, a, _, _ := coverageFixture(t, 1, true)
	if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "failed", "coverage_incomplete", ""); err != nil {
		t.Fatal(err)
	}
	if state, err := unreadableProgress(t, f, "cli", false); err != nil || !state.Pending {
		t.Fatal("undecided partial findings did not hold", state, err)
	}
	admissionSQL(t, f, `UPDATE review_execution_evidence SET body_json='"lost"'`)
	if state, err := unreadableProgress(t, f, "cli", false); err != nil || state.Pending {
		t.Fatal("an unreadable partial result held the next review", state, err)
	}
	if _, err := unreadableProgress(t, f, "cli", true); err == nil {
		t.Fatal("the merge check passed over an unreadable partial result")
	}
}

func TestUnreadableRoundCountsAsUsed(t *testing.T) {
	f := roundFixture(t)
	roundGrant(t, f, 2, "cli", 0, 0, 2, "first")
	_, evidence := roundCapture(t, f, 0, true)
	admissionSQL(t, f, `UPDATE review_execution_evidence SET body_json='{}' WHERE id=?`, evidence)
	if state, err := unreadableProgress(t, f, "cli", false); err != nil || state.Pending || state.RoundsComplete {
		t.Fatal("one unreadable round of two held or ended the lane", state, err)
	}
	_, evidence = roundCapture(t, f, 1, true)
	admissionSQL(t, f, `UPDATE review_execution_evidence SET body_json='{}' WHERE id=?`, evidence)
	if state, err := unreadableProgress(t, f, "cli", false); err != nil || state.Pending || !state.RoundsComplete {
		t.Fatal("two unreadable rounds left the limit open", state, err)
	}
	requireStrictProgressRefusal(t, f, "cli")
}

// A newer full review with decided findings makes up for one that was lost.
func TestNewerReviewReplacesUnreadableResult(t *testing.T) {
	f := roundFixture(t)
	roundGrant(t, f, 2, "cli", 0, 0, 2, "first")
	_, lost := roundCapture(t, f, 0, true)
	admissionSQL(t, f, `UPDATE review_execution_evidence SET body_json='{}' WHERE id=?`, lost)
	if _, err := unreadableProgress(t, f, "cli", true); err == nil {
		t.Fatal("an unreadable result alone passed the merge check")
	}
	a, evidence := roundCapture(t, f, 1, true)
	if state, err := unreadableProgress(t, f, "cli", true); err == nil && !state.Pending {
		t.Fatal("a newer review with undecided findings replaced it", state)
	}
	roundRejectAndFinalize(t, f, a, evidence, 0)
	state, err := unreadableProgress(t, f, "cli", true)
	if err != nil || state.Pending || !state.Covered || !state.RoundsComplete {
		t.Fatal("a newer decided review did not replace the lost one", state, err)
	}
	// An older review never makes up for a newer lost one.
	admissionSQL(t, f, `UPDATE review_operations SET created_at='2020-01-01T00:00:00Z' WHERE id=?`, a.OperationID)
	admissionSQL(t, f, `UPDATE review_comparison_proofs SET state='ready' WHERE operation_id=?`, a.OperationID)
	if _, err := unreadableProgress(t, f, "cli", true); err == nil {
		t.Fatal("an older review replaced a newer lost one")
	}
}
