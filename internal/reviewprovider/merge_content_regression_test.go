package reviewprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPreviousBaseProofRejectsEqualTreesWithDifferentThreeWayInputs(t *testing.T) {
	// The process-wide comparison cache intentionally survives adapter
	// instances. Identical fixture commits recur with -count and must not
	// inherit an earlier test's comparison rather than exercise both reads.
	resetComparisonCache := func() {
		sameMergeContents.Lock()
		clear(sameMergeContents.known)
		sameMergeContents.Unlock()
	}
	resetComparisonCache()
	t.Cleanup(resetComparisonCache)

	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		for _, env := range os.Environ() {
			if !strings.HasPrefix(env, "GIT_") {
				cmd.Env = append(cmd.Env, env)
			}
		}
		// Force identical object IDs across repeats independently of wall
		// clock timing, so -count=2 always exercises cache isolation.
		cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", name)
	}
	git("init", "-q", "-b", "base")
	write("x", "0\n")
	git("commit", "-qm", "B0")
	old := git("rev-parse", "HEAD")
	write("x", "1\n")
	git("commit", "-qm", "C")
	common := git("rev-parse", "HEAD")
	git("branch", "feature")
	git("revert", "--no-edit", common)
	live := git("rev-parse", "HEAD")
	git("checkout", "-q", "feature")
	write("y", "unrelated\n")
	git("commit", "-qm", "H")
	head := git("rev-parse", "HEAD")
	oldTree, liveTree := git("rev-parse", old+"^{tree}"), git("rev-parse", live+"^{tree}")
	if oldTree != liveTree || git("merge-base", old, head) != old || git("merge-base", live, head) != common {
		t.Fatal("fixture does not hold equal base trees and different ancestry")
	}
	// Compute actual test merges: B0 retains x=1, while B1's revert wins
	// against a head that changed only y after C. Old credit would be wrong.
	testMerge := func(base, branch string) (string, string) {
		git("checkout", "-qb", branch, base)
		git("merge", "--no-ff", "--no-edit", head)
		return git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
	}
	merge, oldResult := testMerge(old, "old-test")
	_, liveResult := testMerge(live, "live-test")
	if oldResult == liveResult {
		t.Fatal("fixture's actual test merge trees did not differ")
	}
	facts := map[string]any{}
	for _, base := range []string{old, live} {
		counts := strings.Fields(git("rev-list", "--left-right", "--count", base+"..."+head))
		behind, _ := strconv.Atoi(counts[0])
		ahead, _ := strconv.Atoi(counts[1])
		status := "diverged"
		if behind == 0 {
			status = "ahead"
		}
		facts["/repos/owner/repo/compare/"+base+"..."+head] = map[string]any{
			"status": status, "ahead_by": ahead, "behind_by": behind,
			"base_commit":       map[string]any{"sha": base, "commit": map[string]any{"tree": map[string]any{"sha": git("rev-parse", base+"^{tree}")}}},
			"merge_base_commit": map[string]any{"sha": git("merge-base", base, head)},
		}
	}
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		fact, ok := facts[r.URL.Path]
		if !ok {
			t.Error("unexpected compare", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(fact); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	c := CICandidate{State: "unproven", Reason: "ci_merge_base_mismatch", MergeState: "unproven", Repository: "owner/repo", RepositoryID: 5, PullNumber: 228, HeadSHA: head, BaseSHA: live, BaseRef: "main", MergeBaseMismatch: &CIMergeBaseMismatch{PRBaseSHA: live, LiveBaseSHA: live, MergeSHA: merge, MergeBaseParentSHA: old}}
	g := testGitHub(server, "secret")
	same, err := g.SameMergeContent(t.Context(), c)
	if err != nil || same {
		t.Fatalf("unexpected comparison result %v, %v; facts=%+v", same, err, facts)
	}
	got, err := g.provenPreviousBase(t.Context(), c)
	if err != nil || got.State != "unproven" || got.Reason != "ci_merge_base_mismatch" || got.MergeBaseMismatch == nil || got.MergeSHA != "" || reads.Load() != 2 {
		t.Fatalf("old test merge was credited: %+v reads=%d", got, reads.Load())
	}
}

func TestPreparedPreviousBaseProofPreservesAccountBackoff(t *testing.T) {
	sameMergeContents.Lock()
	clear(sameMergeContents.known)
	sameMergeContents.Unlock()
	var refused atomic.Bool
	var after atomic.Int32
	g, targets, _ := fullCountCohortFixtureHook(t, "same_merge_content", func(w http.ResponseWriter, r *http.Request) bool {
		if refused.Load() {
			after.Add(1)
		}
		if strings.Contains(r.URL.Path, "/compare/") && refused.CompareAndSwap(false, true) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		return false
	})
	batch, err := g.NewCIGateCohort(t.Context(), targets, "main")
	if err != nil {
		t.Fatal(err)
	}
	defer batch.Close()
	err = batch.PrepareBatched(t.Context())
	var stopped *CIBatchAccountFailure
	var original *Error
	if !errors.As(err, &stopped) || !errors.As(err, &original) || original.Status != http.StatusTooManyRequests || original.RetryAfterSeconds != 120 || !refused.Load() || after.Load() != 0 || batch.batched != nil {
		t.Fatal("lost original provider refusal or continued reads", err, original, refused.Load(), after.Load(), batch.batched)
	}
}

// writeSharedMergeBase answers a comparison from base when every base shares
// one merge base with the head, which takes four reads to prove.
func writeSharedMergeBase(w http.ResponseWriter, base string) {
	common, behind := strings.Repeat("8", 40), 1
	if base == common {
		behind = 0
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ahead_by": 1, "behind_by": behind,
		"base_commit":       map[string]any{"sha": base, "commit": map[string]any{"tree": map[string]any{"sha": strings.Repeat("1", 40)}}},
		"merge_base_commit": map[string]any{"sha": common}})
}

func TestOrdinaryPreviousBaseProofPreservesAccountBackoff(t *testing.T) {
	for _, collector := range []string{"required", "gate"} {
		for _, final := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_final_%t", collector, final), func(t *testing.T) {
				sameMergeContents.Lock()
				clear(sameMergeContents.known)
				sameMergeContents.Unlock()
				var branches, compares, after atomic.Int32
				var refused atomic.Bool
				newLive := strings.Repeat("7", 40)
				g, targets, _ := fullCountCohortFixtureHook(t, "same_merge_content", func(w http.ResponseWriter, r *http.Request) bool {
					if refused.Load() {
						after.Add(1)
					}
					if r.URL.Path == candidateBranchPath && final && branches.Add(1) > 2 {
						_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]any{"sha": newLive}})
						return true
					}
					if path, ok := strings.CutPrefix(r.URL.Path, "/repos/owner/repo/compare/"); ok {
						if n := compares.Add(1); !final || n > 4 {
							refused.Store(true)
							w.Header().Set("Retry-After", "120")
							w.WriteHeader(http.StatusTooManyRequests)
							return true
						}
						base, _, _ := strings.Cut(path, "...")
						writeSharedMergeBase(w, base)
						return true
					}
					return false
				})
				var o CIObservation
				var err error
				if collector == "required" {
					o, err = g.ObserveRequiredCI(t.Context(), targets[0])
				} else {
					o, err = g.ObserveCIGate(t.Context(), targets[0], "main")
				}
				stage := "candidate"
				if final {
					stage = "candidate_recheck"
				}
				var original *Error
				if !errors.As(err, &original) || original.Status != http.StatusTooManyRequests || original.RetryAfterSeconds != 120 ||
					!GitHubBackoffEligible(err) || CICollectionStage(err) != stage || o.State != "unproven" ||
					!refused.Load() || after.Load() != 0 || t.Context().Err() != nil {
					t.Fatalf("lost live-context backoff or continued reads: state=%s err=%v stage=%q compares=%d branches=%d after=%d", o.State, err, CICollectionStage(err), compares.Load(), branches.Load(), after.Load())
				}
			})
		}
	}
}

func TestOrdinaryPreviousBaseProofNonBackoffFailureRemainsMismatch(t *testing.T) {
	sameMergeContents.Lock()
	clear(sameMergeContents.known)
	sameMergeContents.Unlock()
	g, targets, _ := fullCountCohortFixtureHook(t, "same_merge_content", func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "/compare/") {
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		return false
	})
	o, err := g.ObserveRequiredCI(t.Context(), targets[0])
	if err != nil || o.State != "unproven" || o.Reason != "ci_merge_base_mismatch" {
		t.Fatalf("non-backoff optional proof failure should remain a mismatch: %+v err=%v", o, err)
	}
}

func TestPreviousBaseProofReportsCancellationInCollectors(t *testing.T) {
	for _, collector := range []string{"ordinary", "cohort", "batched"} {
		for _, final := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_final_%t", collector, final), func(t *testing.T) {
				sameMergeContents.Lock()
				clear(sameMergeContents.known)
				sameMergeContents.Unlock()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var branches, compares atomic.Int32
				var cancelled atomic.Bool
				var after atomic.Int32
				newLive := strings.Repeat("7", 40)
				g, targets, _ := fullCountCohortFixtureHook(t, "same_merge_content", func(w http.ResponseWriter, r *http.Request) bool {
					if cancelled.Load() {
						after.Add(1)
					}
					if r.URL.Path == candidateBranchPath && final && branches.Add(1) > 2 {
						_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]any{"sha": newLive}})
						return true
					}
					if path, ok := strings.CutPrefix(r.URL.Path, "/repos/owner/repo/compare/"); ok {
						n := compares.Add(1)
						if !final || n > 3 {
							cancelled.Store(true)
							cancel()
							<-r.Context().Done()
							return true
						}
						base, head, _ := strings.Cut(path, "...")
						// The live base is one commit past the earlier one.
						behind := 0
						if base != sameContentParent && head == candidateHead {
							behind = 1
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"status": "ahead", "ahead_by": 1, "behind_by": behind,
							"base_commit":       map[string]any{"sha": base, "commit": map[string]any{"tree": map[string]any{"sha": strings.Repeat("1", 40)}}},
							"merge_base_commit": map[string]any{"sha": sameContentParent}})
						return true
					}
					return false
				})
				var o CIObservation
				var err error
				if collector == "ordinary" {
					o, err = g.ObserveRequiredCI(ctx, targets[0])
				} else {
					var rows []ciObservationCohortResult
					if collector == "cohort" {
						rows, err = g.observeCIGateSourceCohort(ctx, targets[:1], "main")
					} else {
						rows, err = g.observeCIGateBatchedCohort(ctx, targets[:1], "main")
					}
					if err == nil && len(rows) == 1 {
						o, err = rows[0].Observation, rows[0].Err
					}
				}
				stage := "candidate"
				if final {
					stage = "candidate_recheck"
				}
				if !cancelled.Load() || !errors.Is(err, context.Canceled) || CICollectionStage(err) != stage ||
					o.State != "unproven" || after.Load() != 0 {
					t.Fatalf("cancellation lost or further requests: state=%s reason=%s err=%v stage=%q compares=%d branches=%d after=%d", o.State, o.Reason, err, CICollectionStage(err), compares.Load(), branches.Load(), after.Load())
				}
			})
		}
	}
}

func TestPreviousBaseProofCancelledContextCannotUseWarmCache(t *testing.T) {
	c := CICandidate{State: "unproven", Reason: "ci_merge_base_mismatch", Repository: "owner/repo", HeadSHA: candidateHead,
		MergeBaseMismatch: &CIMergeBaseMismatch{LiveBaseSHA: candidateBase, MergeSHA: candidateMerge, MergeBaseParentSHA: sameContentParent}}
	key := c.Repository + "\x00" + sameContentParent + "\x00" + candidateBase + "\x00" + candidateHead
	sameMergeContents.Lock()
	sameMergeContents.known[key] = true
	sameMergeContents.Unlock()
	t.Cleanup(func() {
		sameMergeContents.Lock()
		delete(sameMergeContents.known, key)
		sameMergeContents.Unlock()
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g := &GitHub{}
	if same, err := g.SameMergeContent(ctx, c); same || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled compare used warm cache", same, err)
	}
	if got, err := g.provenPreviousBase(ctx, c); got.State != "unproven" || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled candidate became verified", got, err)
	}
}

func TestPreviousBaseCountProofCancellationIsNotCached(t *testing.T) {
	sameMergeContents.Lock()
	clear(sameMergeContents.known)
	sameMergeContents.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	var stop atomic.Bool
	stop.Store(true)
	g, targets, _ := fullCountCohortFixtureHook(t, "same_merge_content", func(w http.ResponseWriter, r *http.Request) bool {
		path, ok := strings.CutPrefix(r.URL.Path, "/repos/owner/repo/compare/")
		if !ok {
			return false
		}
		calls.Add(1)
		base, head, _ := strings.Cut(path, "...")
		status, ahead, behind := "ahead", 9, 0
		if base == candidateBase && head == candidateHead {
			status, behind = "diverged", 1
		}
		if base == sameContentParent && head == candidateBase {
			if stop.Load() {
				cancel()
				<-r.Context().Done()
				return true
			}
			ahead = 1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "ahead_by": ahead, "behind_by": behind,
			"base_commit":       map[string]any{"sha": base, "commit": map[string]any{"tree": map[string]any{"sha": strings.Repeat("1", 40)}}},
			"merge_base_commit": map[string]any{"sha": sameContentParent}})
		return true
	})
	c := CICandidate{State: "unproven", Reason: "ci_merge_base_mismatch", MergeState: "unproven", Repository: targets[0].Repository, RepositoryID: targets[0].RepositoryID,
		PullNumber: targets[0].PullNumber, HeadSHA: candidateHead, BaseSHA: candidateBase, MergeBaseMismatch: &CIMergeBaseMismatch{PRBaseSHA: candidateBase, LiveBaseSHA: candidateBase, MergeSHA: candidateMerge, MergeBaseParentSHA: sameContentParent}}
	if got, err := g.provenPreviousBase(ctx, c); got.State != "unproven" || !errors.Is(err, context.Canceled) || calls.Load() != 3 {
		t.Fatal("count proof swallowed cancellation", got, err, calls.Load())
	}
	stop.Store(false)
	if got, err := g.provenPreviousBase(t.Context(), c); got.State != "complete" || err != nil || calls.Load() != 6 {
		t.Fatal("cancelled proof polluted immutable cache", got, err, calls.Load())
	}
}

type previousBaseCloseCancelBody struct {
	io.Reader
	cancel context.CancelFunc
}

func (b previousBaseCloseCancelBody) Close() error {
	b.cancel()
	return nil
}

func TestPreviousBaseProofPreservesProviderRefusalWhenCollectionEnds(t *testing.T) {
	for _, tc := range []struct {
		status  int
		backoff bool
	}{
		{http.StatusTooManyRequests, true},
		{http.StatusServiceUnavailable, true},
		{http.StatusNotFound, false},
		{http.StatusUnauthorized, false},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := &ciBatchStop{cancel: cancel}
			ctx = context.WithValue(ctx, ciBatchStopKey{}, stop)
			c := CICandidate{
				State: "unproven", Reason: "ci_merge_base_mismatch", Repository: "owner/backoff-after-close",
				HeadSHA: strings.Repeat("a", 40),
				MergeBaseMismatch: &CIMergeBaseMismatch{
					LiveBaseSHA: strings.Repeat("b", 40), MergeBaseParentSHA: strings.Repeat("c", 40),
					MergeSHA: strings.Repeat("d", 40),
				},
			}
			reads := 0
			g := &GitHub{token: "synthetic", baseURL: githubAPIURL, httpClient: &http.Client{
				Transport: actionsRoundTrip(func(r *http.Request) (*http.Response, error) {
					reads++
					return &http.Response{
						StatusCode: tc.status,
						Header:     http.Header{"Retry-After": {"120"}},
						// The provider status and headers have already arrived before
						// request cleanup ends the enclosing collection.
						Body:    previousBaseCloseCancelBody{Reader: strings.NewReader(""), cancel: cancel},
						Request: r,
					}, nil
				}),
			}}
			got, err := g.provenPreviousBase(ctx, c)
			if got.State != c.State || got.MergeBaseMismatch != c.MergeBaseMismatch || reads != 1 || ctx.Err() == nil {
				t.Fatal("optional proof changed candidate or continued reads", got, reads, ctx.Err())
			}
			if tc.backoff {
				var failure *Error
				if !errors.As(err, &failure) || failure.Status != tc.status || failure.RetryAfterSeconds != 120 ||
					!GitHubBackoffEligible(err) || stop.failure() != err {
					t.Fatal("original provider backoff evidence was lost", err, failure, stop.failure())
				}
			} else if !errors.Is(err, context.Canceled) || stop.failure() != nil {
				t.Fatal("non-backoff failure changed cancellation semantics", err, stop.failure())
			}
		})
	}
}
