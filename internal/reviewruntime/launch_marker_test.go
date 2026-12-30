package reviewruntime

import (
	"context"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprocess"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviewworkspace"
)

func launchReason(t *testing.T, f *cliDriverFixture, operation string) string {
	t.Helper()
	var reason string
	if err := f.store.DB().QueryRow(`SELECT reason FROM review_operations WHERE id=?`, operation).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	return reason
}

func recoveredState(t *testing.T, f *cliDriverFixture, engine *reviewexec.Engine, operation string) string {
	t.Helper()
	if err := engine.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	o, err := engine.ReadOperation(t.Context(), f.scope(t, f.writer, false), operation)
	if err != nil {
		t.Fatal(err)
	}
	return o.State
}

func TestHostedDriverRecordsLaunchBeforePosting(t *testing.T) {
	f := newHostedDriverFixture(t)
	op, a := f.prepareHosted(t)
	if launchReason(t, f.cliDriverFixture, op.ID) != "launch_pending" {
		t.Fatal("admission did not mark the unsent review")
	}
	during := "not posted"
	f.provider.postHook = func() {
		during = launchReason(t, f.cliDriverFixture, op.ID)
		// A process killed here cannot know whether the comment arrived.
		if state := recoveredState(t, f.cliDriverFixture, f.engine, op.ID); state != "uncertain" {
			t.Error("a posted review was released", state)
		}
	}
	if _, err := f.hosted.Dispatch(t.Context(), op, a, f.callback(t, &a)); err != nil || during != "" || f.provider.reviews != 1 {
		t.Fatal("the review was posted before its launch was recorded", during, f.provider.reviews, err)
	}
}

func TestHostedDriverPostsNothingWithoutLaunchRecord(t *testing.T) {
	f := newHostedDriverFixture(t)
	op, a := f.prepareHosted(t)
	if err := f.engine.BeginLaunch(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	result, err := f.hosted.Dispatch(t.Context(), op, a, f.callback(t, &a))
	if err != nil || result.State != "failed" || f.provider.reviews != 0 {
		t.Fatal("a second launch of one attempt was posted", result, err)
	}
}

// unsentPostProvider models a stop that ends the request before it leaves.
type unsentPostProvider struct {
	*driverHostedProvider
	stop context.CancelFunc
}

func (p *unsentPostProvider) PostIssueComment(context.Context, string, int64, string) (reviewprovider.IssueComment, error) {
	p.stop()
	return reviewprovider.IssueComment{}, &reviewprovider.Error{Code: "provider_unavailable"}
}

func TestHostedStopBeforeRequestLeavesReviewUnsent(t *testing.T) {
	f := newHostedDriverFixture(t)
	op, a := f.prepareHosted(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	f.hosted.provider = &unsentPostProvider{driverHostedProvider: f.provider, stop: stop}
	result, err := f.hosted.Dispatch(ctx, op, a, f.callback(t, &a))
	if err != nil || result.State != "failed" || launchReason(t, f.cliDriverFixture, op.ID) != "launch_pending" {
		t.Fatal("an unsent review counts as sent", result, err)
	}
	if state := recoveredState(t, f.cliDriverFixture, f.engine, op.ID); state != "queued" {
		t.Fatal("an unsent review was lost", state)
	}
}

func TestCLIDriverRecordsLaunchBeforeStarting(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		f := newCLIDriverFixture(t)
		op, a := f.prepareAdmit(t, 2, 1, "launch-record")
		if launchReason(t, f, op.ID) != "launch_pending" {
			t.Fatal("admission did not mark the unsent review")
		}
		ctx, stop := context.WithCancel(t.Context())
		during := "not started"
		f.driver.review = func(context.Context, reviewworkspace.Workspace) (reviewprocess.Capture, error) {
			during = launchReason(t, f, op.ID)
			if stopped {
				stop()
			}
			return reviewprocess.Capture{ExitCode: -1}, &reviewprocess.Error{Code: "process_failed"}
		}
		result, err := f.driver.Dispatch(ctx, op, a, nil)
		stop()
		if err != nil || result.State != "failed" || result.Reason != "process_not_started" || during != "" {
			t.Fatal("the review started before its launch was recorded", during, result, err)
		}
		want, state := "uncertain", recoveredState(t, f, f.engine, op.ID)
		if stopped {
			want = "queued"
		}
		if state != want {
			t.Fatal("wrong outcome for a process that never started", stopped, state)
		}
	}
}
