package reviewprovider

import (
	"testing"
)

// A marked context lets the observation's PR response serve the CI
// candidate's first read once; the candidate's final read and any later
// collection read live.
func TestSharedPullReadServesOnlyTheNextCandidateRead(t *testing.T) {
	f, targets := cohortFixture(t, "")
	path := "/repos/owner/repo/pulls/7"
	ctx := WithSharedPullRead(t.Context())
	if _, _, err := f.g.PullWithRepository(ctx, "owner/repo", 7); err != nil {
		t.Fatal(err)
	}
	_, before := f.snapshot()
	var target CITarget
	for _, candidate := range targets {
		if candidate.PullNumber == 7 {
			target = candidate
		}
	}
	if target.PullNumber == 0 {
		t.Fatal("fixture has no PR 7")
	}
	if o, err := f.g.ObserveCIGate(ctx, target, "main"); err != nil || o.State != "satisfied" {
		t.Fatal(o.State, err)
	}
	_, shared := f.snapshot()
	if o, err := f.g.ObserveCIGate(ctx, target, "main"); err != nil || o.State != "satisfied" {
		t.Fatal(o.State, err)
	}
	_, live := f.snapshot()
	if saved := (live[path] - shared[path]) - (shared[path] - before[path]); saved != 1 {
		t.Fatal("shared read saved", saved, "requests, want exactly the first candidate read")
	}
}

func TestSharedPullReadMissLeavesOriginalAdapterAndPathIntact(t *testing.T) {
	for _, wrongAdapter := range []bool{false, true} {
		name := "different_path"
		if wrongAdapter {
			name = "different_adapter"
		}
		t.Run(name, func(t *testing.T) {
			origin, targets := cohortFixture(t, "")
			ctx := WithSharedPullRead(t.Context())
			if _, _, err := origin.g.PullWithRepository(ctx, "owner/repo", 7); err != nil {
				t.Fatal(err)
			}
			other, target := origin, targets[1]
			if wrongAdapter {
				other, _ = cohortFixture(t, "")
				target = targets[0]
			}
			// The fixture rewrites PR 8 to PR 7 before counting requests.
			_, before := other.snapshot()
			if o, err := other.g.PullCICandidate(ctx, target.Repository, target.RepositoryID, target.PullNumber, target.HeadSHA); err != nil || o.State != "complete" {
				t.Fatal(o.State, err)
			}
			_, after := other.snapshot()
			if reads := after[candidatePullPath] - before[candidatePullPath]; reads != 2 {
				t.Fatalf("mismatched candidate made %d PR reads, want two live reads", reads)
			}
			_, before = origin.snapshot()
			if o, err := origin.g.PullCICandidate(ctx, targets[0].Repository, targets[0].RepositoryID, targets[0].PullNumber, targets[0].HeadSHA); err != nil || o.State != "complete" {
				t.Fatal(o.State, err)
			}
			_, after = origin.snapshot()
			if reads := after[candidatePullPath] - before[candidatePullPath]; reads != 1 {
				t.Fatalf("matching candidate made %d PR reads, want one final live read", reads)
			}
			before = after
			if o, err := origin.g.PullCICandidate(ctx, targets[0].Repository, targets[0].RepositoryID, targets[0].PullNumber, targets[0].HeadSHA); err != nil || o.State != "complete" {
				t.Fatal(o.State, err)
			}
			_, after = origin.snapshot()
			if reads := after[candidatePullPath] - before[candidatePullPath]; reads != 2 {
				t.Fatalf("later matching candidate made %d PR reads, want two live reads", reads)
			}
		})
	}
}
