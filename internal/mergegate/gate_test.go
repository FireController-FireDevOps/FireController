package mergegate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func gateSHA(c string) string { return strings.Repeat(c, 40) }

type gateFixture struct {
	project reviewexec.MergeGateProject
	repo    reviewprovider.Repository
	pulls   []reviewprovider.MergeGatePull

	badReview       int64
	badCI           int64
	changeCandidate func(*reviewprovider.CICandidate)
	changeCI        func(*reviewprovider.CIObservation)
	readReview      func() ([]string, error)
	ciReads         []int64
	statuses        map[string]Check
	previousBase    bool
	previousCIReads []bool
	// sameContent answers SameMergeContent for every live base except
	// otherContent; contentReads counts the asks.
	sameContent  bool
	otherContent string
	contentErr   error
	// candidateErr fails the read of a PR's test merge.
	candidateErr error
	contentReads int
	reviewRace   bool
	// ciPasses holds the coordinator's CI passes; ciErr fails the CI read.
	ciPasses     map[int64]string
	ciErr        error
	ciEndErr     error
	reruns       []string
	rerunRunning bool
	rerunMissing bool
}

func (f *gateFixture) SameMergeContent(_ context.Context, c reviewprovider.CICandidate) (bool, error) {
	f.contentReads++
	return f.sameContent && c.MergeBaseMismatch.LiveBaseSHA != f.otherContent, f.contentErr
}

func newGateFixture() *gateFixture {
	return &gateFixture{
		project: reviewexec.MergeGateProject{ProjectID: "project_a", RepositoryID: 1,
			Configuration:         reviewexec.Configuration{CapabilityID: "codex", Mode: "stacked", Queue: []int64{2, 1}},
			ConfigurationRevision: 1, PolicyRevision: 1},
		repo: reviewprovider.Repository{ID: 1, FullName: "o/r", DefaultBranch: "main"},
		pulls: []reviewprovider.MergeGatePull{
			{Number: 1, HeadRepositoryID: 1, HeadRef: "bottom", BaseRef: "main", HeadSHA: gateSHA("a"), BaseSHA: gateSHA("c"), MergeHint: gateSHA("d")},
			{Number: 2, HeadRepositoryID: 1, HeadRef: "top", BaseRef: "bottom", HeadSHA: gateSHA("b"), BaseSHA: gateSHA("a"), MergeHint: gateSHA("e")},
		},
		statuses: make(map[string]Check),
	}
}

func (f *gateFixture) MergeGateProject(context.Context, string) (reviewexec.MergeGateProject, error) {
	return f.project, nil
}

func (f *gateFixture) pull(number int64) reviewprovider.MergeGatePull {
	i := slices.IndexFunc(f.pulls, func(p reviewprovider.MergeGatePull) bool { return p.Number == number })
	if i < 0 {
		panic(fmt.Sprintf("the gate asked for PR #%d, which is not open", number))
	}
	return f.pulls[i]
}

func (f *gateFixture) MergeGateReviewReasons(_ context.Context, _ reviewexec.MergeGateProject, number int64) ([]string, error) {
	if f.pull(number).BaseRef != "main" {
		return nil, errors.New("the gate must judge a front PR")
	}
	if number == f.badReview {
		return []string{"review_rounds_pending"}, nil
	}
	if f.readReview != nil {
		return f.readReview()
	}
	return nil, nil
}

func (f *gateFixture) MergeGateCIPassed(_ context.Context, project string, number int64, head string) (bool, error) {
	return project == "project_a" && f.ciPasses[number] == head, nil
}

func (f *gateFixture) MergeGateCIFailed(_ context.Context, _ string, number int64, head string) error {
	if f.ciEndErr == nil && f.ciPasses[number] == head {
		delete(f.ciPasses, number)
	}
	return f.ciEndErr
}

func (f *gateFixture) Repository(context.Context, int64) (reviewprovider.Repository, error) {
	return f.repo, nil
}

func (f *gateFixture) OpenMergeGatePulls(context.Context, reviewprovider.Repository) ([]reviewprovider.MergeGatePull, error) {
	return slices.Clone(f.pulls), nil
}

func (f *gateFixture) PullCICandidate(_ context.Context, _ string, _, number int64, head string) (reviewprovider.CICandidate, error) {
	p := f.pull(number)
	candidate := reviewprovider.CICandidate{
		State: "complete", MergeState: "verified", RepositoryID: f.repo.ID, Repository: f.repo.FullName,
		PullNumber: number, HeadSHA: head, BaseSHA: p.BaseSHA, BaseRef: p.BaseRef,
		MergeSHA: p.MergeHint, MergeBaseParentSHA: p.BaseSHA,
	}
	if f.changeCandidate != nil {
		f.changeCandidate(&candidate)
	}
	return candidate, f.candidateErr
}

func (f *gateFixture) ObserveMergeGateCI(ctx context.Context, target reviewprovider.CITarget, branch string, checks []reviewprovider.RequiredCheck, marker string, previousBase bool) (reviewprovider.CIObservation, error) {
	f.ciReads = append(f.ciReads, target.PullNumber)
	f.previousCIReads = append(f.previousCIReads, previousBase)
	if branch != "main" || len(checks) != 1 || checks[0].Context != "Test" || marker != CheckName {
		return reviewprovider.CIObservation{}, errors.New("incorrect native check authority")
	}
	candidate, _ := f.PullCICandidate(ctx, "", 0, target.PullNumber, target.HeadSHA)
	if previousBase {
		candidate = reviewprovider.PreviousBaseMerge(candidate)
	}
	state := "satisfied"
	if f.badCI == target.PullNumber {
		state = "failed"
	}
	proof := reviewprovider.CIObservation{State: state, Target: target, Candidate: &candidate}
	if f.changeCI != nil {
		f.changeCI(&proof)
	}
	if f.ciErr != nil {
		proof.State = "unproven"
	}
	return proof, f.ciErr
}

func (f *gateFixture) RerunPullCI(_ context.Context, _, workflow string, number int64, head, base string) (bool, error) {
	if f.rerunMissing {
		return false, reviewprovider.ErrNoFullCIRun
	}
	if f.rerunRunning {
		return false, nil
	}
	f.reruns = append(f.reruns, fmt.Sprintf("%s #%d %s %s", workflow, number, head[:1], base[:1]))
	return true, nil
}

func (f *gateFixture) Publish(_ context.Context, _ string, check Check) error {
	if check.OnlyExisting && f.statuses[check.SHA].ExternalID == "" {
		return nil
	}
	f.statuses[check.SHA] = check
	return nil
}

func (f *gateFixture) reconcile(t *testing.T, r *Reconciler) {
	t.Helper()
	config := Project{ID: "project_a", Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: "main",
		NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}, AcceptPreviousBase: f.previousBase}
	if f.reviewRace {
		config.ReviewRace = ReviewRace{Workflow: "ci.yml", Check: "Test"}
	}
	if err := r.Reconcile(t.Context(), f, func(string) Source { return f }, f, config); err != nil {
		t.Fatal(err)
	}
}

// checkApproval runs one pass and expects PR 1 approved on this test merge and
// on its head, or held pending with text that contains held.
func (f *gateFixture) checkApproval(t *testing.T, merge, held string) {
	t.Helper()
	gate := &Reconciler{}
	f.reconcile(t, gate)
	if len(f.ciReads) != 1 {
		t.Fatalf("CI reads = %v, want one", f.ciReads)
	}
	for _, sha := range []string{merge, gateSHA("a")} {
		if got := f.statuses[sha].Conclusion == "success"; got != (held == "") {
			t.Fatalf("%s approved = %t, want held %q: %+v", sha, got, held, f.statuses)
		}
	}
	if p := githubStatusPayload(f.repo.FullName, f.statuses[merge]); held != "" &&
		(p.State != "pending" || !strings.Contains(p.Description, held) || len(gate.ledger) != 0) {
		t.Fatalf("want a hold saying %q: %+v, ledger %v", held, p, gate.ledger)
	}
}

func TestMergeGateJudgesOnlyTheFrontPROnItsOwn(t *testing.T) {
	f := newGateFixture()
	f.badCI, f.badReview = 2, 2 // The PR behind the front cannot hold it.
	path := filepath.Join(t.TempDir(), "gate.json")
	gate, err := NewReconciler(path, f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, gate)
	if !slices.Equal(f.ciReads, []int64{1}) {
		t.Fatalf("CI reads = %v, want just the front PR", f.ciReads)
	}
	// GitHub's ruleset reads the gate on the head at merge time, so an approved
	// front carries success on both its test merge and its head.
	if f.statuses[gateSHA("a")].Conclusion != "success" || f.statuses[gateSHA("d")].Conclusion != "success" {
		t.Fatalf("expected the front test merge and head to pass: %+v", f.statuses)
	}
	for _, sha := range []string{gateSHA("b"), gateSHA("e")} {
		if _, ok := f.statuses[sha]; ok {
			t.Fatalf("a PR not targeting the default branch got a status: %+v", f.statuses[sha])
		}
	}
	config := Project{ID: "project_a", Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: "main",
		NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	// A force-push behind the front leaves the front approval in place.
	pushed := *f
	pushed.pulls = slices.Clone(f.pulls)
	pushed.pulls[1].HeadSHA, pushed.pulls[1].MergeHint = gateSHA("f"), gateSHA("9")
	pushed.statuses = f.statuses
	if refresh, err := gate.Sweep(t.Context(), &pushed, func(string) Source { return &pushed }, &pushed, config); err != nil || refresh {
		t.Fatal(refresh, err)
	}
	if f.statuses[gateSHA("d")].Conclusion != "success" || len(gate.ledger) != 2 {
		t.Fatalf("a change behind the front revoked it: %+v", f.statuses)
	}
	// A force-push of the front itself revokes its approval at the sweep.
	pushed.pulls[0].HeadSHA, pushed.pulls[0].MergeHint = gateSHA("7"), gateSHA("8")
	pushed.pulls[1].BaseSHA = gateSHA("7")
	if refresh, err := gate.Sweep(t.Context(), &pushed, func(string) Source { return &pushed }, &pushed, config); err != nil || refresh {
		t.Fatal(refresh, err)
	}
	if f.statuses[gateSHA("d")].Conclusion != "" || len(gate.ledger) != 0 {
		t.Fatalf("front force-push left a stale approval: %+v", f.statuses)
	}
	pushed.reconcile(t, gate)
	if f.statuses[gateSHA("8")].Conclusion != "success" || f.statuses[gateSHA("d")].Conclusion != "" {
		t.Fatalf("front review completion did not carry over to the newly verified test merge: %+v", f.statuses)
	}
	f.reconcile(t, gate)
	if f.statuses[gateSHA("d")].Conclusion != "success" {
		t.Fatal("unchanged front was not re-approved")
	}
	gate, err = NewReconciler(path, f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.badCI = 1
	f.reconcile(t, gate)
	if f.statuses[gateSHA("d")].Conclusion != "failure" || len(gate.ledger) != 0 {
		t.Fatalf("front CI failure left a former success: %+v", f.statuses[gateSHA("d")])
	}
}

func TestMergeGateHoldsIncompleteReviewAndUnqueued(t *testing.T) {
	for _, kind := range []string{"review", "unqueued"} {
		t.Run(kind, func(t *testing.T) {
			f := newGateFixture()
			switch kind {
			case "review":
				f.badReview = 1
			case "unqueued":
				f.project.Configuration.Queue = []int64{2}
			}
			f.reconcile(t, &Reconciler{})
			if f.statuses[gateSHA("d")].Conclusion == "success" {
				t.Fatalf("held proof led to a success: %+v", f.statuses)
			}
		})
	}
}

func TestMergeGatePublishesAcrossBaseAdvance(t *testing.T) {
	f := newGateFixture()
	gate := &Reconciler{}
	f.reconcile(t, gate)
	original := f.pulls[0].MergeHint
	if f.statuses[original].Conclusion != "success" {
		t.Fatal("expected an initial approval")
	}

	f.pulls[0].MergeHint = gateSHA("f")
	staleMerge, liveBase := gateSHA("6"), gateSHA("7")
	f.changeCandidate = func(candidate *reviewprovider.CICandidate) {
		candidate.State, candidate.MergeState, candidate.Reason = "unproven", "unproven", "ci_merge_base_mismatch"
		candidate.MergeSHA, candidate.MergeBaseParentSHA = "", ""
		candidate.MergeBaseMismatch = &reviewprovider.CIMergeBaseMismatch{
			PRBaseSHA: candidate.BaseSHA, LiveBaseSHA: liveBase,
			MergeSHA: staleMerge, MergeBaseParentSHA: candidate.BaseSHA,
		}
	}
	f.reconcile(t, gate)
	pending := githubStatusPayload(f.repo.FullName, f.statuses[staleMerge])
	if pending.State != "pending" || !strings.Contains(pending.Description, "an older main") ||
		len(gate.ledger) != 0 || f.statuses[original].Conclusion != "" || len(f.ciReads) != 1 {
		t.Fatalf("expected previous-base pending and no CI credit: %+v, statuses %+v, CI reads %v", pending, f.statuses, f.ciReads)
	}
	if _, ok := f.statuses[f.pulls[0].MergeHint]; ok {
		t.Fatal("a bare inventory hint got a new status")
	}

	currentMerge := gateSHA("8")
	f.changeCandidate = func(candidate *reviewprovider.CICandidate) {
		candidate.MergeSHA, candidate.MergeBaseParentSHA = currentMerge, liveBase
	}
	f.changeCI = func(observation *reviewprovider.CIObservation) {
		if observation.Target.BaseSHA != liveBase {
			t.Fatalf("native CI target used cached base %s", observation.Target.BaseSHA)
		}
	}
	f.reconcile(t, gate)
	if f.statuses[currentMerge].Conclusion != "success" || len(f.ciReads) != 2 {
		t.Fatalf("current test merge with cached PR base did not pass: %+v, CI reads %v", f.statuses, f.ciReads)
	}
}

func TestMergeGateAcceptsPreviousBaseOnlyWhenConfigured(t *testing.T) {
	staleMerge, staleBase, liveBase := gateSHA("6"), gateSHA("c"), gateSHA("7")
	previous := func(candidate *reviewprovider.CICandidate) {
		candidate.State, candidate.MergeState, candidate.Reason = "unproven", "unproven", "ci_merge_base_mismatch"
		candidate.MergeSHA, candidate.MergeBaseParentSHA = "", ""
		candidate.MergeBaseMismatch = &reviewprovider.CIMergeBaseMismatch{
			PRBaseSHA: candidate.BaseSHA, LiveBaseSHA: liveBase, MergeSHA: staleMerge, MergeBaseParentSHA: staleBase,
		}
	}
	f := newGateFixture()
	f.pulls[0].MergeHint = staleMerge
	f.previousBase, f.changeCandidate = true, previous
	f.changeCI = func(observation *reviewprovider.CIObservation) {
		if observation.Target.BaseSHA != staleBase {
			t.Fatalf("native CI target base = %s, want the test merge's own base", observation.Target.BaseSHA)
		}
	}
	gate := &Reconciler{}
	f.reconcile(t, gate)
	if f.statuses[staleMerge].Conclusion != "success" || f.statuses[gateSHA("a")].Conclusion != "success" ||
		!slices.Equal(f.previousCIReads, []bool{true}) {
		t.Fatalf("unchanged PR on a previous-base test merge did not pass: %+v, reads %v", f.statuses, f.previousCIReads)
	}

	// Reviews and CI still hold it exactly as on a current base.
	for name, change := range map[string]func(*gateFixture){
		"review": func(f *gateFixture) { f.badReview = 1 },
		"ci":     func(f *gateFixture) { f.badCI = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			held := newGateFixture()
			held.pulls[0].MergeHint = staleMerge
			held.previousBase, held.changeCandidate = true, previous
			change(held)
			held.reconcile(t, &Reconciler{})
			if c := held.statuses[staleMerge].Conclusion; c == "success" || held.statuses[staleMerge].ExternalID == "" {
				t.Fatalf("held PR published %q on its previous-base test merge", c)
			}
			if _, ok := held.statuses[gateSHA("a")]; ok {
				t.Fatal("held PR got a head status")
			}
		})
	}

	// Without the switch, the same PR keeps the strict hold and gets no CI read.
	strict := newGateFixture()
	strict.pulls[0].MergeHint = staleMerge
	strict.changeCandidate = previous
	strict.reconcile(t, &Reconciler{})
	if p := githubStatusPayload(strict.repo.FullName, strict.statuses[staleMerge]); p.State != "pending" ||
		!strings.Contains(p.Description, "an older main") || len(strict.ciReads) != 0 {
		t.Fatalf("default gate accepted a previous base: %+v, CI reads %v", p, strict.ciReads)
	}
}

// Without the switch, an older test merge counts only when its content is
// provably what a merge on the live base would give (23 Dec 2026: #228 kept a
// test merge on its old stack parent after it was retargeted onto main).
func TestMergeGateAcceptsProvablyIdenticalPreviousBase(t *testing.T) {
	staleMerge, staleBase, liveBase := gateSHA("6"), gateSHA("c"), gateSHA("7")
	previous := func(candidate *reviewprovider.CICandidate) {
		candidate.State, candidate.MergeState, candidate.Reason = "unproven", "unproven", "ci_merge_base_mismatch"
		candidate.MergeSHA, candidate.MergeBaseParentSHA = "", ""
		candidate.MergeBaseMismatch = &reviewprovider.CIMergeBaseMismatch{
			PRBaseSHA: candidate.BaseSHA, LiveBaseSHA: liveBase, MergeSHA: staleMerge, MergeBaseParentSHA: staleBase,
		}
	}
	same := newGateFixture()
	same.pulls[0].MergeHint = staleMerge
	same.changeCandidate, same.sameContent = previous, true
	same.reconcile(t, &Reconciler{})
	if same.statuses[staleMerge].Conclusion != "success" || !slices.Equal(same.previousCIReads, []bool{true}) || same.contentReads == 0 {
		t.Fatalf("a provably identical older test merge did not pass: %+v, reads %v", same.statuses, same.previousCIReads)
	}
	for name, tc := range map[string]struct {
		change func(*gateFixture)
		text   string
	}{
		"different content": {func(*gateFixture) {}, "an older main"},
		"unreadable proof":  {func(f *gateFixture) { f.sameContent, f.contentErr = true, errors.New("compare failed") }, "it will try again"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGateFixture()
			f.pulls[0].MergeHint = staleMerge
			f.changeCandidate = previous
			tc.change(f)
			f.reconcile(t, &Reconciler{})
			if p := githubStatusPayload(f.repo.FullName, f.statuses[staleMerge]); p.State != "pending" ||
				!strings.Contains(p.Description, tc.text) || len(f.ciReads) != 0 {
				t.Fatalf("an unproven older test merge was accepted: %+v, CI reads %v", p, f.ciReads)
			}
		})
	}
}

// The content proof holds for one live base only. When the branch moves after
// it, the gate proves the merge again just before publishing, or holds the PR,
// also when CI could not be read and the coordinator passed it.
func TestMergeGateProvesIdenticalContentAgainWhenTheBaseMoves(t *testing.T) {
	staleMerge, staleBase, sameBase, otherBase := gateSHA("6"), gateSHA("c"), gateSHA("7"), gateSHA("8")
	older, again := "an older main", "it will try again"
	unmoved := func(*gateFixture, *reviewprovider.CICandidate) {}
	for name, tc := range map[string]struct {
		move   func(*gateFixture, *reviewprovider.CICandidate)
		unread bool
		held   string
	}{
		"unmoved":            {unmoved, false, ""},
		"to the same tree":   {func(_ *gateFixture, c *reviewprovider.CICandidate) { c.MergeBaseMismatch.LiveBaseSHA = gateSHA("9") }, false, ""},
		"to other content":   {func(_ *gateFixture, c *reviewprovider.CICandidate) { c.MergeBaseMismatch.LiveBaseSHA = otherBase }, false, older},
		"another test merge": {func(_ *gateFixture, c *reviewprovider.CICandidate) { c.MergeBaseMismatch.MergeSHA = gateSHA("5") }, false, ciMoved},
		"another old base": {func(_ *gateFixture, c *reviewprovider.CICandidate) {
			c.MergeBaseMismatch.MergeBaseParentSHA = gateSHA("5")
		}, false, ciMoved},
		"unread PR":       {func(f *gateFixture, _ *reviewprovider.CICandidate) { f.candidateErr = errors.New("no reply") }, false, again},
		"unread proof":    {func(f *gateFixture, _ *reviewprovider.CICandidate) { f.contentErr = errors.New("no reply") }, false, again},
		"passed, unmoved": {unmoved, true, ""},
		"passed, moved":   {func(_ *gateFixture, c *reviewprovider.CICandidate) { c.MergeBaseMismatch.LiveBaseSHA = otherBase }, true, older},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGateFixture()
			f.pulls[0].MergeHint = staleMerge
			f.sameContent, f.otherContent = true, otherBase
			moved := false
			f.changeCandidate = func(c *reviewprovider.CICandidate) {
				c.State, c.MergeState, c.Reason = "unproven", "unproven", "ci_merge_base_mismatch"
				c.MergeSHA, c.MergeBaseParentSHA = "", ""
				c.MergeBaseMismatch = &reviewprovider.CIMergeBaseMismatch{
					PRBaseSHA: c.BaseSHA, LiveBaseSHA: sameBase, MergeSHA: staleMerge, MergeBaseParentSHA: staleBase,
				}
				if moved {
					tc.move(f, c)
				}
			}
			// The CI read is the last thing evaluate does.
			f.changeCI = func(*reviewprovider.CIObservation) { moved = true }
			if tc.unread {
				f.ciErr, f.ciPasses = errors.New("unreadable"), map[int64]string{1: gateSHA("a")}
			}
			f.checkApproval(t, staleMerge, tc.held)
		})
	}

	// A project that accepts an earlier base needs no proof, so none is asked.
	f := newGateFixture()
	f.pulls[0].MergeHint, f.previousBase = staleMerge, true
	f.changeCandidate = func(c *reviewprovider.CICandidate) {
		c.State, c.MergeState, c.Reason = "unproven", "unproven", "ci_merge_base_mismatch"
		c.MergeSHA, c.MergeBaseParentSHA = "", ""
		c.MergeBaseMismatch = &reviewprovider.CIMergeBaseMismatch{LiveBaseSHA: otherBase, MergeSHA: staleMerge, MergeBaseParentSHA: staleBase}
	}
	f.reconcile(t, &Reconciler{})
	if f.statuses[staleMerge].Conclusion != "success" || f.contentReads != 0 {
		t.Fatalf("accepting an earlier base asked for a proof: %+v, asks %d", f.statuses, f.contentReads)
	}
}

// The coordinator's pass stands in for CI that could not be read, and that read
// is also what confirms an up to date test merge a second time. So the gate
// reads the merge again itself before it publishes such a pass.
func TestMergeGateReadsAPassedMergeAgainBeforePublishing(t *testing.T) {
	merge, base, newBase := gateSHA("d"), gateSHA("c"), gateSHA("7")
	behind := func(_ *gateFixture, c *reviewprovider.CICandidate) {
		c.State, c.MergeState, c.Reason = "unproven", "unproven", "ci_merge_base_mismatch"
		c.MergeSHA, c.MergeBaseParentSHA = "", ""
		c.MergeBaseMismatch = &reviewprovider.CIMergeBaseMismatch{LiveBaseSHA: newBase, MergeSHA: merge, MergeBaseParentSHA: base}
	}
	for name, tc := range map[string]struct {
		move     func(*gateFixture, *reviewprovider.CICandidate)
		same     bool
		previous bool
		held     string
	}{
		"unmoved":                          {func(*gateFixture, *reviewprovider.CICandidate) {}, false, false, ""},
		"base moved":                       {behind, false, false, "an older main"},
		"base moved with the same content": {behind, true, false, ""},
		"earlier base accepted":            {behind, false, true, ""},
		"new test merge": {func(_ *gateFixture, c *reviewprovider.CICandidate) {
			c.MergeSHA, c.MergeBaseParentSHA = gateSHA("8"), newBase
		}, false, false, ciMoved},
		"unread": {func(f *gateFixture, _ *reviewprovider.CICandidate) { f.candidateErr = errors.New("no reply") }, false, false, "it will try again"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGateFixture()
			f.sameContent, f.previousBase = tc.same, tc.previous
			f.ciErr, f.ciPasses = errors.New("unreadable"), map[int64]string{1: gateSHA("a")}
			moved := false
			f.changeCandidate = func(c *reviewprovider.CICandidate) {
				if moved {
					tc.move(f, c)
				}
			}
			f.changeCI = func(*reviewprovider.CIObservation) { moved = true }
			f.checkApproval(t, merge, tc.held)
		})
	}
}

func TestMergeGatePublishesOneStatusForSharedTestMerge(t *testing.T) {
	f := newGateFixture()
	f.pulls[1].BaseRef = f.repo.DefaultBranch
	f.pulls[1].HeadSHA, f.pulls[1].BaseSHA = f.pulls[0].HeadSHA, f.pulls[0].BaseSHA
	sha := f.pulls[0].MergeHint
	f.pulls[1].MergeHint = sha
	path := filepath.Join(t.TempDir(), "gate.json")
	gate, err := NewReconciler(path, f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, gate)
	approved := f.statuses[sha]
	if approved.Conclusion != "success" || !slices.Equal(f.ciReads, []int64{1, 2}) || len(gate.ledger) != 2 {
		t.Fatalf("shared test merge did not pass after both PRs passed: %+v, CI reads %v", approved, f.ciReads)
	}

	gate, err = NewReconciler(path, f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.badReview = 2
	f.reconcile(t, gate)
	if status := f.statuses[sha]; status.ExternalID != approved.ExternalID || status.Conclusion != "" ||
		!strings.Contains(status.Summary, "PR #2") || len(gate.ledger) != 0 {
		t.Fatalf("a passing PR overwrote the shared review hold: %+v", status)
	}
	f.badReview, f.badCI = 1, 2
	f.reconcile(t, gate)
	if status := f.statuses[sha]; status.ExternalID != approved.ExternalID || status.Conclusion != "failure" ||
		!strings.Contains(status.Summary, "PR #2 — a required CI check failed") {
		t.Fatalf("pending review masked the shared native CI failure: %+v", status)
	}
	f.badReview, f.badCI = 0, 0
	f.reconcile(t, gate)
	if f.statuses[sha] != approved {
		t.Fatalf("passing PRs did not restore the shared approval: %+v", f.statuses[sha])
	}
}

// The test merge the gate read can differ from the one the open-PR list names.
func TestMergeGateHoldsAHeadThatIsAnotherPRsTestMerge(t *testing.T) {
	f := newGateFixture()
	head := f.pulls[0].HeadSHA
	other := f.pulls[0]
	other.Number, other.HeadRef, other.HeadSHA, other.MergeHint = 3, "copy", gateSHA("7"), gateSHA("8")
	f.pulls = append(f.pulls, other)
	f.project.Configuration.Queue, f.badReview = []int64{1, 3}, 3
	f.changeCandidate = func(c *reviewprovider.CICandidate) {
		if c.PullNumber == 3 {
			c.MergeSHA = head
		}
	}
	gate := &Reconciler{}
	f.reconcile(t, gate)
	if state := gate.States()[1]; state.Approved || !strings.Contains(state.Holding, "#3 has the same commit") || f.statuses[head].Conclusion == "success" {
		t.Fatalf("reported an approval its held head can't use: %+v %+v", state, f.statuses)
	}
}

// GitHub reads a PR's head when its test merge has no status, so an approval
// must not reach another open PR that has not qualified itself.
func TestMergeGateHoldsAnApprovalAnotherPRCouldUse(t *testing.T) {
	config := Project{ID: "project_a", Repository: "o/r", RepositoryID: 1, Branch: "main",
		NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	for _, test := range []struct {
		name, held string
		share      func(*gateFixture, *reviewprovider.MergeGatePull)
	}{
		{"unqueued head", "#3 has the same commit but isn't queued for review", func(f *gateFixture, p *reviewprovider.MergeGatePull) { p.HeadSHA = f.pulls[0].HeadSHA }},
		{"unqueued test merge", "#3 has the same commit but isn't queued for review", func(f *gateFixture, p *reviewprovider.MergeGatePull) { p.MergeHint = f.pulls[0].MergeHint }},
		{"unqueued head on the test merge", "#3 has the same commit but isn't queued for review", func(f *gateFixture, p *reviewprovider.MergeGatePull) { p.HeadSHA = f.pulls[0].MergeHint }},
		{"queued and held", "#3 has the same commit and hasn't passed yet", func(f *gateFixture, p *reviewprovider.MergeGatePull) {
			p.HeadSHA = f.pulls[0].HeadSHA
			f.project.Configuration.Queue = []int64{1, 3}
			f.badReview = 3
		}},
		{"queued and held with its head on the test merge", "#3 has the same commit and hasn't passed yet", func(f *gateFixture, p *reviewprovider.MergeGatePull) {
			p.HeadSHA, p.MergeHint = f.pulls[0].MergeHint, ""
			f.project.Configuration.Queue = []int64{1, 3}
			f.badReview = 3
		}},
		{"queued and passing with its head on the test merge", "", func(f *gateFixture, p *reviewprovider.MergeGatePull) {
			p.HeadSHA = f.pulls[0].MergeHint
			f.project.Configuration.Queue = []int64{1, 3}
		}},
		{"queued and held by a third PR", "#3 has the same commit and hasn't passed yet", func(f *gateFixture, p *reviewprovider.MergeGatePull) {
			p.HeadSHA = f.pulls[0].HeadSHA
			f.project.Configuration.Queue = []int64{1, 3}
			third := *p
			third.Number, third.HeadRef, third.HeadSHA, third.MergeHint = 4, "third", p.MergeHint, ""
			f.pulls = append(f.pulls, third)
		}},
		{"queued and passing", "", func(f *gateFixture, p *reviewprovider.MergeGatePull) {
			p.HeadSHA = f.pulls[0].HeadSHA
			f.project.Configuration.Queue = []int64{1, 3}
		}},
		{"another base", "", func(f *gateFixture, p *reviewprovider.MergeGatePull) {
			p.HeadSHA, p.BaseRef = f.pulls[0].HeadSHA, "other"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newGateFixture()
			head, merge := f.pulls[0].HeadSHA, f.pulls[0].MergeHint
			gate := &Reconciler{}
			f.reconcile(t, gate)
			if f.statuses[head].Conclusion != "success" {
				t.Fatal("the front was not approved on its own")
			}
			other := f.pulls[0]
			other.Number, other.HeadRef, other.HeadSHA, other.MergeHint = 3, "copy", gateSHA("7"), gateSHA("8")
			test.share(f, &other)
			f.pulls = append(f.pulls, other)
			if _, err := gate.Sweep(t.Context(), f, func(string) Source { return f }, f, config); err != nil {
				t.Fatal(err)
			}
			if test.name != "another base" && f.statuses[head].Conclusion == "success" && f.statuses[merge].Conclusion == "success" {
				t.Fatalf("the sweep kept an approval the new PR could use: %+v", f.statuses)
			}
			f.reconcile(t, gate)
			approved := f.statuses[head].Conclusion == "success" && f.statuses[merge].Conclusion == "success"
			if approved != (test.held == "") || !strings.Contains(f.statuses[merge].Summary, test.held) {
				t.Fatalf("approved %t, want held %q: %+v", approved, test.held, f.statuses)
			}
			if refresh, err := gate.Sweep(t.Context(), f, func(string) Source { return f }, f, config); refresh || err != nil || approved != (f.statuses[merge].Conclusion == "success") {
				t.Fatalf("the next sweep undid an unchanged decision: %t %v", refresh, err)
			}
			if test.held != "" && (f.statuses[head].Conclusion == "success" || f.statuses[merge].Conclusion == "success") {
				t.Fatalf("one commit kept its approval: %+v", f.statuses)
			}
		})
	}
}

// A branch can start at another PR's test merge. That commit has one status,
// which must neither fail the pass nor lose the test merge's own hold.
func TestMergeGateKeepsOneClaimWhenAHeadIsAnotherTestMerge(t *testing.T) {
	f := newGateFixture()
	f.pulls[1].BaseRef, f.pulls[1].BaseSHA = f.repo.DefaultBranch, f.pulls[0].BaseSHA
	shared := f.pulls[0].MergeHint
	f.pulls[1].HeadSHA = shared
	gate := &Reconciler{}
	f.reconcile(t, gate)
	claim := comparisonCheck(f.repo.ID, shared).ExternalID
	if got := f.statuses[shared]; got.Conclusion != "success" || got.ExternalID != claim || f.statuses[f.pulls[1].MergeHint].Conclusion != "success" {
		t.Fatalf("passing PRs were not both approved under one claim: %+v", f.statuses)
	}
	f.badReview = 1
	f.reconcile(t, gate)
	if got := f.statuses[shared]; got.Conclusion != "" || got.ExternalID != claim || !strings.Contains(got.Summary, "PR #1") {
		t.Fatalf("PR 2's head approval replaced PR 1's hold: %+v", got)
	}
}

func TestMergeGatePublishesSpecificReviewHold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reasons []string
		recheck bool
		readErr error
		want    string
		failed  bool
	}{
		{name: "rounds and evidence", reasons: []string{"review_rounds_pending", "review_evidence_pending"}, want: "Held: PR #1 — required reviews are still due, a finished review still needs its result or findings dealt with."},
		{name: "running review", reasons: []string{"review_operation_pending"}, want: "Held: PR #1 — a review is running or queued."},
		{name: "waiting for evidence during recheck", reasons: []string{"review_evidence_pending"}, recheck: true, want: "Held: PR #1 — a finished review still needs its result or findings dealt with."},
		{name: "routed findings", reasons: []string{"routed_findings_pending"}, want: "Held: PR #1 — findings sent here from other PRs still need dealing with.", failed: true},
		{name: "source obligations", reasons: []string{"source_obligations_pending"}, want: "Held: PR #1 — review work carried over to this PR is unfinished.", failed: true},
		{name: "configuration changed during recheck", reasons: []string{"review_configuration_changed"}, recheck: true, want: "Held: PR #1 — review settings changed during the check; it will check again.", failed: true},
		{name: "policy", reasons: []string{"review_policy_unconfigured"}, want: "Held: PR #1 — this project's review settings are missing or incomplete.", failed: true},
		{name: "read error", readErr: errors.New("private read diagnostic"), want: "Held: PR #1 — FireController could not read its own review records; it will try again."},
		{name: "recheck error", recheck: true, readErr: errors.New("private read diagnostic"), want: "Held: PR #1 — FireController could not read its own review records; it will try again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGateFixture()
			reads := 0
			f.readReview = func() ([]string, error) {
				reads++
				if tc.recheck && reads == 1 {
					return nil, nil
				}
				return tc.reasons, tc.readErr
			}
			f.reconcile(t, &Reconciler{})
			published := githubStatusPayload(f.repo.FullName, f.statuses[f.pulls[0].MergeHint])
			wantState := "pending"
			if tc.failed {
				wantState = "failure"
			}
			if published.State != wantState || published.Description != tc.want {
				t.Fatalf("published %+v, want %s with %q", published, wantState, tc.want)
			}
			if _, ok := f.statuses[f.pulls[1].MergeHint]; ok {
				t.Fatal("the PR behind the front received a status")
			}
		})
	}
}

type recordingPublisher struct {
	*gateFixture
	published   []Check
	failPending bool
}

func (p *recordingPublisher) Publish(ctx context.Context, repo string, check Check) error {
	p.published = append(p.published, check)
	if p.failPending && check.SHA == p.pulls[0].MergeHint && check.Conclusion == "" {
		return errors.New("pending publication not confirmed")
	}
	return p.gateFixture.Publish(ctx, repo, check)
}

func TestMergeGateConfirmsPendingBeforeFirstSuccess(t *testing.T) {
	f := newGateFixture()
	gate := &Reconciler{}
	publisher := &recordingPublisher{gateFixture: f, failPending: true}
	config := Project{ID: f.project.ProjectID, Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: f.repo.DefaultBranch,
		NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	reconcile := func() error {
		return gate.Reconcile(t.Context(), f, func(string) Source { return f }, publisher, config)
	}
	if err := reconcile(); err == nil || len(gate.ledger) != 0 {
		t.Fatalf("unconfirmed pending write was treated as approval: %v", err)
	}
	publisher.failPending = false
	if err := reconcile(); err != nil {
		t.Fatal(err)
	}
	var states []string
	for _, check := range publisher.published {
		if check.SHA == f.pulls[0].MergeHint {
			states = append(states, githubStatusPayload(f.repo.FullName, check).State)
		}
	}
	if want := []string{"pending", "pending", "success"}; !slices.Equal(states, want) {
		t.Fatalf("check writes %v, want %v", states, want)
	}
}

func TestMergeGateNativeCIHoldStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		proof   func(*reviewprovider.CIObservation)
		state   string
		message string
	}{
		{name: "running check", proof: func(proof *reviewprovider.CIObservation) { proof.State = "pending" }, state: "pending", message: "PR #1 — required CI checks are still running"},
		{name: "missing check in running workflow", proof: func(proof *reviewprovider.CIObservation) {
			proof.State, proof.Reason = "unproven", "ci_required_checks_unproven"
			proof.Assessment.Checks = []reviewprovider.RequiredCIAssessmentCheck{{State: "unproven", Reason: "ci_required_check_missing"}}
			proof.Actions = &reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{{Event: "pull_request", Status: "in_progress"}}}
		}, state: "pending", message: "PR #1 — required CI checks are still running"},
		{name: "unverified result", proof: func(proof *reviewprovider.CIObservation) { proof.State = "unproven" }, state: "pending", message: "PR #1 — FireController could not read the CI results from GitHub"},
		{name: "terminal failure alongside unproven check", proof: func(proof *reviewprovider.CIObservation) {
			proof.State = "unproven"
			proof.Assessment.Checks = []reviewprovider.RequiredCIAssessmentCheck{{State: "unproven"}, {State: "failed"}}
		}, state: "failure", message: "PR #1 — a required CI check failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGateFixture()
			gate := &Reconciler{}
			f.reconcile(t, gate)
			f.changeCI = tc.proof
			f.reconcile(t, gate)
			status := githubStatusPayload(f.repo.FullName, f.statuses[f.pulls[0].MergeHint])
			if status.State != tc.state || !strings.Contains(status.Description, tc.message) || len(gate.ledger) != 0 {
				t.Fatalf("published %+v, want %s conveying %q", status, tc.state, tc.message)
			}
		})
	}
}

// A restart keeps an approval whose basis is unchanged until the first full
// pass, which re-proves it without a red blip, and still revokes it when it
// can no longer be proven.
func TestMergeGateRestartKeepsUnchangedApproval(t *testing.T) {
	f := newGateFixture()
	path := filepath.Join(t.TempDir(), "gate.json")
	gate, err := NewReconciler(path, f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, gate)
	if f.statuses[gateSHA("d")].Conclusion != "success" {
		t.Fatal("front was not approved")
	}
	config := Project{ID: "project_a", Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: "main",
		NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	restart := func() *recordingPublisher {
		t.Helper()
		gate, err = NewReconciler(path, f.repo.ID)
		if err != nil || !gate.recovered {
			t.Fatal("journal not recovered", err)
		}
		rec := &recordingPublisher{gateFixture: f}
		if err := gate.Reconcile(t.Context(), f, func(string) Source { return f }, rec, config); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	rec := restart()
	for _, check := range rec.published {
		if check.SHA == gateSHA("d") && check.Conclusion != "success" {
			t.Fatalf("restart blipped the unchanged approval: %+v", rec.published)
		}
	}
	if f.statuses[gateSHA("d")].Conclusion != "success" || f.statuses[gateSHA("a")].Conclusion != "success" || len(gate.ledger) != 2 {
		t.Fatalf("restart lost the unchanged approval: %+v", f.statuses)
	}
	f.badCI = 1
	restart()
	if f.statuses[gateSHA("d")].Conclusion != "failure" || len(gate.ledger) != 0 {
		t.Fatalf("restart kept an approval it could not prove again: %+v", f.statuses[gateSHA("d")])
	}
}

func TestMergeGateReopensTheLargestJournalItAccepts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gate.json")
	gate, err := NewReconciler(path, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	basis := strings.Repeat(strings.Repeat("a", 64)+",", journalBases-1) + strings.Repeat("b", 64)
	for i := range journalEntries {
		check := comparisonCheck(math.MaxInt64, fmt.Sprintf("%040x", i))
		gate.ledger[check.SHA], gate.bases[check.SHA] = check, basis
	}
	if err := gate.save(); err != nil {
		t.Fatal(err)
	}
	if gate, err = NewReconciler(path, math.MaxInt64); err != nil || len(gate.ledger) != journalEntries {
		t.Fatalf("the gate could not reopen its own journal: %v", err)
	}
	if err := gate.remember(comparisonCheck(1, gateSHA("f")), basis); err == nil {
		t.Fatal("the gate accepted more than it can reopen")
	}
}

// A red head left by the old head fallback is retired to pending once; heads
// without a gate status stay without one.
func TestMergeGateRetiresOldRedHeads(t *testing.T) {
	f := newGateFixture()
	f.badReview = 1 // An approved front would carry success on its head instead.
	old := Check{SHA: gateSHA("a"), ExternalID: fmt.Sprintf("fc-head-v1:%d:%s", f.repo.ID, gateSHA("a")), Conclusion: "failure", Summary: "old"}
	f.statuses[old.SHA] = old
	gate, err := NewReconciler(filepath.Join(t.TempDir(), "gate.json"), f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, gate)
	if got := f.statuses[old.SHA]; got.Conclusion != "" || got.Summary != headFallback {
		t.Fatalf("old red head not retired: %+v", got)
	}
}

// GitHub can regenerate an unchanged PR's test merge under a new SHA. The
// success stays on the old commit and GitHub refuses the merge for the missing
// status, so the sweep asks for a full pass instead of waiting for the next one.
func TestMergeGateSweepRequestsPassWhenTestMergeRegenerates(t *testing.T) {
	f := newGateFixture()
	gate, err := NewReconciler(filepath.Join(t.TempDir(), "gate.json"), f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(t, gate)
	if f.statuses[gateSHA("d")].Conclusion != "success" {
		t.Fatalf("front was not approved: %+v", f.statuses)
	}
	config := Project{ID: "project_a", Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: "main",
		NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	sweep := func() bool {
		t.Helper()
		refresh, err := gate.Sweep(t.Context(), f, func(string) Source { return f }, f, config)
		if err != nil {
			t.Fatal(err)
		}
		return refresh
	}
	if sweep() {
		t.Fatal("an unchanged approved front requested a full pass")
	}
	f.pulls[0].MergeHint = gateSHA("9") // Same head and base, new test merge.
	if !sweep() {
		t.Fatal("a regenerated test merge did not request a full pass")
	}
	f.reconcile(t, gate)
	if f.statuses[gateSHA("9")].Conclusion != "success" {
		t.Fatalf("the regenerated test merge was not approved: %+v", f.statuses)
	}
	if sweep() {
		t.Fatal("a republished test merge still requested a full pass")
	}
}

// Routing a finding to an approved front PR, or settling it, asks for a full
// pass at once. Any other wake costs no GitHub request.
func TestMergeGateReviewChangeRequestsPassOnlyForChangedHold(t *testing.T) {
	f := newGateFixture()
	gate, err := NewReconciler(filepath.Join(t.TempDir(), "gate.json"), f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	changed := func(want bool, why string) {
		t.Helper()
		if got := gate.ReviewChanged(t.Context(), f); got != want {
			t.Fatalf("%s: changed=%v, want %v", why, got, want)
		}
	}
	changed(false, "before the first pass")
	f.reconcile(t, gate)
	changed(false, "nothing changed")
	f.readReview = func() ([]string, error) { return []string{"routed_findings_pending"}, nil }
	changed(true, "a finding was routed to the approved PR")
	f.reconcile(t, gate)
	if got := f.statuses[gateSHA("d")].Conclusion; got != "failure" {
		t.Fatalf("the routed finding did not block: %q", got)
	}
	changed(false, "another finding on a PR already held")
	f.readReview = nil
	changed(true, "the last finding was settled")
	f.reconcile(t, gate)
	if got := f.statuses[gateSHA("d")].Conclusion; got != "success" {
		t.Fatalf("the settled PR did not pass again: %q", got)
	}
	// Adding a review to a finished PR, which may have auto-merge on, takes its
	// pass away in the first pass after the wake.
	f.readReview = func() ([]string, error) { return []string{"review_rounds_pending"}, nil }
	changed(true, "a review was added to the approved PR")
	f.reconcile(t, gate)
	for _, sha := range []string{gateSHA("d"), gateSHA("a")} {
		if got := f.statuses[sha].Conclusion; got == "success" {
			t.Fatalf("%s still passes after a review was added", sha)
		}
	}
}

// The live gate reads through the GitHub adapter, so it must offer the proof.
var _ mergeContentProver = (*reviewprovider.GitHub)(nil)

func TestMergeGateExplainsMissingRaceRunWithoutSpendingRetries(t *testing.T) {
	f := newGateFixture()
	f.reviewRace, f.rerunMissing = true, true
	f.changeCI = func(proof *reviewprovider.CIObservation) {
		proof.State = "unproven"
		proof.Assessment.Checks = []reviewprovider.RequiredCIAssessmentCheck{{Context: "Test", State: "unproven", Reason: "ci_required_check_missing"}}
	}
	gate := &Reconciler{}
	for range maxReviewRaceReruns + 1 {
		f.reconcile(t, gate)
		if state := gate.States()[1]; state.Approved || !strings.Contains(state.Holding, "no CI run matches") {
			t.Fatalf("missing run not explained: %+v", state)
		}
	}
	f.rerunMissing = false
	for range maxReviewRaceReruns {
		f.reconcile(t, gate)
	}
	if len(f.reruns) != maxReviewRaceReruns || strings.Contains(gate.States()[1].Holding, "no CI run matches") {
		t.Fatalf("miss spent retries or persisted after a match: %+v, %v", gate.States()[1], f.reruns)
	}
}

// The full race runs once a PR's reviews close (17 Dec 2026): the gate says
// so on the test merge, then reruns the PR's light CI run so it selects full.
func TestMergeGateStartsTheFullRaceOnceReviewsClose(t *testing.T) {
	f := newGateFixture()
	f.reviewRace = true
	missing := func(proof *reviewprovider.CIObservation) {
		proof.State = "unproven"
		proof.Assessment.Checks = []reviewprovider.RequiredCIAssessmentCheck{{Context: "Test", State: "unproven", Reason: "ci_required_check_missing"}}
	}
	f.changeCI = missing
	// Reviews still open: light only, no rerun, no "Reviews closed".
	f.badReview = 1
	gate := &Reconciler{}
	f.reconcile(t, gate)
	if s := f.statuses[gateSHA("d")]; s.Conclusion != "" || strings.HasPrefix(s.Summary, ReviewsClosed) || len(f.reruns) != 0 {
		t.Fatalf("open reviews: status %+v, reruns %v", s, f.reruns)
	}
	// Reviews close: pending with "Reviews closed", and one rerun of the exact comparison.
	f.badReview = 0
	f.reconcile(t, gate)
	if s := f.statuses[gateSHA("d")]; s.Conclusion != "" || !strings.HasPrefix(s.Summary, ReviewsClosed) {
		t.Fatalf("closed reviews must say so and stay pending: %+v", s)
	}
	if !slices.Equal(f.reruns, []string{"ci.yml #1 a c"}) {
		t.Fatalf("reruns = %v", f.reruns)
	}
	// A run still going is not rerun; the cap stops a loop.
	f.rerunRunning = true
	f.reconcile(t, gate)
	f.rerunRunning = false
	f.reconcile(t, gate)
	f.reconcile(t, gate)
	if len(f.reruns) != maxReviewRaceReruns {
		t.Fatalf("reruns = %v, want at most %d", f.reruns, maxReviewRaceReruns)
	}
	// The full race reported and passed: success, no more reruns.
	f.changeCI = nil
	f.reconcile(t, gate)
	if f.statuses[gateSHA("d")].Conclusion != "success" || len(f.reruns) != maxReviewRaceReruns {
		t.Fatalf("passing full race: %+v, reruns %v", f.statuses[gateSHA("d")], f.reruns)
	}
	// Reopened reviews take "Reviews closed" away again.
	f.badReview = 1
	f.reconcile(t, gate)
	if s := f.statuses[gateSHA("d")]; s.Conclusion == "success" || strings.HasPrefix(s.Summary, ReviewsClosed) {
		t.Fatalf("reopened reviews: %+v", s)
	}
}

func TestMergeGateDoesNotRerunWithoutReviewRaceOrWhenCIFailed(t *testing.T) {
	f := newGateFixture()
	f.changeCI = func(proof *reviewprovider.CIObservation) {
		proof.State = "unproven"
		proof.Assessment.Checks = []reviewprovider.RequiredCIAssessmentCheck{{Context: "Test", State: "unproven", Reason: "ci_required_check_missing"}}
	}
	f.reconcile(t, &Reconciler{})
	if len(f.reruns) != 0 {
		t.Fatalf("review race off but reran: %v", f.reruns)
	}
	f.reviewRace, f.changeCI, f.badCI = true, nil, 1
	f.reconcile(t, &Reconciler{})
	if len(f.reruns) != 0 || f.statuses[gateSHA("d")].Conclusion != "failure" {
		t.Fatalf("failed CI: %+v, reruns %v", f.statuses[gateSHA("d")], f.reruns)
	}
}

// The coordinator's CI pass counts only for its own head while CI cannot be
// read; CI that was read, and reviews, still decide.
func TestMergeGateCIPassCoversOnlyUnreadableCI(t *testing.T) {
	unread := errors.New("the reply was refused")
	check := func(state, reason string) func(*reviewprovider.CIObservation) {
		return func(o *reviewprovider.CIObservation) {
			o.State = "unproven"
			o.Assessment.Checks = []reviewprovider.RequiredCIAssessmentCheck{{State: state, Reason: reason}}
		}
	}
	for name, test := range map[string]struct {
		change func(*gateFixture)
		want   string
	}{
		"unreadable":       {func(f *gateFixture) { f.ciErr = unread }, "success"},
		"unproven":         {func(f *gateFixture) { f.changeCI = check("unproven", "ci_check_ambiguous") }, "success"},
		"another commit":   {func(f *gateFixture) { f.ciErr = unread; f.ciPasses[1] = gateSHA("9") }, ""},
		"review still due": {func(f *gateFixture) { f.ciErr = unread; f.badReview = 1 }, ""},
		"failed":           {func(f *gateFixture) { f.badCI = 1 }, "failure"},
		"one check failed": {func(f *gateFixture) { f.changeCI = check("failed", "ci_check_failed") }, "failure"},
		"failed, then unreadable": {func(f *gateFixture) {
			f.ciErr = unread
			f.changeCI = check("failed", "ci_check_failed")
		}, ""},
		"still running":  {func(f *gateFixture) { f.changeCI = check("pending", "ci_check_pending") }, ""},
		"never reported": {func(f *gateFixture) { f.changeCI = check("unproven", "ci_required_check_missing") }, ""},
		"moved during the read": {func(f *gateFixture) {
			f.changeCI = func(o *reviewprovider.CIObservation) { o.State, o.Reason = "unproven", "ci_observation_changed" }
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGateFixture()
			f.ciPasses = map[int64]string{1: gateSHA("a")}
			test.change(f)
			gate := &Reconciler{}
			f.reconcile(t, gate)
			got := f.statuses[gateSHA("d")]
			if got.Conclusion != test.want || len(got.Summary) > 140 && test.want == "success" {
				t.Fatalf("test merge: %+v, want %q", got, test.want)
			}
			if test.want != "success" {
				return
			}
			head := f.statuses[gateSHA("a")]
			if head.Conclusion != "success" || !strings.Contains(got.Summary, "coordinator") || !strings.Contains(head.Summary, "coordinator") {
				t.Fatalf("the status does not say who passed CI: %+v %+v", got, head)
			}
			// CI becomes readable and red: the approval goes.
			f.ciErr, f.changeCI, f.badCI = nil, nil, 1
			f.reconcile(t, gate)
			if f.statuses[gateSHA("d")].Conclusion != "failure" || f.statuses[gateSHA("a")].Conclusion == "success" {
				t.Fatalf("a red check kept the coordinator's pass: %+v", f.statuses)
			}
			// Unreadable again: the old pass doesn't come back.
			f.ciErr, f.badCI = unread, 0
			f.reconcile(t, gate)
			if f.statuses[gateSHA("d")].Conclusion == "success" || f.statuses[gateSHA("a")].Conclusion == "success" {
				t.Fatalf("the pass came back after a red read: %+v", f.statuses)
			}
			// Green after a rerun needs no pass; a new one counts again.
			f.ciErr = nil
			f.reconcile(t, gate)
			if got := f.statuses[gateSHA("d")]; got.Conclusion != "success" || strings.Contains(got.Summary, "coordinator") {
				t.Fatalf("green CI: %+v", got)
			}
			f.ciErr, f.ciPasses[1] = unread, gateSHA("a")
			f.reconcile(t, gate)
			if got := f.statuses[gateSHA("d")]; got.Conclusion != "success" || !strings.Contains(got.Summary, "coordinator") {
				t.Fatalf("passed again: %+v", got)
			}
		})
	}
}

// A pass that could not be ended in the database still stops counting.
func TestMergeGateHoldsWhileAFailedPassCannotBeEnded(t *testing.T) {
	f := newGateFixture()
	f.ciPasses = map[int64]string{1: gateSHA("a")}
	f.badCI, f.ciEndErr = 1, errors.New("the database is busy")
	gate := &Reconciler{}
	f.reconcile(t, gate)
	f.badCI, f.ciErr = 0, errors.New("the reply was refused")
	for range 2 { // The second pass ends it and still holds.
		f.reconcile(t, gate)
		if got := f.statuses[gateSHA("d")]; got.Conclusion == "success" {
			t.Fatalf("approved on an ended pass: %+v", got)
		}
		f.ciEndErr = nil
	}
	if len(f.ciPasses) != 0 || len(gate.failedCI) != 0 {
		t.Fatal(f.ciPasses, gate.failedCI)
	}
}

// Engine tests cover what a waiting merge does with these states.
func TestMergeGateReportsWhatEachPassDecidedAndWithdrew(t *testing.T) {
	f := newGateFixture()
	gate, err := NewReconciler(filepath.Join(t.TempDir(), "gate.json"), f.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	var withdrawn []int64
	gate.OnWithdrawn(func(_ context.Context, numbers []int64) { withdrawn = append(withdrawn, numbers...) })
	config := Project{ID: "project_a", Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: "main",
		NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	expect := func(why string, want reviewexec.MergeGateState) {
		t.Helper()
		f.reconcile(t, gate)
		want.Head, want.Base = f.pulls[0].HeadSHA, "main"
		if got := gate.States(); len(got) != 1 || got[1] != want {
			t.Fatalf("%s: got %+v, want %+v", why, got, want)
		}
	}
	expect("first pass", reviewexec.MergeGateState{Approved: true})
	if len(withdrawn) != 0 {
		t.Fatal("nothing had moved", withdrawn)
	}
	// Another merge moved the branch: the sweep says so and asks for a pass.
	f.pulls[0].BaseSHA = gateSHA("7")
	refresh, err := gate.Sweep(t.Context(), f, func(string) Source { return f }, f, config)
	if err != nil || !refresh || !slices.Equal(withdrawn, []int64{1}) {
		t.Fatalf("refresh %v, withdrawn %v, %v", refresh, withdrawn, err)
	}
	f.changeCandidate = func(c *reviewprovider.CICandidate) { c.State, c.MergeState, c.MergeSHA = "unproven", "pending", "" }
	expect("GitHub has no new test merge yet", reviewexec.MergeGateState{Holding: "GitHub is still working out whether it merges cleanly into main"})
	f.changeCandidate = func(c *reviewprovider.CICandidate) {
		c.State, c.MergeState, c.MergeSHA = "unproven", "conflicting", ""
	}
	expect("conflicts", reviewexec.MergeGateState{Refused: "it has merge conflicts with main"})
	f.changeCandidate = nil
	f.badCI = 1
	expect("failed check", reviewexec.MergeGateState{Refused: "a required CI check failed"})
	f.badCI, f.badReview = 0, 1
	expect("reviews reopened", reviewexec.MergeGateState{Refused: "required reviews are still due"})
	f.badReview = 0
	f.readReview = func() ([]string, error) { return []string{"review_configuration_changed"}, nil }
	expect("settings moved during the pass", reviewexec.MergeGateState{Holding: "review settings changed during the check; it will check again"})
	f.readReview = nil
	expect("passes again", reviewexec.MergeGateState{Approved: true})
	f.pulls = nil
	f.project.RepositoryID = 2
	if err := gate.Reconcile(t.Context(), f, func(string) Source { return f }, f, config); err == nil || gate.States() != nil {
		t.Fatal("a failed pass still reports states")
	}
}

type foreignPublisher struct {
	*gateFixture
	sha string
}

func (p foreignPublisher) Publish(ctx context.Context, repo string, check Check) error {
	if check.SHA == p.sha {
		return errForeignStatus
	}
	return p.gateFixture.Publish(ctx, repo, check)
}

// Another account's status on an unqueued PR is not the gate's to retire, and
// must not cost the queued PRs their approval. On a PR being judged it still does.
func TestMergeGateIgnoresAnotherAccountsStatusOnAnUnqueuedPR(t *testing.T) {
	f := newGateFixture()
	f.pulls = append(f.pulls, reviewprovider.MergeGatePull{Number: 9, HeadRepositoryID: 1, HeadRef: "other", BaseRef: "main", HeadSHA: gateSHA("8"), BaseSHA: gateSHA("c"), MergeHint: gateSHA("9")})
	config := Project{ID: "project_a", Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: "main", NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	for sha, approved := range map[string]bool{gateSHA("9"): true, gateSHA("d"): false} {
		clear(f.statuses)
		err := (&Reconciler{}).Reconcile(t.Context(), f, func(string) Source { return f }, foreignPublisher{f, sha}, config)
		if (err == nil) != approved || (f.statuses[gateSHA("d")].Conclusion == "success") != approved {
			t.Fatalf("status on %.1s: approved want %t, err %v, statuses %+v", sha, approved, err, f.statuses)
		}
	}
}

// An approved PR that leaves the queue after another account posted over its
// approval must not stop the PRs still in the queue.
func TestMergeGateForgetsAnApprovalAnotherAccountReplaced(t *testing.T) {
	f := newGateFixture()
	config := Project{ID: "project_a", Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: "main", NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	gate := &Reconciler{}
	f.reconcile(t, gate)
	merge := f.pulls[0].MergeHint
	if _, ok := gate.ledger[merge]; !ok {
		t.Fatal("the PR was not approved")
	}
	f.pulls = nil
	if err := gate.Reconcile(t.Context(), f, func(string) Source { return f }, foreignPublisher{f, merge}, config); err != nil || len(gate.ledger) != 0 {
		t.Fatalf("a replaced approval still blocks the project: ledger %v, %v", gate.ledger, err)
	}
}

// A pass that could not take an approval back is repeated at the next sweep,
// not at the next scheduled pass.
func TestMergeGateSweepRepeatsAnUnfinishedRevocation(t *testing.T) {
	f := newGateFixture()
	config := Project{ID: "project_a", Repository: f.repo.FullName, RepositoryID: f.repo.ID, Branch: "main", NativeChecks: []reviewprovider.RequiredCheck{{Context: "Test", AppID: 1}}}
	gate := &Reconciler{}
	f.reconcile(t, gate)
	sweep := func(want bool) {
		t.Helper()
		if refresh, err := gate.Sweep(t.Context(), f, func(string) Source { return f }, f, config); err != nil || refresh != want {
			t.Fatalf("refresh %t, want %t: %v", refresh, want, err)
		}
	}
	sweep(false)
	f.badReview = 1
	if err := gate.Reconcile(t.Context(), f, func(string) Source { return f }, refusingPublisher{}, config); err == nil || len(gate.ledger) == 0 {
		t.Fatal("the refused revocation was forgotten", err)
	}
	sweep(true)
	f.reconcile(t, gate)
	if len(gate.ledger) != 0 {
		t.Fatal("the approval was not taken back", gate.ledger)
	}
	sweep(false)
}

type refusingPublisher struct{}

func (refusingPublisher) Publish(context.Context, string, Check) error {
	return errors.New("GitHub is unavailable")
}
