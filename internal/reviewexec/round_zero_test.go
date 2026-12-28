package reviewexec

import (
	"strings"
	"testing"
)

func TestRoundZeroKeepsQueuedAndRunning(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			f := roundFixture(t)
			roundGrant(t, f, 2, channel, 0, 2, 3, "initial")
			op := f.enqueue(t, attemptProject, "waiting", channel, 2, 1)
			kept := roundGrant(t, f, 2, channel, 1, 0, 0, "keep")
			if kept.Pending != 1 || kept.MaximumTotal != 1 || roundOperation(t, f, op.ID).State != "queued" {
				t.Fatal("lost queued review", kept)
			}
			f.start(t, attemptProject, op)
			if re := roundGrant(t, f, 2, channel, 1, 0, 0, "keep"); re != kept {
				t.Fatal("replay changed", re)
			}
			roundGrant(t, f, 2, channel, 2, 0, 0, "keep-running")
			if _, err := f.e.RoundAdmission(t.Context(), attemptProject, op.ID); err != nil {
				t.Fatal(err)
			}
			if c := roundRead(t, f, 2, channel); c.Closed || c.Maximum != 1 || c.Minimum != 0 {
				t.Fatal(c)
			}
		})
	}
}

func TestRoundZeroKeepsDecisionsUntilFinalization(t *testing.T) {
	f := roundFixture(t)
	roundGrant(t, f, 2, "cli", 0, 2, 6, "initial")
	a, id := roundCapture(t, f, 0, true)
	kept := roundGrant(t, f, 2, "cli", 1, 0, 0, "keep")
	if kept.Pending != 1 || kept.MaximumTotal != 1 {
		t.Fatal(kept)
	}
	_, err := f.e.Enqueue(t.Context(), f.scope(t, attemptProject, f.writer, false), "extra", Request{ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: "cli", HeadSHA: strings.Repeat("a", 40)})
	if err == nil {
		t.Fatal("allowed another review while decisions held the last round")
	}
	roundFinalize(t, f, a, id, 0, true)
	if c := roundRead(t, f, 2, "cli"); c.Closed || c.Used != 1 || !roundDone(c) {
		t.Fatal(c)
	}
}

func TestRoundZeroBeforeRequestNeedsAQueuePlace(t *testing.T) {
	f := queueEnrollmentFixture(t)
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?,'selection-worker','Selector')`, attemptProject)
	configureQueue(t, f, 0, 2, 4)
	for _, number := range []int64{2, 4} {
		publishPRDebtStatus(t, f, number, projectionPull(number).HeadSHA, "Synthetic PR", "success", false)
	}
	schedulingEnable(t, f, 0, true)
	// CLI has no automatic request or place. A zero grant cannot manufacture one.
	c := roundRead(t, f, 4, "cli")
	zero := int64(0)
	_, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.writer, false), "nothing", 4, "cli", RoundControlRequest{Action: "grant", ExpectedRevision: &c.Revision, Minimum: &zero, Maximum: &zero})
	attemptCode(t, err, "review_round_nothing_pending")
	if roundRead(t, f, 4, "cli") != c {
		t.Fatal("changed idle lane")
	}
	c = roundRead(t, f, 4, "hosted")
	kept := roundGrant(t, f, 4, "hosted", c.Revision, 0, 0, "place")
	if kept.Pending != 1 || kept.MaximumTotal != 1 {
		t.Fatal(kept)
	}
	op := f.enqueue(t, attemptProject, "next", "hosted", 4, 1)
	if _, err := f.e.RoundAdmission(t.Context(), attemptProject, op.ID); err != nil {
		t.Fatal(err)
	}
	if actual := roundGrant(t, f, 4, "hosted", kept.Revision, 0, 0, "requested"); actual.Pending != 1 || actual.MaximumTotal != 1 {
		t.Fatal("counted both place and request", actual)
	}
}
