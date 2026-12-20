package reviewexec

import (
	"context"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestCIWatchProjectsExactStackResultWithoutChangingRequiredAuthority(t *testing.T) {
	head := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	base := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	merge := "cccccccccccccccccccccccccccccccccccccccc"
	now := time.Now().UTC()
	input := CIWatchItem{State: "pending", ObservedHeadSHA: head, ObservedBaseSHA: base, BaseRef: "stack/parent", GateRef: "main"}
	observation := reviewprovider.CIObservation{
		Target:     reviewprovider.CITarget{RepositoryID: 1418705294, PullNumber: 42, HeadSHA: head, BaseSHA: base, BaseRef: input.BaseRef},
		Candidate:  &reviewprovider.CICandidate{HeadSHA: head, BaseSHA: base, BaseRef: input.BaseRef, MergeState: "verified", MergeSHA: merge},
		Authority:  reviewprovider.RequiredCheckAuthority{Branch: "main", Checks: []reviewprovider.RequiredCheck{{Context: "validate", AppID: 15368}}},
		ObservedAt: now,
	}
	proof := reviewprovider.ScopedStackCI{
		Check: reviewprovider.CICheckRun{ID: 25, AppID: 15368, Name: "stack-validate", HeadSHA: head, Status: "completed", Conclusion: "success"},
		RunID: 26, RunAttempt: 1, MergeSHA: merge, ObservedAt: now.Add(time.Second),
	}
	result := input
	if !applyScopedStackCI("project", observation, &result, &proof) || result.State != "passed" || result.GateRef != input.BaseRef ||
		result.Selection != "test_merge" || result.CICommitSHA != merge || result.Required != 1 || result.Satisfied != 1 ||
		len(result.Checks) != 1 || result.Checks[0].Context != "stack-validate" || !hash.MatchString(result.ObservationKey) ||
		observation.Authority.Branch != "main" || observation.Authority.Checks[0].Context != "validate" {
		t.Fatalf("scoped watch result or retained authority is wrong: %+v", result)
	}
	previousKey := result.ObservationKey
	proof.RunAttempt++
	result = input
	if !applyScopedStackCI("project", observation, &result, &proof) || result.ObservationKey == previousKey {
		t.Fatal("rearming the watch must observe a new numbered attempt")
	}
	proof.Check.Conclusion = "failure"
	result = input
	if !applyScopedStackCI("project", observation, &result, &proof) || result.State != "failed" || result.Failed != 1 ||
		result.Satisfied != 0 || result.Checks[0].CheckRun.Conclusion != "failure" {
		t.Fatalf("scoped failure was lost: %+v", result)
	}
	// Main's other required checks keep their own verdicts beside stack-validate.
	contains := reviewprovider.CICommitStatus{ID: 31, AppID: 15368, Context: "Develop contains head", State: "success", CreatedAt: now, UpdatedAt: now}
	observation.Results = &reviewprovider.CIResultInventory{HeadSHA: head, ObservedAt: now, Checks: []reviewprovider.CICheckRun{}, Statuses: []reviewprovider.CICommitStatus{contains}}
	proof.Check.Conclusion = "success"
	for _, tc := range []struct{ other, state, reason string }{
		{"satisfied", "passed", ""},
		{"pending", "pending", "ci_watch_check_pending"},
		{"unproven", "pending", "ci_required_checks_unproven"},
		{"failed", "failed", "ci_required_checks_failed"},
	} {
		proof.Others = []reviewprovider.RequiredCIAssessmentCheck{{Context: contains.Context, AppID: 15368, State: tc.other, StatusID: contains.ID}}
		result = input
		if !applyScopedStackCI("project", observation, &result, &proof) || result.State != tc.state || result.Reason != tc.reason ||
			result.Required != 2 || len(result.Checks) != 2 || result.Checks[1].Context != contains.Context ||
			result.Checks[1].CommitStatus == nil || result.Checks[1].CommitStatus.ID != contains.ID {
			t.Fatalf("other required check %s was not carried: %+v", tc.other, result)
		}
	}
	proof.Others = nil
	for name, change := range map[string]func(*reviewprovider.ScopedStackCI){
		"stale comparison": func(proof *reviewprovider.ScopedStackCI) { proof.MergeSHA = base },
		"old head":         func(proof *reviewprovider.ScopedStackCI) { proof.Check.HeadSHA = base },
		"skipped":          func(proof *reviewprovider.ScopedStackCI) { proof.Check.Conclusion = "skipped" },
		"neutral":          func(proof *reviewprovider.ScopedStackCI) { proof.Check.Conclusion = "neutral" },
	} {
		t.Run(name, func(t *testing.T) {
			modified := proof
			change(&modified)
			result := input
			if applyScopedStackCI("project", observation, &result, &modified) || result.State != "pending" {
				t.Fatalf("unproven scoped result was credited: %+v", result)
			}
		})
	}
}

type scopedWatchTestReader struct {
	*ciWatchReader
	pull       reviewprovider.Pull
	scopedCall int
}

func (r *scopedWatchTestReader) Repository(context.Context, int64) (reviewprovider.Repository, error) {
	return reviewprovider.Repository{ID: r.pull.RepositoryID, FullName: "FireController-FireDevOps/FireController", DefaultBranch: "main"}, nil
}

func (r *scopedWatchTestReader) Pull(context.Context, string, int64) (reviewprovider.Pull, error) {
	return r.pull, nil
}

func (r *scopedWatchTestReader) ObserveCIGate(ctx context.Context, target reviewprovider.CITarget, gate string) (reviewprovider.CIObservation, error) {
	observation, err := r.ciWatchReader.ObserveCIGate(ctx, target, gate)
	if err == nil {
		observation.MergeState = "verified"
		observation.Candidate.MergeState = "verified"
		observation.Candidate.MergeSHA = "cccccccccccccccccccccccccccccccccccccccc"
	}
	return observation, err
}

func (r *scopedWatchTestReader) ObserveScopedStackCI(_ context.Context, observation reviewprovider.CIObservation) (*reviewprovider.ScopedStackCI, error) {
	r.scopedCall++
	return &reviewprovider.ScopedStackCI{
		Check: reviewprovider.CICheckRun{
			ID: 25, AppID: 15368, Name: "stack-validate", HeadSHA: observation.Target.HeadSHA, Status: "completed", Conclusion: "success",
		},
		RunID: 26, RunAttempt: 1, MergeSHA: observation.Candidate.MergeSHA, ObservedAt: time.Now().UTC(),
	}, nil
}

func TestCIWatchScopesOnlySameRepositoryStackComparisons(t *testing.T) {
	const repoID = 1418705294
	pull := lifecyclePull(42)
	pull.RepositoryID = repoID
	pull.HeadRepositoryID = repoID
	pull.BaseRef = "stack/parent"
	ctx := t.Context()
	for _, tc := range []struct {
		name    string
		baseRef string
		headID  int64
		scoped  bool
	}{
		{"stack", "stack/parent", repoID, true},
		{"protected main", "main", repoID, false},
		{"protected develop", "develop", repoID, false},
		{"fork", "stack/parent", repoID + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pull := pull
			pull.BaseRef, pull.HeadRepositoryID = tc.baseRef, tc.headID
			reader := &scopedWatchTestReader{ciWatchReader: &ciWatchReader{}, pull: pull}
			options, err := lifecycleOptions(nil)
			if err != nil {
				t.Fatal(err)
			}
			schedule := newLifecycleSchedule(options)
			watchCtx, cancel := context.WithCancel(ctx)
			t.Cleanup(cancel)
			sub := &ciWatchSubscription{targets: []CIWatchTarget{{PullNumber: pull.Number}}, bases: []string{""}}
			entry := &ciWatchEntry{owners: map[*ciWatchSubscription]bool{sub: true}, cancel: cancel}
			claim := &ciWatchClaim{entry: entry, ctx: watchCtx}
			target := lifecycleTarget{watch: claim, project: "project", repository: repoID, number: pull.Number, reader: reader}
			if err := (&Engine{}).observeCIWatch(ctx, target, schedule); err != nil {
				t.Fatal(err)
			}
			result := entry.result
			if tc.scoped {
				if reader.scopedCall != 1 || result.State != "passed" || result.GateRef != tc.baseRef {
					t.Fatalf("exact stack proof did not settle the watch: calls=%d %+v", reader.scopedCall, result)
				}
			} else if reader.scopedCall != 0 || result.State != "pending" || result.GateRef != "main" {
				t.Fatalf("watch substituted scoped evidence outside the feature stack: calls=%d %+v", reader.scopedCall, result)
			}
		})
	}
}
