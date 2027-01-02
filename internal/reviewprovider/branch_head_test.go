package reviewprovider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBranchRepositoryReadsIndependentLiveIdentity(t *testing.T) {
	var requests atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/repos/owner/repo" {
			t.Errorf("expected an independent repository identity read, got %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("ETag", `"repository-metadata"`)
		_, _ = io.WriteString(w, `{"id":101,"full_name":"Owner/Repo","default_branch":"main"}`)
	}))
	defer service.Close()
	g := testGitHub(service, "branch-identity-test-token")
	for range 2 {
		got, err := g.BranchRepository(t.Context(), "owner/repo")
		if err != nil || got.ID != 101 || got.FullName != "Owner/Repo" {
			t.Fatalf("repository identity = %+v, %v", got, err)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("repository identities read %d times, want 2", got)
	}
}

func TestBranchRepositoryRefusesUnusableIdentity(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{200, `{"id":101,"full_name":"owner/other","default_branch":"main"}`},
		{503, `{}`}, {200, `{`},
	} {
		service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		got, err := testGitHub(service, "").BranchRepository(t.Context(), "owner/repo")
		service.Close()
		if err == nil || got != (Repository{}) {
			t.Fatal(got, err)
		}
	}
}

func TestCIStatusesRetainsStatusOnlyExactHeadContract(t *testing.T) {
	for _, tc := range []struct {
		name, login, creatorType string
	}{
		{"human", "fixture-user", "User"},
		{"app bot", "fixture-app[bot]", "Bot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := ciStatusFixture(1)
			row["creator"] = map[string]any{"login": tc.login, "type": tc.creatorType}
			g, calls := ciFixtureServer(t, `{"total_count":0,"check_runs":[]}`, ciJSON([]map[string]any{row}))
			got, err := g.CIStatuses(t.Context(), "owner/repo", ciHead)
			if err != nil || got.HeadSHA != ciHead || got.Repository != "owner/repo" || got.ObservedAt.IsZero() || got.Checks != nil || len(got.Statuses) != 1 || got.Statuses[0].ID != 1 || got.Statuses[0].AppID != 0 || calls.Load() != 1 {
				t.Fatal("status-only read changed", got, err, calls.Load())
			}
			if _, err := g.CIStatuses(t.Context(), "owner/repo", strings.ToUpper(ciHead)); err == nil || calls.Load() != 1 {
				t.Fatal("invalid selector performed provider I/O", err, calls.Load())
			}
		})
	}
}

func TestBranchRepositoryDiscardsCanceledDecodedResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	g := &GitHub{baseURL: "https://api.github.com", httpClient: &http.Client{
		Transport: actionsRoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header),
				Body: cancelAfterReadBody{strings.NewReader(`{"id":101,"full_name":"Owner/Repo","default_branch":"main"}`), cancel}}, nil
		}),
	}}
	got, err := g.BranchRepository(ctx, "owner/repo")
	if got != (Repository{}) || !errors.Is(err, context.Canceled) {
		t.Fatalf("repository identity after cancellation: %+v %v", got, err)
	}
}

func TestBranchHeadRefusesAnAnswerAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g := &GitHub{baseURL: "http://127.0.0.1:1", httpClient: &http.Client{Transport: actionsRoundTrip(func(r *http.Request) (*http.Response, error) {
		body := `{"name":"main","commit":{"sha":"` + strings.Repeat("a", 40) + `"}}`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: cancelAfterReadBody{strings.NewReader(body), cancel}, Request: r}, nil
	})}}
	if sha, err := g.BranchHead(ctx, "owner/repo", "main"); sha != "" || err == nil {
		t.Fatalf("got %q, %v", sha, err)
	}
}
