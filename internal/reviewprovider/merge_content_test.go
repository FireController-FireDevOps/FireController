package reviewprovider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 23 Dec 2026, #228: GitHub kept a test merge on the stack parent after the PR
// moved onto main, whose merge commit had the same tree. The content proof
// accepts only identical base trees with the same single merge base for the
// head, or with both bases already in the head. The counts are the ones GitHub gave for #228.
func TestSameMergeContentNeedsSameTreeAndMergeBase(t *testing.T) {
	head, old, live, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	tree, fork := strings.Repeat("e", 40), strings.Repeat("f", 40)
	compare := func(base, tree, mergeBase string, ahead, behind int) string {
		return fmt.Sprintf(`{"ahead_by":%d,"behind_by":%d,"base_commit":{"sha":"%s","commit":{"tree":{"sha":"%s"}}},"merge_base_commit":{"sha":"%s"}}`, ahead, behind, base, tree, mergeBase)
	}
	candidate := CICandidate{State: "unproven", Reason: "ci_merge_base_mismatch", MergeState: "unproven", Repository: "owner/repo", RepositoryID: 5, PullNumber: 228, HeadSHA: head, BaseSHA: live, BaseRef: "main",
		MergeBaseMismatch: &CIMergeBaseMismatch{PRBaseSHA: live, LiveBaseSHA: live, MergeSHA: merge, MergeBaseParentSHA: old}}
	retargeted := func() map[string]string {
		return map[string]string{
			old + "..." + head:  compare(old, tree, old, 9, 0),
			live + "..." + head: compare(live, tree, old, 9, 1),
			old + "..." + live:  compare(old, tree, old, 1, 0),
		}
	}
	for name, tc := range map[string]struct {
		change func(map[string]string)
		reads  int
		want   bool
		fails  bool
	}{
		"retargeted onto the parent's merge": {func(map[string]string) {}, 3, true, false},
		"different tree": {func(r map[string]string) {
			r[live+"..."+head] = compare(live, strings.Repeat("1", 40), old, 9, 1)
		}, 2, false, false},
		"another merge base": {func(r map[string]string) {
			r[live+"..."+head] = compare(live, tree, strings.Repeat("2", 40), 9, 1)
		}, 2, false, false},
		// The live base also merged a commit the head has: the head lacks one
		// of its commits, the reported merge base two.
		"a second merge base": {func(r map[string]string) {
			r[old+"..."+live] = compare(old, tree, old, 2, 0)
		}, 3, false, false},
		"both bases past the fork": {func(r map[string]string) {
			r[old+"..."+head], r[live+"..."+head] = compare(old, tree, fork, 9, 2), compare(live, tree, fork, 9, 3)
			r[fork+"..."+old], r[fork+"..."+live] = compare(fork, tree, fork, 2, 0), compare(fork, tree, fork, 3, 0)
		}, 4, true, false},
		// Both bases are already in the head, whatever lies between them.
		"head contains both bases": {func(r map[string]string) {
			r[live+"..."+head] = compare(live, tree, live, 8, 0)
		}, 2, true, false},
		"head contains both bases, different trees": {func(r map[string]string) {
			r[live+"..."+head] = compare(live, strings.Repeat("1", 40), live, 8, 0)
		}, 2, false, false},
		"unreadable count": {func(r map[string]string) { delete(r, old+"..."+live) }, 0, false, true},
		"incomplete count": {func(r map[string]string) {
			r[old+"..."+live] = strings.Replace(r[old+"..."+live], `"ahead_by":1,`, "", 1)
		}, 0, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			replies, reads := retargeted(), 0
			tc.change(replies)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				reply, ok := replies[strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/compare/")]
				if !ok {
					w.WriteHeader(http.StatusNotFound)
				}
				_, _ = w.Write([]byte(reply))
			}))
			defer s.Close()
			c := candidate
			g := testGitHub(s, "synthetic-secret")
			sameMergeContents.Lock()
			clear(sameMergeContents.known)
			sameMergeContents.Unlock()
			got, err := g.SameMergeContent(t.Context(), c)
			if got != tc.want || (err != nil) != tc.fails {
				t.Fatal(got, err)
			}
			if tc.fails {
				if proven, err := g.provenPreviousBase(t.Context(), c); err != nil || proven.MergeBaseMismatch == nil {
					t.Fatal("an unread proof credited the earlier merge")
				}
				return
			}
			if got, err := g.SameMergeContent(t.Context(), c); err != nil || got != tc.want || reads != tc.reads {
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
