package reviewexec

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCLIQuotaEstimateUsesConservativeCompletedCohort(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	window := time.Hour
	run := func(delta time.Duration, remaining int64) cliQuotaRun {
		at := now.Add(delta)
		return cliQuotaRun{at.Add(-time.Second), at, at.Add(time.Minute), remaining}
	}
	exact := []cliQuotaRun{run(-58*time.Minute, 3), run(-12*time.Minute, 2), run(-3*time.Minute, 1)}
	if got := cliQuotaEstimate(now, now, window, 3, slices.Clone(exact)); !got.Equal(now.Add(3 * time.Minute)) {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		name string
		edit func([]cliQuotaRun) []cliQuotaRun
	}{
		{"missing or outside usage", func(x []cliQuotaRun) []cliQuotaRun { return x[1:] }},
		{"unreconciled allowance", func(x []cliQuotaRun) []cliQuotaRun { x[1].remaining = 1; return x }},
		{"overlap", func(x []cliQuotaRun) []cliQuotaRun { x[0].finished = x[1].started; return x }},
		{"first preflight outside", func(x []cliQuotaRun) []cliQuotaRun { x[0] = run(-window, 3); return x }},
		{"latest still running", func(x []cliQuotaRun) []cliQuotaRun { x[2].finished = now; return x }},
		{"past fallback", func(x []cliQuotaRun) []cliQuotaRun { x[0] = run(-19*time.Minute, 3); return x }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cliQuotaEstimate(now, now, window, 3, tc.edit(slices.Clone(exact))); !got.IsZero() {
				t.Fatal(got)
			}
		})
	}
	retry := now.Add(3 * time.Minute)
	if got := cliQuotaEstimate(retry, retry, window, 3, slices.Clone(exact)); !got.IsZero() {
		t.Fatal("same cohort reused", got)
	}
	if got := cliQuotaEstimate(now.Add(-time.Second), now, window, 3, slices.Clone(exact)); !got.IsZero() {
		t.Fatal("clock rollback", got)
	}
}

func TestCLIQuotaEstimateRetainedSuccessfulNativeReview(t *testing.T) {
	ctx := t.Context()
	f, a, capture := evidenceFixture(t, "cli", false, 3)
	anchor := capture.ExpectedAnchor
	const windowMS = 240000
	in := CLIAllowanceObservation{Anchor: anchor, ObservedAt: stamp(), Remaining: 1, Limit: 1, RollingWindowMS: windowMS, ChangedFiles: 1}
	if err := f.e.RecordCLIAllowance(ctx, a.ProjectID, a.ID, a.Revision, in); err != nil {
		t.Fatal(err)
	}
	a, err := f.e.Admit(ctx, a.ProjectID, a.ID, a.Revision, anchor, "")
	if err != nil {
		t.Fatal(err)
	}
	capture.StartedAt = stamp()
	started := stamp()
	if err := f.e.RecordActivityEvidence(ctx, a.ProjectID, a.ID, ActivityEvidence{AttemptID: a.ID, HeadSHA: anchor.CandidateSHA, Kind: "cli_process_spawned", ObservedAt: started, ProcessStartedAt: started}); err != nil {
		t.Fatal(err)
	}
	capture.FinishedAt = stamp()
	if _, err = f.e.RecordReviewEvidence(ctx, a.ProjectID, a.ID, capture); err != nil {
		t.Fatal(err)
	}
	a, err = f.e.Advance(ctx, a.ProjectID, a.ID, a.Revision, "completed", "capture_retained", "")
	if err != nil {
		t.Fatal(err)
	}
	o, err := readOperationBase(ctx, f.store.DB(), a.ProjectID, a.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	record, err := readCLIAllowanceRecord(ctx, f.store.DB(), o, a)
	if err != nil {
		t.Fatal(err)
	}
	observed := time.Now().UTC()
	record.Observation.ObservedAt = observed.Format(time.RFC3339Nano)
	record.Observation.Remaining = 0
	want := mustWaitTime(capture.FinishedAt).Add(4 * time.Minute)
	if got := retainedCLIQuotaEstimate(ctx, f.store.DB(), record, observed); !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	account := record.Account
	record.Account = "another-account"
	if got := retainedCLIQuotaEstimate(ctx, f.store.DB(), record, observed); !got.IsZero() {
		t.Fatal("other account supplied estimate", got)
	}
	record.Account = account
	// A capture beyond the estimator's optional work budget is not a
	// scheduling error or a reason to cancel the parent read.
	admissionSQL(t, f, `UPDATE review_execution_evidence SET body_json=body_json||? WHERE attempt_id=?`, strings.Repeat(" ", cliEstimateCaptureBytes), a.ID)
	if got := retainedCLIQuotaEstimate(ctx, f.store.DB(), record, observed); !got.IsZero() || ctx.Err() != nil {
		t.Fatal("oversized capture did not use fallback", got, ctx.Err())
	}

}
