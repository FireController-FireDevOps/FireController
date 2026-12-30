package reviewruntime

import (
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A request whose comment never reached the PR gives its place back once
// complete readings ten minutes apart miss it, and automatic scheduling may ask again for the same PR.
func TestLostHostedRequestIsReleasedAfterTenMinutes(t *testing.T) {
	f, a, p := schedulerUncertainFixture(t)
	kept := f.provider.comments
	f.provider.comments = nil
	for _, comment := range kept {
		if comment.ID != 200 {
			f.provider.comments = append(f.provider.comments, comment)
		}
	}
	count := func(want int64, query string, args ...any) {
		t.Helper()
		var got int64
		if err := f.store.DB().QueryRow(query, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %d, want %d (%v)", query, got, want, err)
		}
	}
	const reserved = `SELECT count(*) FROM review_execution_reservations`
	query, err := f.engine.ReadHostedAllowanceQuery(t.Context(), f.project, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	recover := func() RecoveredHosted {
		t.Helper()
		result, err := RecoverHosted(t.Context(), p, f.hostedCaptures, f.engine, f.project, a.ID, f.capability.ID, query.PostingActor, f.hosted.providerActor())
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	// Right after the stop, a missing comment proves nothing.
	if got := recover(); got.State != "uncertain" || got.Reason != "trigger_not_proven" {
		t.Fatal(got)
	}
	count(1, reserved)
	look := func(after time.Duration, want bool) {
		t.Helper()
		released, err := f.engine.ReleaseLostHosted(t.Context(), f.project, a.ID, a.Revision, time.Now().Add(after))
		if err != nil || released != want {
			t.Fatal(after, released, err)
		}
	}
	look(2*time.Minute, false)
	look(4*time.Minute, false)
	look(11*time.Minute, false)
	count(1, reserved)
	look(12*time.Minute+time.Second, true)
	count(0, reserved)
	count(1, `SELECT count(*) FROM review_operations WHERE id=? AND state='failed' AND reason=?`, a.OperationID, reviewexec.HostedRequestLostReason)
	if f.provider.reviews != 1 {
		t.Fatal("recovery posted a review")
	}
	// It is retried before anyone is alerted, and alerted if no retry comes.
	count(0, `SELECT count(*) FROM review_operations o WHERE `+reviewexec.FaultStopSQL("o"))
	count(1, `SELECT count(*) FROM review_operations o WHERE `+reviewexec.FaultRetryOverdueSQL("o"), time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano))
}

func TestFoundOrUnreadableHostedRequestIsNotLost(t *testing.T) {
	f, a, p := schedulerUncertainFixture(t)
	query, err := f.engine.ReadHostedAllowanceQuery(t.Context(), f.project, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if released, err := f.engine.ReleaseLostHosted(t.Context(), f.project, a.ID, a.Revision, time.Now().Add(2*time.Minute)); err != nil || released {
		t.Fatal(released, err)
	}
	p.alterSnapshot = func(s *reviewprovider.HostedPublicationSnapshot) { s.Complete = false }
	if got, err := RecoverHosted(t.Context(), p, f.hostedCaptures, f.engine, f.project, a.ID, f.capability.ID, query.PostingActor, f.hosted.providerActor()); err != nil || got.State != "uncertain" || got.Reason != "observation_incomplete" {
		t.Fatal(got, err)
	}
	// The comment shows up late: the review carries on under it.
	p.alterSnapshot = nil
	got, err := RecoverHosted(t.Context(), p, f.hostedCaptures, f.engine, f.project, a.ID, f.capability.ID, query.PostingActor, f.hosted.providerActor())
	if err != nil || got.TriggerCommentID != 200 {
		t.Fatal(got, err)
	}
	// Two late readings that still miss it can't release it.
	for _, after := range []time.Duration{9 * time.Minute, 20 * time.Minute} {
		if released, err := f.engine.ReleaseLostHosted(t.Context(), f.project, a.ID, a.Revision, time.Now().Add(after)); released {
			t.Fatal("a confirmed request was released", after, err)
		}
	}
	var state string
	if err := f.store.DB().QueryRow(`SELECT state FROM review_operations WHERE id=?`, a.OperationID).Scan(&state); err != nil || state == "failed" {
		t.Fatal("the confirmed review did not carry on", state, err)
	}
}
