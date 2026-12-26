package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
)

func TestReplayReviewsKeepsPrivateResultsAndComparesWithTheBaseline(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data")
	if code := run(t.Context(), []string{"migrate", "--data-dir", dir}, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
		t.Fatal(code)
	}
	replay := func(results string, extra ...string) (summary replaySummary, code int) {
		var stdout, stderr bytes.Buffer
		code = run(t.Context(), append([]string{"replay-reviews", "--data-dir", dir, "--captures-dir", dir, "--results", filepath.Join(root, results)}, extra...), &stdout, &stderr)
		if code == 0 {
			if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
				t.Fatal(err, stdout.String())
			}
		}
		return summary, code
	}
	if first, code := replay("first.json", "--baseline", filepath.Join(root, "missing.json")); code != 0 || first.State != "baseline" {
		t.Fatalf("%d %+v", code, first)
	}
	if info, err := os.Stat(filepath.Join(root, "first.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	if err := writeReplayResults(filepath.Join(root, "deployed.json"), []reviewruntime.ReplayOutcome{{Attempt: "review_attempt_a", Capture: "c", Channel: "hosted", State: "capture_recorded", Proven: true}}); err != nil {
		t.Fatal(err)
	}
	if second, code := replay("second.json", "--baseline", filepath.Join(root, "deployed.json")); code != 0 || second.State != "passed" || second.RegressionCount != 0 {
		t.Fatalf("a capture retention removed is no regression: %d %+v", code, second)
	}
	if kept, err := readReplayResults(filepath.Join(root, "second.json")); err != nil || len(kept) != 0 {
		t.Fatal("results of released captures must not pile up", kept, err)
	}
	if err := os.WriteFile(filepath.Join(root, "bad.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, code := replay("third.json", "--baseline", filepath.Join(root, "bad.json")); code != 3 {
		t.Fatal("an unreadable baseline must not pass", code)
	}
	if _, code := replay("fourth.json", "--workers", "0"); code != 2 {
		t.Fatal(code)
	}
}

// A build that can no longer read GitHub's own CI replies is refused, as the
// null runner_id release of 23 Dec 2026 should have been.
func TestReplaySavedRepliesHoldsABuildToWhatItReadBefore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "primary.gob")
	save := func(body string) []reviewruntime.ReplayOutcome {
		g, err := reviewprovider.NewGitHub("synthetic-token")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		g.LoadConditional(path)
		g.RememberReply("/repos/owner/repo/commits/"+strings.Repeat("a", 40)+"/check-runs?filter=all&page=1&per_page=100", body)
		if err := g.SaveConditional(); err != nil {
			t.Fatal(err)
		}
		outcomes, total, err := replaySavedReplies(t.Context(), filepath.Dir(path))
		if err != nil || total != 1 || len(outcomes) != 1 {
			t.Fatalf("%v, %d replies, %+v", err, total, outcomes)
		}
		return outcomes
	}
	read, refused := save(`{"total_count":0,"check_runs":[]}`), save(`{"total_count":null,"check_runs":[]}`)
	if result := reviewruntime.CompareReplay(read, refused); len(result.Regressions) != 1 || !strings.Contains(result.Regressions[0].Detail, "refused 1 of 1") {
		t.Fatalf("%+v", result)
	}
	if result := reviewruntime.CompareReplay(refused, refused); len(result.Regressions) != 0 {
		t.Fatalf("a reply no build reads must not hold a release back: %+v", result)
	}
}
