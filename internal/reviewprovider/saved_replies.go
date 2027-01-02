package reviewprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SavedReplies is how this build reads the replies of one kind that the live
// service last received from GitHub.
type SavedReplies struct {
	Kind string
	Read int
	// Refused counts replies this build cannot read, First names one of them.
	Refused int
	First   string
	// Unsettled counts refused lists of several pages. Their pages can come
	// from different moments, so the refusal proves nothing about the reader.
	Unsettled int
}

var savedReplyPath = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/(?:actions/(runs)(?:/([0-9]+)(?:/attempts/([0-9]+)/(jobs))?)?|commits/([0-9a-f]{40})/(check-runs|check-suites|statuses))$`)

var errReplyNotSaved = errors.New("reply not saved")

// GitHub sometimes records a failed Actions job and its check ending
// before they start. Replay can read both without granting any CI credit.
func replayableFailure(status, conclusion string) bool {
	return status == "completed" && conclusion == "failure"
}

type savedReplyTransport struct {
	replies       map[string]conditionalEntry
	missing       bool
	multiplePages bool
}

func (t *savedReplyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if page := r.URL.Query().Get("page"); page != "" && page != "1" {
		t.multiplePages = true
	}
	entry, ok := t.replies[r.URL.String()]
	if !ok {
		// An App lookup is optional: the status rows are read without it.
		t.missing = t.missing || !strings.HasPrefix(r.URL.Path, "/apps/")
		return nil, errReplyNotSaved
	}
	body, err := entry.decodedBody()
	if err != nil {
		t.missing = true
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: entry.headers.Clone(), Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
}

// ReadSavedReplies runs this build's GitHub Actions, check and status readers
// over the replies saved in a conditional cache snapshot. It contacts nobody.
// Decoding is strict, so a field read with the wrong type loses whole CI
// results: on 23 Dec 2026 a null runner_id did, and no made-up test reply had one.
func ReadSavedReplies(ctx context.Context, path string) ([]SavedReplies, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	snapshot, entries, err := readConditionalSnapshot(file, true)
	if err != nil {
		return nil, err
	}
	transport := &savedReplyTransport{replies: make(map[string]conditionalEntry, len(entries))}
	for _, e := range entries {
		if snapshot.Version == conditionalSnapshotVersion || crc32.ChecksumIEEE(e.Body) == e.BodyCRC {
			transport.replies[e.Key] = conditionalEntry{body: e.Body, headers: e.Headers, expandedSize: e.ExpandedSize, compressed: e.Compressed}
		}
	}
	g := &GitHub{baseURL: githubAPIURL, httpClient: &http.Client{Transport: transport}}
	kinds := map[string]*SavedReplies{}
	for key, entry := range transport.replies {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		target, err := url.Parse(key)
		if err != nil || !strings.HasPrefix(key, githubAPIURL+"/") {
			continue
		}
		match := savedReplyPath.FindStringSubmatch(target.Path)
		query := target.Query()
		if match == nil || query.Has("page") && query.Get("page") != "1" {
			continue
		}
		body, err := entry.decodedBody()
		if err != nil {
			continue
		}
		transport.missing, transport.multiplePages = false, false
		kind, err := g.readSavedReply(ctx, target.Path, query, match, body)
		if kind == "" || transport.missing {
			continue
		}
		result := kinds[kind]
		if result == nil {
			result = &SavedReplies{Kind: kind}
			kinds[kind] = result
		}
		var failure *Error
		switch {
		case err == nil:
			result.Read++
		case !errors.As(err, &failure) || failure.Code != "provider_invalid_response":
			// A list that moved between pages or is too long to prove is an answer.
			result.Read++
		// A next link alone does not explain a failure on page one.
		case transport.multiplePages:
			result.Unsettled++
		default:
			if result.Refused++; result.First == "" || target.RequestURI() < result.First {
				result.First = target.RequestURI()
			}
		}
	}
	out := make([]SavedReplies, 0, len(kinds))
	for _, result := range kinds {
		out = append(out, *result)
	}
	slices.SortFunc(out, func(a, b SavedReplies) int { return strings.Compare(a.Kind, b.Kind) })
	return out, nil
}

// readSavedReply calls the reader the live service uses for this path. The
// identities a live caller already knows come from the reply itself.
func (g *GitHub) readSavedReply(ctx context.Context, path string, query url.Values, match []string, body []byte) (string, error) {
	repository, budget := match[1], &actionsBudget{}
	var identity struct {
		Runs []struct {
			Repository struct {
				ID int64 `json:"id"`
			} `json:"repository"`
		} `json:"workflow_runs"`
		Jobs []struct {
			HeadSHA string `json:"head_sha"`
		} `json:"jobs"`
	}
	switch {
	case match[5] == "jobs":
		_ = json.Unmarshal(body, &identity)
		var run githubActionsRun
		run.ID, _ = strconv.ParseInt(match[3], 10, 64)
		run.RunAttempt, _ = strconv.ParseInt(match[4], 10, 64)
		if len(identity.Jobs) > 0 {
			run.HeadSHA = identity.Jobs[0].HeadSHA
		}
		_, err := g.actionsJobPages(ctx, path, repository, run, budget, githubMaxPages, githubMaxItems, actionsJobMode{replay: true}, time.Time{})
		if err == nil { // the CI run page reads the same jobs with its own label rules
			_, err = g.actionsJobPages(ctx, path, repository, run, &actionsBudget{}, githubMaxPages, githubMaxItems, actionsJobMode{replay: true, diagnostic: true}, time.Time{})
		}
		return "actions_jobs", err
	case match[3] != "":
		var run githubActionsRun
		if _, err := g.actionsRead(ctx, path, nil, budget, &run); err != nil {
			return "actions_run", err
		}
		if !validActionsRun(run, repository, run.HeadSHA, run.CheckSuiteID) {
			return "actions_run", invalidResponse(false, http.StatusOK)
		}
		return "actions_run", nil
	case match[2] != "":
		if !query.Has("head_sha") || query.Has("check_suite_id") || query.Has("event") {
			return "", nil
		}
		// An empty or unreadable list names no repository; the reader judges it.
		repositoryID := int64(1)
		if _ = json.Unmarshal(body, &identity); len(identity.Runs) > 0 {
			repositoryID = identity.Runs[0].Repository.ID
		}
		_, err := g.actionsHeadRuns(ctx, path, repository, repositoryID, query.Get("head_sha"), budget)
		return "actions_runs", err
	case match[7] == "check-runs":
		if query.Get("filter") != "all" {
			return "", nil
		}
		_, err := g.readCheckPages(ctx, path, match[6], budget, func(row CICheckRun) bool {
			return replayableFailure(row.Status, row.Conclusion)
		})
		return "check_runs", err
	case match[7] == "check-suites":
		if query.Get("per_page") != "1" {
			return "", nil
		}
		_, err := g.ciSuiteCount(ctx, path, match[6], budget)
		return "check_suites", err
	default:
		_, err := g.ciStatuses(ctx, path, budget)
		return "statuses", err
	}
}

// RememberReply saves body as GitHub's reply to a GET of target, for tests of
// the replay outside this package.
func (g *GitHub) RememberReply(target, body string) {
	request, err := http.NewRequest(http.MethodGet, githubAPIURL+target, nil)
	if err != nil {
		return
	}
	g.rememberConditional(request, &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Etag": {`"saved"`}}}, []byte(body))
}
