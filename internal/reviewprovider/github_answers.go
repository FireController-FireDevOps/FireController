package reviewprovider

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHubAnswer is one recent GitHub API answer as the controller saw it: the
// request path (no query or credential), status and rate-limit facts. Status
// zero means no answer arrived (a transport failure or a local gate).
type GitHubAnswer struct {
	At        time.Time
	Path      string
	Status    int
	Remaining int64
	Gated     bool
}

const githubAnswerCapacity = 2048

var githubAnswers = struct {
	mu   sync.Mutex
	ring [githubAnswerCapacity]GitHubAnswer
	next int
	full bool
}{}

func recordGitHubAnswer(now time.Time, path string, response *http.Response, gated bool) {
	answer := GitHubAnswer{At: now.UTC(), Path: path, Remaining: -1, Gated: gated}
	if response != nil {
		answer.Status = response.StatusCode
		answer.Remaining = quotaNumber(response.Header, "X-RateLimit-Remaining")
	}
	githubAnswers.mu.Lock()
	githubAnswers.ring[githubAnswers.next] = answer
	githubAnswers.next = (githubAnswers.next + 1) % githubAnswerCapacity
	githubAnswers.full = githubAnswers.full || githubAnswers.next == 0
	githubAnswers.mu.Unlock()
}

// GitHub accepts both named and numeric repository paths. Only match
// pulls and issues directly under that repository, never nested lookalikes.
func githubAnswerNamesPull(path, namePrefix, idPrefix, want string) bool {
	rest, ok := strings.CutPrefix(path, idPrefix)
	if !ok {
		if len(path) < len(namePrefix) || !strings.EqualFold(path[:len(namePrefix)], namePrefix) {
			return false
		}
		rest = path[len(namePrefix):]
	}
	resource, tail, _ := strings.Cut(rest, "/")
	number, _, _ := strings.Cut(tail, "/")
	return (resource == "pulls" || resource == "issues") && number == want
}

// RecentGitHubAnswers returns the newest answers for one PR in the
// inclusive time window. A restart clears this process-local memory.
func RecentGitHubAnswers(repo Repository, pull int64, since, through time.Time, limit int) []GitHubAnswer {
	if pull < 1 || repo.ID < 1 || !validRepositorySelector(repo.FullName) || limit <= 0 {
		return nil
	}
	namePrefix := "/repos/" + repo.FullName + "/"
	idPrefix := "/repositories/" + strconv.FormatInt(repo.ID, 10) + "/"
	want := strconv.FormatInt(pull, 10)
	githubAnswers.mu.Lock()
	defer githubAnswers.mu.Unlock()
	count := githubAnswers.next
	if githubAnswers.full {
		count = githubAnswerCapacity
	}
	var out []GitHubAnswer
	for i := 0; i < count && len(out) < limit; i++ {
		a := githubAnswers.ring[(githubAnswers.next-1-i+githubAnswerCapacity)%githubAnswerCapacity]
		if a.At.Before(since) || a.At.After(through) || !githubAnswerNamesPull(a.Path, namePrefix, idPrefix, want) {
			continue
		}
		out = append(out, a)
	}
	return out
}
