package reviewprovider

import (
	"net/http"
	"strconv"
	"testing"
	"time"
)

// Tests run sequentially; save and restore process-local telemetry while
// holding its lock so repeated test runs cannot inherit synthetic answers.
func isolateGitHubAnswers(t *testing.T) {
	t.Helper()
	githubAnswers.mu.Lock()
	ring, next, full := githubAnswers.ring, githubAnswers.next, githubAnswers.full
	githubAnswers.ring, githubAnswers.next, githubAnswers.full = [githubAnswerCapacity]GitHubAnswer{}, 0, false
	githubAnswers.mu.Unlock()
	t.Cleanup(func() {
		githubAnswers.mu.Lock()
		githubAnswers.ring, githubAnswers.next, githubAnswers.full = ring, next, full
		githubAnswers.mu.Unlock()
	})
}

func TestRecentGitHubAnswersSelectsOnePR(t *testing.T) {
	isolateGitHubAnswers(t)
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	h := http.Header{"X-Ratelimit-Remaining": {"12"}}
	recordGitHubAnswer(now, "/repos/o/r/pulls/7731", &http.Response{StatusCode: 502, Header: h}, false)
	recordGitHubAnswer(now, "/repos/o/r/pulls/77", &http.Response{StatusCode: 200}, false)
	recordGitHubAnswer(now, "/repos/another/r/issues/7731/comments", nil, true)
	for _, path := range []string{
		"/repos/o/r/actions/workflows/pulls/7731", "/repos/o/pulls/7731", "/repositories/20/issues/7731", "/unrelated/pulls/7731",
		"/repos/o/r/contents/issues/7731", "/repos/o/r/pulls/77310", "/repos/o/r/pulls/07731", "/repos//r/issues/7731", "/repos/o/../pulls/7731",
	} {
		recordGitHubAnswer(now, path, nil, false)
	}
	got := RecentGitHubAnswers(7731, now.Add(-time.Second), 10)
	if len(got) != 2 || !got[0].Gated || got[0].Path != "/repos/another/r/issues/7731/comments" || got[1].Status != 502 || got[1].Remaining != 12 {
		t.Fatalf("got %+v", got)
	}
}

func TestRecentGitHubAnswersRingWrapKeepsNewestAndHonorsCutoff(t *testing.T) {
	isolateGitHubAnswers(t)
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	const extra = 3
	for i := range githubAnswerCapacity + extra {
		recordGitHubAnswer(now.Add(time.Duration(i)*time.Second), "/repos/o/r/pulls/"+strconv.Itoa(i+1), nil, false)
	}
	got := RecentGitHubAnswers(0, now, githubAnswerCapacity+1)
	if len(got) != githubAnswerCapacity || got[0].Path != "/repos/o/r/pulls/"+strconv.Itoa(githubAnswerCapacity+extra) || got[len(got)-1].Path != "/repos/o/r/pulls/"+strconv.Itoa(extra+1) {
		t.Fatalf("ring did not retain its newest bounded entries: count=%d", len(got))
	}
	cutoff := now.Add(time.Duration(githubAnswerCapacity+extra-2) * time.Second)
	if got = RecentGitHubAnswers(0, cutoff, githubAnswerCapacity); len(got) != 2 || !got[1].At.Equal(cutoff) {
		t.Fatalf("inclusive cutoff not honored: %+v", got)
	}
	if got = RecentGitHubAnswers(0, cutoff, 1); len(got) != 1 || got[0].Path != "/repos/o/r/pulls/"+strconv.Itoa(githubAnswerCapacity+extra) {
		t.Fatalf("limit or newest-first order not honored: %+v", got)
	}
	if got = RecentGitHubAnswers(1, now, 10); len(got) != 0 {
		t.Fatalf("evicted answer still visible: %+v", got)
	}
}
