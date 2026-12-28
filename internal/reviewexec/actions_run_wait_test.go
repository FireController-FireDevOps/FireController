package reviewexec

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func endedRunFacts(repo string, id, runID, attempt int64) reviewprovider.ActionsRunObservation {
	facts := diagnosticRunFacts(repo, id, runID, attempt)
	facts.Run.Status, facts.Run.Conclusion = "completed", "success"
	facts.Jobs = facts.Jobs[:1]
	return facts
}

// slowPace leaves only the webhook or the deadline to cause another read.
var slowPace = actionsRunPace{reread: time.Hour, retry: time.Millisecond}

func TestActionsRunWaitEndsOnCompletedWebhook(t *testing.T) {
	f, scope, r := runDiagnosticSetup(t)
	var done atomic.Bool
	reads := make(chan struct{}, 16)
	r.readRun = func(_ context.Context, repo string, id, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
		defer func() { reads <- struct{}{} }()
		// The first read after the webhook still shows the run unfinished.
		if done.Load() && r.runCalls.Load() > 2 {
			return endedRunFacts(repo, id, runID, attempt), nil
		}
		return diagnosticRunFacts(repo, id, runID, attempt), nil
	}
	stop, finished := refreshStart(t, f, r)
	defer refreshStop(t, stop, finished)
	type answer struct {
		run ActionsRunDiagnostic
		err error
	}
	got := make(chan answer, 1)
	go func() {
		run, err := f.e.waitActionsRun(t.Context(), scope, 50, 2, 10, time.Minute, slowPace)
		got <- answer{run, err}
	}()
	<-reads
	hint := githubhook.Hint{RepositoryID: 801, CI: true, HeadSHA: strings.Repeat("c", 40), CompletedRunID: 51}
	if err := f.e.HintGitHub(t.Context(), hint); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-got:
		t.Fatal("another run ended the wait", a)
	case <-reads:
		t.Fatal("another run caused a read")
	case <-time.After(50 * time.Millisecond):
	}
	done.Store(true)
	hint.CompletedRunID = 50
	if err := f.e.HintGitHub(t.Context(), hint); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-got:
		if a.err != nil || a.run.Run.Status != "completed" || a.run.TimedOut || r.runCalls.Load() != 3 {
			t.Fatal(a, r.runCalls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the completed webhook did not end the wait")
	}
	if f.e.actionsRunWaits.count != 0 || len(f.e.actionsRunWaits.waiting) != 0 {
		t.Fatal("the wait left its place behind")
	}
}

func TestActionsRunWaitReturnsLatestStateAtDeadline(t *testing.T) {
	f, scope, r := runDiagnosticSetup(t)
	normal := r.readRun
	r.readRun = func(ctx context.Context, repo string, id, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
		if r.runCalls.Load() == 1 {
			return reviewprovider.ActionsRunObservation{}, &reviewprovider.Error{Code: "provider_observation_changed"}
		}
		return normal(ctx, repo, id, runID, attempt)
	}
	stop, finished := refreshStart(t, f, r)
	defer refreshStop(t, stop, finished)
	// Long enough for the first two reads on a slow race runner.
	got, err := f.e.waitActionsRun(t.Context(), scope, 50, 2, 10, 5*time.Second, slowPace)
	if err != nil || !got.TimedOut || got.Run.Status != "in_progress" || r.runCalls.Load() != 3 {
		t.Fatal(got, err, r.runCalls.Load())
	}
}

func TestActionsRunWaitStopsForRefusalsCancellationAndCapacity(t *testing.T) {
	f, scope, r := runDiagnosticSetup(t)
	normal := r.readRun
	r.readRun = func(context.Context, string, int64, int64, int64) (reviewprovider.ActionsRunObservation, error) {
		return reviewprovider.ActionsRunObservation{}, &reviewprovider.Error{Code: "provider_not_found"}
	}
	stop, finished := refreshStart(t, f, r)
	defer refreshStop(t, stop, finished)
	if _, err := f.e.waitActionsRun(t.Context(), scope, 50, 2, 10, time.Minute, slowPace); err == nil || r.runCalls.Load() != 1 {
		t.Fatal("a missing run was waited for", err, r.runCalls.Load())
	}
	r.readRun = normal
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := f.e.waitActionsRun(ctx, scope, 50, 2, 10, time.Minute, slowPace); err == nil {
		t.Fatal("a canceled wait returned a result")
	}
	for i := range actionsRunWaitLimit {
		if _, leave, ok := f.e.actionsRunWaits.join(actionsRunKey{801, int64(i + 1)}); !ok {
			t.Fatal("refused below the limit", i)
		} else {
			defer leave()
		}
	}
	before := r.runCalls.Load()
	if _, err := f.e.waitActionsRun(t.Context(), scope, 50, 2, 10, time.Minute, slowPace); err == nil || r.runCalls.Load() != before {
		t.Fatal("a wait above the limit was accepted", err)
	}
	if _, err := f.e.WaitActionsRunDiagnostic(t.Context(), scope, 50, 2, 10, 901); err == nil {
		t.Fatal("wait above 900 seconds accepted")
	}
}

func TestActionsRunWaitRechecksRetainedObservation(t *testing.T) {
	for _, kind := range []string{"repository", "configuration", "read_removed", "revoked", "restore_hold"} {
		t.Run(kind, func(t *testing.T) {
			f, scope, r := runDiagnosticSetup(t)
			binding, _, err := f.e.actionsBinding(t.Context(), scope)
			if err != nil {
				t.Fatal(err)
			}
			stop, done := refreshStart(t, f, r)
			defer refreshStop(t, stop, done)
			last, err := f.e.ObserveActionsRunDiagnostic(t.Context(), scope, 50, 2, 10)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := f.e.actionsRunTimeout(t.Context(), scope, binding, last); err != nil || !got.TimedOut || got.Run.ID != 50 {
				t.Fatal("unchanged binding lost the observation", got, err)
			}
			mutate, _ := diagnosticBindingMutation(t, f, kind, "test-capability")
			if err := mutate(); err != nil {
				t.Fatal(err)
			}
			if got, err := f.e.actionsRunTimeout(t.Context(), scope, binding, last); err == nil || got.Run.ID != 0 || got.TimedOut {
				t.Fatal("returned a stale observation", got, err)
			}
			if _, err := f.e.observeActionsRunDiagnostic(t.Context(), scope, 50, 2, 10, &binding); err == nil || r.runCalls.Load() != 1 {
				t.Fatal("continued polling after a binding change", err, r.runCalls.Load())
			}
		})
	}
}

func TestActionsRunWaitRetainsObservationAfterReadDeadline(t *testing.T) {
	f, scope, r := runDiagnosticSetup(t)
	r.readRun = func(ctx context.Context, repo string, id, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
		if r.runCalls.Load() == 1 {
			return diagnosticRunFacts(repo, id, runID, attempt), nil
		}
		<-ctx.Done()
		return reviewprovider.ActionsRunObservation{}, ctx.Err()
	}
	stop, finished := refreshStart(t, f, r)
	defer refreshStop(t, stop, finished)
	pace := slowPace
	pace.readBudget = time.Second
	got, err := f.e.waitActionsRun(t.Context(), scope, 50, 2, 10, time.Second, pace)
	if err != nil || !got.TimedOut || got.Run.ID != 50 || got.Run.Status != "in_progress" || r.runCalls.Load() != 2 {
		t.Fatal(got, err, r.runCalls.Load())
	}
}
