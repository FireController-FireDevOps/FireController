package reviewexec

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// mergeWaitFixture has PR 4 on a gated branch with its reviews closed, while
// GitHub blocks it because the gate's check was withdrawn.
type mergeWaitFixture struct {
	*attemptFixture
	t        *testing.T
	provider *pullMergeFixture
	pull     reviewprovider.Pull
}

func newMergeWaitFixture(t *testing.T) *mergeWaitFixture {
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4, 6)
	pull := publishQueueTopology(t, f)[4]
	pull.Mergeability, pull.MergeStateStatus = "mergeable", "BLOCKED"
	provider := &pullMergeFixture{target: reviewprovider.PullMergeTarget{
		Pull: pull, Repository: reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"},
	}}
	f.e.SetPullMergeProvider("test-capability", provider)
	for _, name := range []string{"cli", "hosted"} {
		rev := int64(1)
		if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.writer, false), "close-"+name, 4, name, RoundControlRequest{ExpectedRevision: &rev, Action: "close"}); err != nil {
			t.Fatal(err)
		}
	}
	f.e.WatchMergeGate(attemptProject, pull.BaseRef)
	return &mergeWaitFixture{f, t, provider, pull}
}

func (f *mergeWaitFixture) press(action, key, want string, status int) {
	f.t.Helper()
	res := f.request(http.MethodPost, "/api/v1/projects/"+attemptProject+"/reviews/pulls/4/merge", f.writer, key, encoded(pullMergeRequest{Action: action, HeadSHA: f.pull.HeadSHA, BaseRef: f.pull.BaseRef}))
	if res.Code != status || !strings.Contains(res.Body.String(), want) {
		f.t.Fatalf("%s: HTTP %d %s", key, res.Code, res.Body.String())
	}
}

func (f *mergeWaitFixture) row(want string, present bool) {
	f.t.Helper()
	for _, path := range []string{"/reviews/pulls/4?include_merge_status=true", "/reviews/queue?include_merge_status=true", "/reviews/queue?view=active&include_merge_status=true"} {
		res := f.request(http.MethodGet, "/api/v1/projects/"+attemptProject+path, f.reader, "", "")
		if res.Code != 200 || strings.Contains(res.Body.String(), want) != present {
			f.t.Fatalf("%s: %q present should be %v: HTTP %d %s", path, want, present, res.Code, res.Body.String())
		}
	}
}

func (f *mergeWaitFixture) pass(state MergeGateState) {
	f.t.Helper()
	state.Head, state.Base = f.pull.HeadSHA, f.pull.BaseRef
	if err := f.e.MergeGateChecked(f.t.Context(), attemptProject, time.Now(), map[int64]MergeGateState{4: state}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *mergeWaitFixture) edit(change func(*reviews.StoredMergeRequest)) {
	f.t.Helper()
	if err := f.e.changeMergeRecord(f.t.Context(), attemptProject, func(record *reviews.MergeRecord) {
		request := record.Requests[4]
		change(&request)
		record.Requests[4] = request
	}); err != nil {
		f.t.Fatal(err)
	}
}

func TestMergePressWaitsOutARecheckThenMerges(t *testing.T) {
	f := newMergeWaitFixture(t)
	early := time.Now()
	f.press("merge", "press", "waiting", 200)
	f.press("merge", "press", "waiting", 200) // A retry of the same press.
	f.row(`"merge_request":{"state":"waiting"`, true)
	if !f.e.MergeGateBusy(attemptProject) {
		t.Fatal("a waiting merge did not ask for a gate pass")
	}
	// Another merge moves the branch each time; the wait survives every recheck.
	for range 3 {
		f.pass(MergeGateState{Holding: "GitHub is still working out whether it merges cleanly into main"})
	}
	if err := f.e.MergeGateChecked(t.Context(), attemptProject, time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	f.provider.target.Pull.MergeStateStatus = "CLEAN"
	// GitHub's answer alone isn't enough, nor is a pass from before the press.
	f.pass(MergeGateState{Holding: "required CI checks are still running"})
	if err := f.e.MergeGateChecked(t.Context(), attemptProject, early, map[int64]MergeGateState{4: {Head: f.pull.HeadSHA, Base: f.pull.BaseRef, Approved: true}}); err != nil {
		t.Fatal(err)
	}
	if len(f.provider.actions) != 0 {
		t.Fatal("merged before the gate passed again")
	}
	// A new process finds the waiting merge in the database.
	f.e.WatchMergeGate(attemptProject, f.pull.BaseRef)
	// GitHub can still miss the new check for a moment.
	f.provider.refusal = &reviewprovider.Error{Code: "github_merge_refused", Message: `Required status check "FireController review gate" is expected.`}
	f.provider.afterRefusal = "CLEAN"
	f.pass(MergeGateState{Approved: true})
	f.row(`"state":"waiting"`, true)
	f.pass(MergeGateState{Approved: true})
	if !f.provider.target.Pull.Merged || len(f.provider.actions) != 2 {
		t.Fatalf("the waiting merge did not happen: %v", f.provider.actions)
	}
	f.pass(MergeGateState{Approved: true})
	if len(f.provider.actions) != 2 || f.e.MergeGateBusy(attemptProject) {
		t.Fatal("the merge was not finished once")
	}
	res := f.request(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews/pulls/4?include_merge_status=true", f.reader, "", "")
	if !strings.Contains(res.Body.String(), `"state":"merged"`) || strings.Contains(res.Body.String(), "merge_request") {
		t.Fatal(res.Body.String())
	}
}

func TestWaitingMergeIsDroppedWithItsReason(t *testing.T) {
	approved := MergeGateState{Approved: true}
	for name, test := range map[string]struct {
		change func(*mergeWaitFixture)
		state  MergeGateState
		want   string
	}{
		"new commits":  {func(f *mergeWaitFixture) { f.provider.target.Pull.HeadSHA = strings.Repeat("f", 40) }, approved, "got new commits"},
		"new target":   {func(f *mergeWaitFixture) { f.provider.target.Pull.BaseRef = "release" }, approved, "target branch changed from " /* the old one */},
		"closed":       {func(f *mergeWaitFixture) { f.provider.target.Pull.State = "closed" }, approved, "closed on GitHub"},
		"conflicts":    {func(f *mergeWaitFixture) { f.provider.target.Pull.Mergeability = "conflicting" }, approved, "merge conflicts"},
		"failed check": {func(*mergeWaitFixture) {}, MergeGateState{Refused: `"Test" failed`}, `\"Test\" failed.`},
		"reviews reopened": {func(f *mergeWaitFixture) {
			if _, err := f.e.ConfigureRoundControl(f.t.Context(), f.scope(f.t, attemptProject, f.writer, false), "reopen", 4, "cli", RoundControlRequest{ExpectedRevision: new(int64(2)), Action: "grant", Minimum: new(int64(1)), Maximum: new(int64(3))}); err != nil {
				f.t.Fatal(err)
			}
		}, approved, "reviews are open again"},
		"too long": {func(f *mergeWaitFixture) {
			f.edit(func(r *reviews.StoredMergeRequest) { r.ExpiresAt = time.Now() })
		}, MergeGateState{Holding: "required CI checks are still running"}, "still waiting on this: Required CI checks"},
		"sign-in revoked": {func(f *mergeWaitFixture) {
			f.edit(func(r *reviews.StoredMergeRequest) { r.Credential = "credential_gone" })
		}, approved, "sign-in that asked"},
		"GitHub refuses": {func(f *mergeWaitFixture) {
			f.provider.target.Pull.MergeStateStatus = "CLEAN"
			f.provider.refusal = &reviewprovider.Error{Code: "github_merge_refused", Message: "GitHub refused the merge action: Rebase is not allowed."}
		}, approved, "Rebase is not allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMergeWaitFixture(t)
			f.press("merge", "press", "waiting", 200)
			test.change(f)
			f.pass(test.state)
			record, err := f.e.readMergeRecord(t.Context(), attemptProject)
			if err != nil {
				t.Fatal(err)
			}
			got := record.Requests[4]
			if got.State != reviews.MergeDropped || !strings.Contains(got.Message, strings.ReplaceAll(test.want, `\"`, `"`)) || f.provider.target.Pull.Merged {
				t.Fatalf("got %+v", got)
			}
			// A closed PR's row has no merge state left to explain.
			f.row(`"merge_request":{"state":"dropped"`, name != "closed")
			f.press("cancel", "dismiss", "cancelled", 200)
			f.row("merge_request", false)
		})
	}
}

func TestWaitingMergeGivesUpWhenGitHubBlocksItForSomethingElse(t *testing.T) {
	f := newMergeWaitFixture(t)
	f.press("merge", "press", "waiting", 200)
	f.pass(MergeGateState{Approved: true})
	f.row(`"state":"waiting"`, true)
	f.e.mergeGates.mu.Lock()
	for id := range f.e.mergeGates.projects[attemptProject].approvedSince {
		f.e.mergeGates.projects[attemptProject].approvedSince[id] = time.Now().Add(-mergeWaitGitHubLag)
	}
	f.e.mergeGates.mu.Unlock()
	f.pass(MergeGateState{Approved: true})
	f.row("GitHub still blocks the merge", true)
}

func TestWaitingMergeCanBeCancelled(t *testing.T) {
	f := newMergeWaitFixture(t)
	f.press("cancel", "nothing", "github_merge_not_waiting", 409)
	f.press("merge", "press", "waiting", 200)
	f.press("cancel", "cancel", "cancelled", 200)
	f.press("cancel", "cancel", "cancelled", 200)
	f.provider.target.Pull.MergeStateStatus = "CLEAN"
	f.pass(MergeGateState{Approved: true})
	if len(f.provider.actions) != 0 {
		t.Fatal("a cancelled merge still happened")
	}
}

// A refusal says what is really wrong, and only a gated branch makes a press wait.
func TestMergeRefusalsGiveTheRealReason(t *testing.T) {
	f := newMergeWaitFixture(t)
	pull := &f.provider.target.Pull
	pull.MergeStateStatus = "DIRTY"
	f.press("merge", "dirty", "merge conflicts with", 409)
	pull.MergeStateStatus = "BEHIND"
	f.press("merge", "behind", "brought up to date", 409)
	pull.MergeStateStatus, pull.IsDraft = "DRAFT", new(true)
	f.press("merge", "draft", "is a draft", 409)
	pull.MergeStateStatus, pull.IsDraft = "BLOCKED", new(false)
	pull.AutoMerge = &reviewprovider.AutoMerge{Method: "squash", EnabledBy: "fixture"}
	f.press("merge", "armed", "Auto-merge is on", 409)
	pull.AutoMerge = nil
	f.e.WatchMergeGate(attemptProject, "another-branch")
	f.press("merge", "ungated", "GitHub is blocking this merge", 409)
	pull.MergeStateStatus = "UNKNOWN"
	f.press("merge", "unknown", "still working out", 409)
	f.row("merge_request", false)
}

func TestRowSaysRecheckingOnlyWhileTheGateDecidesAgain(t *testing.T) {
	f := newMergeWaitFixture(t)
	const label = `"state":"pending","reason":"gate_rechecking"`
	f.pass(MergeGateState{Holding: "required CI checks are still running"})
	f.row(label, false) // It never passed, so this is a first check.
	f.pass(MergeGateState{Approved: true})
	if err := f.e.MergeGateWithdrawn(t.Context(), attemptProject, []int64{4, 6}); err != nil {
		t.Fatal(err)
	}
	f.row(label, true)
	if !f.e.MergeGateBusy(attemptProject) {
		t.Fatal("a recheck did not ask for another pass")
	}
	f.pass(MergeGateState{Holding: "GitHub has no usable test merge of it into main yet"})
	f.row(label, true)
	f.pass(MergeGateState{Approved: true})
	f.row(label, false)
	if f.e.MergeGateBusy(attemptProject) {
		t.Fatal("a finished recheck still asks for passes")
	}
	// Another PR merged through FireController: the label doesn't wait for the
	// gate to notice, and a pass that began before the merge doesn't clear it.
	started := time.Now()
	f.e.mergeLanded(t.Context(), attemptProject, 2, f.pull.BaseRef)
	f.row(label, true)
	if err := f.e.MergeGateChecked(t.Context(), attemptProject, started, map[int64]MergeGateState{4: {Head: f.pull.HeadSHA, Base: f.pull.BaseRef, Approved: true}}); err != nil {
		t.Fatal(err)
	}
	f.row(label, true)
	f.pass(MergeGateState{Refused: `"Test" failed`})
	f.row(label, false)
}

// A merge record nobody can read must never cause a merge.
func TestUnreadableMergeRecordMergesNothing(t *testing.T) {
	f := newMergeWaitFixture(t)
	f.press("merge", "press", "waiting", 200)
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE metadata SET value='{' WHERE key LIKE 'reviews:merge_requests:%'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.provider.target.Pull.MergeStateStatus = "CLEAN"
	f.pass(MergeGateState{Approved: true})
	if len(f.provider.actions) != 0 {
		t.Fatal("merged from an unreadable record")
	}
}

// manyMergeFixture answers for several PRs; every merge blocks the others until
// the gate's next pass, as GitHub does when the base branch moves.
type manyMergeFixture struct {
	pullMergeFixture
	pulls  map[int64]*reviewprovider.Pull
	merged []int64
	// onRead runs after a PR was read, onSend while GitHub handles its merge.
	onRead, onSend func(number int64)
	// lost, once, merges a PR without GitHub's answer arriving and before its
	// other answers know that the branch moved.
	lost bool
	// refused is GitHub's answer to merging that PR, every time.
	refused map[int64]string
}

func (f *manyMergeFixture) ReadPullMergeTarget(_ context.Context, _ string, _, number int64) (reviewprovider.PullMergeTarget, error) {
	target := reviewprovider.PullMergeTarget{Pull: *f.pulls[number], Repository: f.target.Repository}
	if f.onRead != nil {
		f.onRead(number)
	}
	return target, nil
}

func (f *manyMergeFixture) ChangePullMerge(_ context.Context, target reviewprovider.PullMergeTarget, _, _ string) (reviewprovider.Pull, error) {
	pull := f.pulls[target.Pull.Number]
	if f.onSend != nil {
		f.onSend(pull.Number)
	}
	if message := f.refused[pull.Number]; message != "" {
		return reviewprovider.Pull{}, &reviewprovider.Error{Code: "github_merge_refused", Message: message}
	}
	pull.State, pull.Merged, pull.MergedAt = "closed", true, "2026-12-26T00:00:00Z"
	f.merged = append(f.merged, pull.Number)
	if f.lost {
		f.lost = false
		return reviewprovider.Pull{}, &reviewprovider.Error{Code: "provider_unavailable", OutcomeUnknown: true}
	}
	for number, other := range f.pulls {
		if number != pull.Number && !other.Merged {
			other.MergeStateStatus = "BLOCKED"
		}
	}
	return *pull, nil
}

// severalMerges has PRs 2, 4 and 6 on one gated branch, all passed and ready.
type severalMerges struct {
	*attemptFixture
	t        *testing.T
	provider *manyMergeFixture
	states   map[int64]MergeGateState
}

func newSeveralMerges(t *testing.T) *severalMerges {
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4, 6)
	topology := publishQueueTopology(t, f)
	provider := &manyMergeFixture{pulls: map[int64]*reviewprovider.Pull{}}
	provider.target.Repository = reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"}
	f.e.SetPullMergeProvider("test-capability", provider)
	f.e.WatchMergeGate(attemptProject, "main")
	states := map[int64]MergeGateState{}
	for _, number := range []int64{2, 4, 6} {
		pull := topology[number]
		pull.BaseRef, pull.Mergeability, pull.MergeStateStatus = "main", "mergeable", "CLEAN"
		provider.pulls[number] = &pull
		states[number] = MergeGateState{Head: pull.HeadSHA, Base: "main", Approved: true}
		for _, name := range []string{"cli", "hosted"} {
			if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.writer, false), "close-"+name, number, name, RoundControlRequest{ExpectedRevision: new(int64(1)), Action: "close"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return &severalMerges{f, t, provider, states}
}

func (f *severalMerges) press(number int64, want string) {
	f.t.Helper()
	res := f.request(http.MethodPost, "/api/v1/projects/"+attemptProject+"/reviews/pulls/"+string(rune('0'+number))+"/merge", f.writer, "press-"+want+strconv.FormatInt(number, 10), encoded(pullMergeRequest{Action: "merge", HeadSHA: f.provider.pulls[number].HeadSHA, BaseRef: "main"}))
	if res.Code != 200 || !strings.Contains(res.Body.String(), want) {
		f.t.Fatalf("#%d: HTTP %d %s", number, res.Code, res.Body.String())
	}
}

// pass runs a full gate pass on the branch as it is now.
func (f *severalMerges) pass(want ...int64) {
	f.t.Helper()
	for number, pull := range f.provider.pulls {
		if pull.Merged {
			delete(f.states, number)
		} else {
			pull.MergeStateStatus = "CLEAN"
		}
	}
	f.finish(time.Now(), want...)
}

func (f *severalMerges) finish(started time.Time, want ...int64) {
	f.t.Helper()
	if err := f.e.MergeGateChecked(f.t.Context(), attemptProject, started, f.states); err != nil {
		f.t.Fatal(err)
	}
	if !slices.Equal(f.provider.merged, want) {
		f.t.Fatalf("merged %v, want %v", f.provider.merged, want)
	}
}

func TestSeveralMergePressesGoThroughOneRecheckAtATime(t *testing.T) {
	f := newSeveralMerges(t)
	press, pass := f.press, f.pass
	press(2, `"merged"`)
	press(6, `"waiting"`)
	press(4, `"waiting"`)
	pass(2, 6) // In the order they were pressed, one per pass.
	if !f.e.MergeGateBusy(attemptProject) {
		t.Fatal("the last waiting merge no longer asks for a pass")
	}
	pass(2, 6, 4)
	if f.e.MergeGateBusy(attemptProject) {
		t.Fatal("nothing waits any more")
	}
}

// A pass that judged the branch before a direct merge must not merge a waiting
// PR after it, however late in the pass the other merge happens.
func TestWaitingMergeNeedsAFreshPassAfterADirectMerge(t *testing.T) {
	t.Run("landed while the waiting PR was read", func(t *testing.T) {
		f := newSeveralMerges(t)
		f.provider.pulls[4].MergeStateStatus = "BLOCKED"
		f.press(4, `"waiting"`)
		f.provider.onRead = func(number int64) {
			if number == 4 {
				f.provider.onRead = nil
				f.press(2, `"merged"`)
			}
		}
		f.pass(2)
		if !f.e.MergeGateBusy(attemptProject) {
			t.Fatal("the waiting merge no longer asks for a pass")
		}
		f.pass(2, 4)
	})
	t.Run("GitHub has not answered yet", func(t *testing.T) {
		f := newSeveralMerges(t)
		f.provider.pulls[4].MergeStateStatus = "BLOCKED"
		f.press(4, `"waiting"`)
		started := time.Now()
		f.provider.pulls[4].MergeStateStatus = "CLEAN"
		f.provider.onSend = func(number int64) {
			f.provider.onSend = nil
			f.finish(started)
		}
		f.press(2, `"merged"`)
		f.pass(2, 4)
	})
	t.Run("a refusal from before it is not final", func(t *testing.T) {
		for name, stale := range map[string]func(*severalMerges){
			"GitHub still blocks it": func(f *severalMerges) {
				f.e.approvedFor(attemptProject, f.request4().ID)
				f.e.mergeGates.projects[attemptProject].approvedSince[f.request4().ID] = time.Now().Add(-mergeWaitGitHubLag)
			},
			"the gate refused it": func(f *severalMerges) {
				state := f.states[4]
				state.Approved, state.Refused = false, "a check failed"
				f.states[4] = state
			},
		} {
			t.Run(name, func(t *testing.T) {
				f := newSeveralMerges(t)
				f.provider.pulls[4].MergeStateStatus = "BLOCKED"
				f.press(4, `"waiting"`)
				approved := f.states[4]
				stale(f)
				f.provider.onRead = func(number int64) {
					if number == 4 {
						f.provider.onRead = nil
						f.press(2, `"merged"`)
					}
				}
				f.finish(time.Now(), 2)
				if held := f.request4(); held.State != reviews.MergeWaiting {
					t.Fatal("dropped on an old answer:", held.Message)
				}
				f.states[4] = approved
				f.pass(2, 4)
			})
		}
	})
}

// GitHub can merge a waiting PR and its answer be lost. The next waiting PR
// still needs a fresh pass, and the first is found merged by then.
func TestWaitingMergeNeedsAFreshPassAfterALostAnswer(t *testing.T) {
	f := newSeveralMerges(t)
	for _, number := range []int64{2, 4} {
		f.provider.pulls[number].MergeStateStatus = "BLOCKED"
	}
	f.press(2, `"waiting"`)
	f.press(4, `"waiting"`)
	f.provider.lost = true
	f.pass(2)
	f.pass(2) // Finds #2 merged.
	f.pass(2, 4)
}

// A PR that GitHub keeps refusing must not hold up the ones behind it. When the
// refusal says the branch moved, they do need a fresh pass.
func TestRefusedWaitingMergeDoesNotHoldUpTheNext(t *testing.T) {
	for name, test := range map[string]struct {
		message string
		first   []int64
	}{
		"the check is missing": {`Required status check "` + reviewprovider.MergeGateContext + `" is expected.`, []int64{4}},
		"the branch moved":     {"Base branch was modified. Review and try the merge again.", nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSeveralMerges(t)
			for _, number := range []int64{2, 4} {
				f.provider.pulls[number].MergeStateStatus = "BLOCKED"
			}
			f.press(2, `"waiting"`)
			f.press(4, `"waiting"`)
			f.provider.refused = map[int64]string{2: test.message}
			f.pass(test.first...)
			f.provider.refused = nil
			if test.first == nil {
				f.pass(2)
				f.pass(2, 4)
			} else {
				f.pass(4, 2)
			}
		})
	}
}

func (f *severalMerges) request4() reviews.StoredMergeRequest {
	f.t.Helper()
	request, found, err := f.e.mergeRequest(f.t.Context(), attemptProject, 4)
	if err != nil || !found {
		f.t.Fatal("no request for #4", err)
	}
	return request
}
