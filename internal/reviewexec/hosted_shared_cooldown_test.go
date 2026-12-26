package reviewexec

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// The rate limit is the project's: once CodeRabbit has stated a wait, no other
// Hosted request of the project asks again, even after the request that was
// told is cancelled or FireController restarts (Ben, 22 Dec 2026).
func TestHostedCooldownIsSharedAfterItsRequestIsCancelled(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	f.configure(t, otherAttemptProject, "test-capability", 0, false)
	first := f.enqueue(t, attemptProject, "told-to-wait", "hosted", 2, 1)
	due := priorityCooldown(t, f, first, 2, 3*time.Minute)
	now := due.Add(-time.Nanosecond)
	f.e.schedulingNow = func() time.Time { return now }
	timerControl(t, f, first.ID, "cancel", "new-commit")
	waiting := f.enqueue(t, attemptProject, "another-pr", "hosted", 4, 1)
	cli := f.enqueue(t, attemptProject, "cli-is-separate", "cli", 4, 1)
	// CodeRabbit keeps a separate allowance for each project's repository.
	other := f.enqueue(t, otherAttemptProject, "other-project", "hosted", 2, 1)
	restarted, err := New(f.store, attemptCapabilities)
	if err != nil {
		t.Fatal(err)
	}
	restarted.schedulingNow = f.e.schedulingNow
	for _, e := range []*Engine{f.e, restarted} {
		f.e = e
		priorityPending(t, f, cli.ID, other.ID)
		if a, err := e.StartAttempt(t.Context(), attemptProject, waiting.ID); err != nil || a.ID != "" {
			t.Fatal("another PR started during the known cooldown", a, err)
		}
	}
	scope := f.scope(t, attemptProject, f.writer, false)
	op := bindingOperation(t, f, scope, waiting.ID)
	if cause := f.e.queuedDiagnostic(t.Context(), scope, op.ID, op.Revision); cause != "hosted_prior_cooldown" {
		t.Fatal("waiting request did not name the shared cooldown", cause)
	}
	mux := http.NewServeMux()
	f.e.Register(mux)
	f.handler = mux
	field := `"hosted_cooldown_until":"` + due.UTC().Format(time.RFC3339Nano) + `"`
	progress := func(query string) string {
		w := f.request(http.MethodGet, roundProgressPath(attemptProject)+"?pull_numbers=4&"+query, f.reader, "", "")
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	if !strings.Contains(progress("view=stages&include_hosted_cooldown=true"), field) || strings.Contains(progress("view=stages"), "hosted_cooldown_until") {
		t.Fatal("shared cooldown is missing from progress or escaped its opt-in")
	}

	now = due
	if strings.Contains(progress("view=stages&include_hosted_cooldown=true"), "hosted_cooldown_until") {
		t.Fatal("ended cooldown is still shown")
	}
	priorityPending(t, f, waiting.ID, cli.ID, other.ID)
	f.start(t, attemptProject, waiting)
}

// The page names CodeRabbit's chat limit apart from its review limit, on the
// request that met it and on the lane every other request waits in (Ben, 23
// Dec 2026). Readers that did not ask for the names never get them.
func TestProgressNamesTheChatLimit(t *testing.T) {
	for _, chat := range []bool{true, false} {
		f := newAttemptFixture(t)
		f.configure(t, attemptProject, "test-capability", 0, false)
		reason := "provider_cooldown_observed"
		if chat {
			reason = reviewprovider.HostedChatCooldownReason
		}
		told := f.enqueue(t, attemptProject, "told-to-wait", "hosted", 2, 1)
		due := priorityCooldownFor(t, f, told, 2, 3*time.Minute, reason)
		now := due.Add(-time.Second)
		f.e.schedulingNow = func() time.Time { return now }
		mux := http.NewServeMux()
		f.e.Register(mux)
		f.handler = mux
		progress := func(query string) RoundProgress {
			t.Helper()
			w := f.request(http.MethodGet, roundProgressPath(attemptProject)+"?pull_numbers=2,4&view=stages&"+query, f.reader, "", "")
			var out RoundProgress
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
				t.Fatal(w.Code, w.Body.String())
			}
			return out
		}
		got := progress("include_hosted_cooldown=true&include_chat_limit=true")
		if got.HostedCooldownUntil == "" || got.HostedCooldownChatLimit != chat || got.Items[0].Channels[0].WaitChatLimit != chat || got.Items[0].Channels[1].WaitChatLimit || got.Items[1].Channels[0].WaitChatLimit {
			t.Fatal("the limit is not named", chat, got)
		}
		if old := progress("include_hosted_cooldown=true"); old.HostedCooldownChatLimit || old.Items[0].Channels[0].WaitChatLimit {
			t.Fatal("the name escaped its opt-in", old)
		}
		// Due but not started yet: the request still says which limit it met.
		now = due.Add(time.Second)
		got = progress("include_hosted_cooldown=true&include_chat_limit=true")
		if got.HostedCooldownUntil != "" || got.HostedCooldownChatLimit || got.Items[0].Channels[0].WaitChatLimit != chat {
			t.Fatal("the ended limit is wrong", chat, got)
		}
	}
}

// A paused PR cannot take the slot, so during the wait the next PR files its
// request and is the one to start when the cooldown ends.
func TestHostedCooldownLinesUpTheNextPRPastAPausedOne(t *testing.T) {
	f := schedulingFixtureWithQueue(t, []int64{2, 4})
	schedulingEnable(t, f, 0, true)
	schedulingGenerate(t, f, true)
	selectionNext(t, f, &refreshTestReader{})
	front := schedulingLatest(t, f)
	due := priorityCooldown(t, f, Receipt{ID: front.OperationID}, 2, 3*time.Minute)
	now := due.Add(-time.Minute)
	f.e.schedulingNow = func() time.Time { return now }
	schedulingGenerate(t, f, false) // the front is already lined up
	schedulingPause(t, f, 2, 0, true)
	schedulingGenerate(t, f, true)
	selectionNext(t, f, &refreshTestReader{})
	next := cliWaitRead(t, f, schedulingLatest(t, f).OperationID)
	if next.PullNumber != 4 || next.State != "queued" {
		t.Fatal("next PR did not line up behind the paused one", next)
	}
	priorityPending(t, f)
	now = due
	priorityPending(t, f, next.ID)
	f.start(t, attemptProject, Receipt{ID: next.ID})
}
