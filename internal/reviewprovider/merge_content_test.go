package reviewprovider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 23 Dec 2026, #228: GitHub kept a test merge on the stack parent after the PR
// moved onto main, whose merge commit had the same tree. The API can prove
// content equivalence from same-direction unique endpoints or a bounded
// count proof; the reported interior merge base alone cannot exclude criss-cross history.
func TestSameMergeContentNeedsSameTreeAndMergeBase(t *testing.T) {
	head, old, live, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	tree, mergeBase := strings.Repeat("e", 40), strings.Repeat("f", 40)
	compare := func(base, tree, mergeBase, status string) string {
		ahead, behind := 9, 0
		if status == "behind" {
			ahead, behind = 0, 9
		}
		return fmt.Sprintf(`{"status":%q,"ahead_by":%d,"behind_by":%d,"base_commit":{"sha":%q,"commit":{"tree":{"sha":%q}}},"merge_base_commit":{"sha":%q}}`,
			status, ahead, behind, base, tree, mergeBase)
	}
	candidate := CICandidate{State: "unproven", Reason: "ci_merge_base_mismatch", MergeState: "unproven", Repository: "owner/repo", RepositoryID: 5, PullNumber: 228, HeadSHA: head, BaseSHA: live, BaseRef: "main",
		MergeBaseMismatch: &CIMergeBaseMismatch{PRBaseSHA: live, LiveBaseSHA: live, MergeSHA: merge, MergeBaseParentSHA: old}}
	for name, tc := range map[string]struct {
		oldMergeBase, liveMergeBase string
		oldStatus, liveStatus       string
		liveTree                    string
		want                        bool
	}{
		"both bases ancestors":        {old, live, "ahead", "ahead", tree, true},
		"head ancestor of both":       {head, head, "behind", "behind", tree, true},
		"different tree":              {old, live, "ahead", "ahead", strings.Repeat("1", 40), false},
		"ambiguous matching interior": {mergeBase, mergeBase, "ahead", "ahead", tree, false},
		"another interior base":       {mergeBase, strings.Repeat("2", 40), "ahead", "ahead", tree, false},
		"mixed endpoint direction":    {old, head, "ahead", "behind", tree, false},
		"nonendpoint after retarget":  {old, old, "ahead", "ahead", tree, false},
		"contradictory status":        {old, live, "behind", "ahead", tree, false},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				switch r.URL.Path {
				case "/repos/owner/repo/compare/" + old + "..." + head:
					_, _ = w.Write([]byte(compare(old, tree, tc.oldMergeBase, tc.oldStatus)))
				case "/repos/owner/repo/compare/" + live + "..." + head:
					_, _ = w.Write([]byte(compare(live, tc.liveTree, tc.liveMergeBase, tc.liveStatus)))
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

func TestSameMergeContentProvesUniqueCommonAncestorWithCounts(t *testing.T) {
	head, old, live, common := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	tree := strings.Repeat("e", 40)
	merge := strings.Repeat("f", 40)
	compare := func(base, mb, status string, ahead, behind int64) map[string]any {
		return map[string]any{"status": status, "ahead_by": ahead, "behind_by": behind,
			"base_commit":       map[string]any{"sha": base, "commit": map[string]any{"tree": map[string]any{"sha": tree}}},
			"merge_base_commit": map[string]any{"sha": mb}}
	}
	for _, tc := range []struct {
		name          string
		retarget      bool
		mutate        func(map[string]map[string]any)
		want, wantErr bool
		reads         int
	}{
		{"exact #228 retarget", true, nil, true, false, 3},
		{"both bases beyond fork", false, nil, true, false, 4},
		{"second common ancestor", false, func(f map[string]map[string]any) { f[common+"..."+old]["ahead_by"] = int64(3) }, false, false, 3},
		{"other base has extra common ancestor", false, func(f map[string]map[string]any) { f[common+"..."+live]["ahead_by"] = int64(5) }, false, false, 4},
		{"different head-only counts", false, func(f map[string]map[string]any) { f[live+"..."+head]["ahead_by"] = int64(8) }, false, false, 2},
		{"different reported merge base", false, func(f map[string]map[string]any) {
			f[live+"..."+head]["merge_base_commit"] = map[string]any{"sha": old}
		}, false, false, 2},
		{"different trees", false, func(f map[string]map[string]any) {
			f[live+"..."+head]["base_commit"] = map[string]any{"sha": live, "commit": map[string]any{"tree": map[string]any{"sha": live}}}
		}, false, false, 2},
		{"not an ancestor", false, func(f map[string]map[string]any) { f[common+"..."+old]["behind_by"] = int64(1) }, false, false, 3},
		{"wrong proof base SHA", false, func(f map[string]map[string]any) {
			f[common+"..."+old]["base_commit"] = map[string]any{"sha": old, "commit": map[string]any{"tree": map[string]any{"sha": tree}}}
		}, false, true, 3},
		{"missing count", false, func(f map[string]map[string]any) { delete(f[common+"..."+old], "ahead_by") }, false, true, 3},
		{"malformed count", false, func(f map[string]map[string]any) { f[common+"..."+old]["ahead_by"] = "2" }, false, true, 3},
		{"negative count", false, func(f map[string]map[string]any) { f[common+"..."+old]["ahead_by"] = int64(-1) }, false, true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sameMergeContents.Lock()
			clear(sameMergeContents.known)
			sameMergeContents.Unlock()
			facts := map[string]map[string]any{
				old + "..." + head:    compare(old, common, "diverged", 9, 2),
				live + "..." + head:   compare(live, common, "diverged", 9, 4),
				common + "..." + old:  compare(common, common, "ahead", 2, 0),
				common + "..." + live: compare(common, common, "ahead", 4, 0),
			}
			if tc.retarget {
				// Actual #228 facts: old parent equals M, new main adds
				// only its merge commit, neither contributes new shared history.
				facts[old+"..."+head] = compare(old, old, "ahead", 9, 0)
				facts[live+"..."+head] = compare(live, old, "diverged", 9, 1)
				facts[old+"..."+live] = compare(old, old, "ahead", 1, 0)
			}
			if tc.mutate != nil {
				tc.mutate(facts)
			}
			reads := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				key := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/compare/")
				if facts[key] == nil || r.URL.Query().Get("per_page") != "1" {
					t.Error("unexpected proof request", r.URL.RequestURI())
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(facts[key])
			}))
			defer s.Close()
			g := testGitHub(s, "synthetic-secret")
			c := CICandidate{State: "unproven", Reason: "ci_merge_base_mismatch", MergeState: "unproven", Repository: "owner/repo", RepositoryID: 5, PullNumber: 228, HeadSHA: head, BaseSHA: live, BaseRef: "main",
				MergeBaseMismatch: &CIMergeBaseMismatch{PRBaseSHA: live, LiveBaseSHA: live, MergeSHA: merge, MergeBaseParentSHA: old}}
			got, err := g.SameMergeContent(t.Context(), c)
			if got != tc.want || (err != nil) != tc.wantErr || reads != tc.reads {
				t.Fatalf("same=%v err=%v reads=%d want %v/%v/%d", got, err, reads, tc.want, tc.wantErr, tc.reads)
			}
			if !tc.wantErr {
				if got, err := g.SameMergeContent(t.Context(), c); got != tc.want || err != nil || reads != tc.reads {
					t.Fatalf("exact proof did not use stable comparison cache: %v %v %d", got, err, reads)
				}
			}
		})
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
	// The shared fixture's reported interior merge base cannot prove
	// uniqueness. For this positive case, make the comparison responses
	// independently prove that each exact base is an ancestor of the head.
	transport := f.g.httpClient.Transport
	f.g.httpClient.Transport = actionsRoundTrip(func(r *http.Request) (*http.Response, error) {
		if base, ok := strings.CutPrefix(r.URL.Path, "/repos/owner/repo/compare/"); ok {
			base, head, _ := strings.Cut(base, "...")
			if head != candidateHead || base != candidateBase && base != sameContentParent {
				t.Errorf("unexpected compare %s", r.URL.Path)
			}
			body := fmt.Sprintf(`{"status":"ahead","ahead_by":1,"behind_by":0,"base_commit":{"sha":%q,"commit":{"tree":{"sha":%q}}},"merge_base_commit":{"sha":%q}}`, base, strings.Repeat("1", 40), base)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}
		return transport.RoundTrip(r)
	})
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

	// Identical trees and matching interior merge bases are not enough.
	sameMergeContents.Lock()
	clear(sameMergeContents.known)
	sameMergeContents.Unlock()
	ambiguous := newCIObservationFixture(t, "same_merge_content")
	got, err = ambiguous.g.ObserveRequiredCI(t.Context(), ciObservationTarget())
	if err != nil || got.Reason != "ci_merge_base_mismatch" || got.Candidate == nil || got.Candidate.MergeBaseMismatch == nil || got.Results != nil {
		t.Fatal("an ambiguous earlier merge was credited", got, err)
	}

	// Without the proof (another tree) the mismatch stands and nothing is credited.
	stale := newCIObservationFixture(t, "stale_merge_parent")
	got, err = stale.g.ObserveRequiredCI(t.Context(), ciObservationTarget())
	if err != nil || got.Reason != "ci_merge_base_mismatch" || got.Candidate == nil || got.Candidate.MergeBaseMismatch == nil || got.Results != nil {
		t.Fatal("an unproven earlier merge was credited", got, err)
	}
}
