package reviewexec

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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
	d.ciGateState, d.hints[lifecycleEnrichment] = "pending", lifecycleHint{}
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

// Exercise the same authenticated handler and asynchronous callback as fcd.
func TestQueuedWebhookPushKeepsFirstReceipt(t *testing.T) {
	f, s, _ := lifecycleFixture(t)
	attachLifecycleHints(t, f, s)
	q := &f.e.webhookHints
	q.workers = cap(webhookHintSlots) // merge both before admitting either
	secret := make([]byte, 32)
	var first time.Time
	handler, err := githubhook.New(secret, func(ctx context.Context, h githubhook.Hint) error {
		if first.IsZero() {
			first = githubhook.ReceivedPushAt(ctx)
		}
		return f.e.QueueGitHubHint(ctx, h)
	})
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	body := `{"repository":{"id":801},"ref":"refs/heads/topic","after":"` + head + `","deleted":false}`
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	for i := range 2 {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-GitHub-Event", "push")
		r.Header.Set("X-GitHub-Delivery", fmt.Sprintf("11111111-2222-4333-8444-%012d", i+1))
		r.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 202 {
			t.Fatalf("push %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	if len(q.pending) != 1 {
		t.Fatal("expected a single merged push", len(q.pending))
	}
	q.workers = 1
	f.e.runWebhookHints()
	if got := s.ciPushes[ciPushKey{801, "topic", head}]; first.IsZero() || !got.Equal(first) {
		t.Fatalf("queued push recorded %v, want first receipt %v", got, first)
	}
}
