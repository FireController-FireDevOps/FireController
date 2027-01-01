package reviewexec

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A burst of deliveries is accepted at once while both admission slots are
// busy; identical hints merge, and the queued hint is admitted once a slot frees.
func TestQueuedWebhookHintsAcceptWhileBusyAndMerge(t *testing.T) {
	f, s, _ := lifecycleFixture(t)
	attachLifecycleHints(t, f, s)
	pull := lifecyclePull(2)
	r := externalReader(externalSnapshot(0, pull.HeadSHA))
	r.pull = func(context.Context, string, int64) (reviewprovider.Pull, error) { return pull, nil }
	lifecycleTick(t, f, s, r)
	key := lifecycleKey{attemptProject, 2}
	d := s.due[key]
	d.hints[lifecycleEnrichment] = lifecycleHint{}
	s.due[key] = d

	// Hold the workers too: one could otherwise take the first hint off the
	// queue before the next identical one arrives.
	q := &f.e.webhookHints
	q.workers = cap(webhookHintSlots)
	for range cap(webhookHintSlots) {
		webhookHintSlots <- struct{}{}
	}
	release := sync.OnceFunc(func() {
		for range cap(webhookHintSlots) {
			<-webhookHintSlots
		}
	})
	t.Cleanup(release)
	hint := githubhook.Hint{RepositoryID: 801, CI: true, HeadSHA: pull.HeadSHA, Started: true}
	for range 50 {
		if err := f.e.QueueGitHubHint(t.Context(), hint); err != nil {
			t.Fatal("busy admission refused a delivery", err)
		}
	}
	hint.Started = false // a finished check merges into the started ones
	if err := f.e.QueueGitHubHint(t.Context(), hint); err != nil {
		t.Fatal(err)
	}
	q.mu.Lock()
	queued := len(q.pending)
	q.mu.Unlock()
	if queued != 1 {
		t.Fatal("identical hints did not merge", queued)
	}
	for range cap(webhookHintSlots) {
		go f.e.runWebhookHints()
	}
	release()
	f.e.waitWebhookHints()
	s.mu.Lock()
	wanted := s.due[key].hints[lifecycleEnrichment].wanted
	s.mu.Unlock()
	if wanted != 1 {
		t.Fatal("merged hint lost its finished check, or was admitted more than once", wanted)
	}
}

func TestWebhookHintKeyKeepsFieldsApart(t *testing.T) {
	head := strings.Repeat("a", 40)
	push := githubhook.Hint{RepositoryID: 1, Metadata: true, HeadSHA: head, BranchRef: "main"}
	deleted := githubhook.Hint{RepositoryID: 1, Metadata: true, BranchRef: head + "main"}
	if webhookHintKey(push) == webhookHintKey(deleted) {
		t.Fatal("a branch deletion absorbs a push to another branch")
	}
}

func TestQueuedWebhookHintOrderAfterMergeAndReadmission(t *testing.T) {
	f, _, _ := lifecycleFixture(t)
	q := &f.e.webhookHints
	// Hold admission so this test controls exactly when each hint leaves.
	q.workers = cap(webhookHintSlots)
	add := func(repo int64, started bool, pulls ...int64) {
		t.Helper()
		if err := f.e.QueueGitHubHint(t.Context(), githubhook.Hint{
			RepositoryID: repo, CI: true, Started: started, PullNumbers: pulls,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, true)
	add(2, true, 2, 3)
	add(3, true)
	take := func(repo int64, started bool) {
		t.Helper()
		q.mu.Lock()
		defer q.mu.Unlock()
		if len(q.pending) == 0 {
			t.Fatal("lost a hint")
		}
		got := q.pop()
		q.idle.Done()
		if got.RepositoryID != repo || got.Started != started {
			t.Fatalf("got %+v, want repo %d started=%t", got, repo, started)
		}
	}
	take(1, true)
	add(2, false, 3, 2)
	add(1, false)
	take(2, false)
	take(3, true)
	take(1, false)
	if len(q.pending) != 0 || len(q.byKey) != 0 {
		t.Fatal("the drained queue retained a hint")
	}
}
