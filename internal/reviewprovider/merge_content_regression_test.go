package reviewprovider

import (
	"encoding/json"
	"errors"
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
	got := g.provenPreviousBase(t.Context(), c)
	if got.State != "unproven" || got.Reason != "ci_merge_base_mismatch" || got.MergeBaseMismatch == nil || got.MergeSHA != "" || reads.Load() != 2 {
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
