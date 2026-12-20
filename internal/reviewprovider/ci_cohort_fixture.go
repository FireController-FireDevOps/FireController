package reviewprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// RunCICohortFixture qualifies the production library's count witness path
// with a fixed invented comparison and an in-memory transport. It reads no
// environment, credential, local state, or provider service.
func RunCICohortFixture(ctx context.Context, movement bool) (CISuiteQualification, error) {
	const repository = "fixture/project"
	heads := [2]string{strings.Repeat("a", 40), strings.Repeat("b", 40)}
	base := strings.Repeat("c", 40)
	targets := []CITarget{
		{Repository: repository, RepositoryID: 1, PullNumber: 1, HeadSHA: heads[0], BaseSHA: base, BaseRef: "main"},
		{Repository: repository, RepositoryID: 1, PullNumber: 2, HeadSHA: heads[1], BaseSHA: base, BaseRef: "main"},
	}
	transport := &ciFixtureTransport{repository: repository, heads: heads, movement: movement}
	g := &GitHub{baseURL: "http://127.0.0.1:1", httpClient: &http.Client{Transport: transport}}
	c, err := g.NewCIGateCohort(ctx, targets, "main")
	if err != nil {
		return CISuiteQualification{State: "refused"}, err
	}
	defer c.Close()
	return c.QualifySuiteBatch(ctx)
}

type ciFixtureTransport struct {
	repository string
	heads      [2]string
	movement   bool
	calls      int
}

func (t *ciFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Context().Err() != nil {
		return nil, r.Context().Err()
	}
	// This test adapter cannot delegate to any actual network transport.
	if r.URL.Host != "127.0.0.1:1" || r.Header.Get("Authorization") != "" {
		return nil, errors.New("unexpected CI fixture destination or authorization")
	}
	t.calls++
	var body any
	if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		node := func(sha string) map[string]any {
			return map[string]any{"__typename": "Commit", "oid": sha, "checkSuites": map[string]any{
				"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{map[string]any{"id": "fixture-suite-" + sha, "commit": map[string]string{"oid": sha}, "app": map[string]int{"databaseId": 10}}},
			}}
		}
		body = map[string]any{"data": map[string]any{"repository": map[string]any{"nameWithOwner": t.repository, "c0": node(t.heads[0]), "c1": node(t.heads[1])}}}
	} else {
		var head string
		for _, sha := range t.heads {
			if r.Method == http.MethodGet && r.URL.Path == "/repos/"+t.repository+"/commits/"+sha+"/check-suites" {
				head = sha
				break
			}
		}
		if head == "" {
			return nil, errors.New("unsupported fixture request")
		}
		total := 1
		if t.movement && t.calls > 3 && head == t.heads[0] {
			total = 2
		}
		body = map[string]any{"total_count": total, "check_suites": []any{map[string]any{"id": 20, "head_sha": head, "app": map[string]int{"id": 10}}}}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data))}, nil
}
