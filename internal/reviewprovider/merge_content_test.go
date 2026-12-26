package reviewprovider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 23 Dec 2026, #228: GitHub kept a test merge on the stack parent after the PR
// moved onto main, whose merge commit had the same tree. The content proof
// accepts only identical base trees with the same merge base for the head.
func TestSameMergeContentNeedsSameTreeAndMergeBase(t *testing.T) {
	head, old, live, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	tree, mergeBase := strings.Repeat("e", 40), strings.Repeat("f", 40)
	compare := func(base, tree, mergeBase string) string {
		return `{"status":"ahead","ahead_by":9,"behind_by":0,"base_commit":{"sha":"` + base + `","commit":{"tree":{"sha":"` + tree + `"}}},"merge_base_commit":{"sha":"` + mergeBase + `"}}`
	}
	candidate := CICandidate{State: "unproven", Reason: "ci_merge_base_mismatch", MergeState: "unproven", Repository: "owner/repo", RepositoryID: 5, PullNumber: 228, HeadSHA: head, BaseSHA: live, BaseRef: "main",
		MergeBaseMismatch: &CIMergeBaseMismatch{PRBaseSHA: live, LiveBaseSHA: live, MergeSHA: merge, MergeBaseParentSHA: old}}
	for name, tc := range map[string]struct {
		liveTree, liveMergeBase string
		want                    bool
	}{
		"identical":          {tree, mergeBase, true},
		"different tree":     {strings.Repeat("1", 40), mergeBase, false},
		"another merge base": {tree, strings.Repeat("2", 40), false},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				switch r.URL.Path {
				case "/repos/owner/repo/compare/" + old + "..." + head:
					_, _ = w.Write([]byte(compare(old, tree, mergeBase)))
				case "/repos/owner/repo/compare/" + live + "..." + head:
					_, _ = w.Write([]byte(compare(live, tc.liveTree, tc.liveMergeBase)))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer s.Close()
			c := candidate
			g := testGitHub(s, "synthetic-secret")
			sameMergeContents.Lock()
			clear(sameMergeContents.known)
			sameMergeContents.Unlock()
			if got, err := g.SameMergeContent(t.Context(), c); err != nil || got != tc.want {
				t.Fatal(got, err)
			}
			if got, err := g.SameMergeContent(t.Context(), c); err != nil || got != tc.want || reads != 2 {
				t.Fatal("the answer for exact commits was not remembered", got, err, reads)
			}
		})
	}

	// Anything but a stable base mismatch is not judged and reads nothing.
	quiet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected read %s", r.URL.Path)
	}))
	defer quiet.Close()
	g := testGitHub(quiet, "synthetic-secret")
	verified := candidate
	verified.State, verified.Reason, verified.MergeSHA = "complete", "", merge
	if got, err := g.SameMergeContent(t.Context(), verified); err != nil || got {
		t.Fatal(got, err)
	}
}

// sameContentParent is the earlier base GitHub kept the test merge on in the
// observation fixture's same_merge_content mode.
const sameContentParent = "9999999999999999999999999999999999999999"

// 24 Dec 2026, FireMUD #3601: after a retarget GitHub kept the test merge on
// the old parent, whose tree the new base had. The merge gate already judged
// that merge; agents' CI reads still reported ci_merge_base_mismatch, and the
// PR got a develop merge only to refresh it. A CI read now judges the same
// merge with the same proof, and still reports the mismatch without it.
func TestObserveRequiredCIJudgesProvablySameEarlierMerge(t *testing.T) {
	sameMergeContents.Lock()
	clear(sameMergeContents.known)
	sameMergeContents.Unlock()
	f := newCIObservationFixture(t, "same_merge_content")
	got, err := f.g.ObserveRequiredCI(t.Context(), ciObservationTarget())
	if err != nil || got.Candidate == nil {
		t.Fatal(got, err)
	}
	c := got.Candidate
	if c.State != "complete" || c.MergeState != "verified" || c.MergeSHA != candidateMerge || c.MergeBaseParentSHA != sameContentParent || c.MergeBaseMismatch != nil {
		t.Fatalf("the earlier merge was not judged as itself: %+v", c)
	}
	if got.Reason == "ci_merge_base_mismatch" || got.Selection != "test_merge" || got.SelectedCommitSHA != candidateMerge {
		t.Fatalf("CI was not read from the proven merge: state=%s reason=%s selection=%s sha=%s", got.State, got.Reason, got.Selection, got.SelectedCommitSHA)
	}

	// Without the proof (another tree) the mismatch stands and nothing is credited.
	stale := newCIObservationFixture(t, "stale_merge_parent")
	got, err = stale.g.ObserveRequiredCI(t.Context(), ciObservationTarget())
	if err != nil || got.Reason != "ci_merge_base_mismatch" || got.Candidate == nil || got.Candidate.MergeBaseMismatch == nil || got.Results != nil {
		t.Fatal("an unproven earlier merge was credited", got, err)
	}
}
