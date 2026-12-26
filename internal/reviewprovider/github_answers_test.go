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
	recordGitHubAnswer(now, "/repos/o/r/issues/7731/comments", nil, true)
	recordGitHubAnswer(now, "/repositories/23/pulls/7731", &http.Response{StatusCode: 200}, false)
	recordGitHubAnswer(now, "/repos/another/r/issues/7731/comments", nil, true)
	recordGitHubAnswer(now.Add(time.Second), "/repos/o/r/issues/7731", &http.Response{StatusCode: 504}, false)
	for _, path := range []string{
		"/repos/o/r/actions/workflows/pulls/7731", "/repos/o/pulls/7731", "/repositories/20/issues/7731", "/unrelated/pulls/7731",
		"/repos/o/r/contents/issues/7731", "/repos/o/r/pulls/77310", "/repos/o/r/pulls/07731", "/repos//r/issues/7731", "/repos//23/issues/7731", "/repos/o/../pulls/7731",
	} {
		recordGitHubAnswer(now, path, nil, false)
	}
	got := RecentGitHubAnswers(Repository{ID: 23, FullName: "O/R"}, 7731, now.Add(-time.Second), now, 10)
	if len(got) != 3 || got[0].Path != "/repositories/23/pulls/7731" || !got[1].Gated || got[1].Path != "/repos/o/r/issues/7731/comments" || got[2].Status != 502 || got[2].Remaining != 12 {
		t.Fatalf("got %+v", got)
	}
}

func TestRecentGitHubAnswersRingWrapKeepsNewestAndHonorsCutoff(t *testing.T) {
	isolateGitHubAnswers(t)
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	const extra = 3
	repo := Repository{ID: 23, FullName: "o/r"}
	through := now.Add(time.Duration(githubAnswerCapacity+extra) * time.Second)
	const prefix = "/repos/o/r/issues/7731/comments/"
	for i := range githubAnswerCapacity + extra {
		recordGitHubAnswer(now.Add(time.Duration(i)*time.Second), prefix+strconv.Itoa(i+1), nil, false)
	}
	got := RecentGitHubAnswers(repo, 7731, now, through, githubAnswerCapacity+1)
	if len(got) != githubAnswerCapacity || got[0].Path != prefix+strconv.Itoa(githubAnswerCapacity+extra) || got[len(got)-1].Path != prefix+strconv.Itoa(extra+1) {
		t.Fatalf("ring did not retain its newest bounded entries: count=%d", len(got))
	}
	cutoff := now.Add(time.Duration(githubAnswerCapacity+extra-2) * time.Second)
	if got = RecentGitHubAnswers(repo, 7731, cutoff, through, githubAnswerCapacity); len(got) != 2 || !got[1].At.Equal(cutoff) {
		t.Fatalf("inclusive cutoff not honored: %+v", got)
	}
	if got = RecentGitHubAnswers(repo, 7731, cutoff, through, 1); len(got) != 1 || got[0].Path != prefix+strconv.Itoa(githubAnswerCapacity+extra) {
		t.Fatalf("limit or newest-first order not honored: %+v", got)
	}
	if got = RecentGitHubAnswers(repo, 7731, now, now, 10); len(got) != 0 {
		t.Fatalf("evicted answer still visible: %+v", got)
	}
}
