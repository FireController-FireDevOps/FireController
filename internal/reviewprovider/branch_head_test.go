package reviewprovider

import (
	"fmt"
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
		if r.Method != http.MethodGet || r.URL.Path != "/repos/owner/repo" || r.Header.Get("If-None-Match") != "" {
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

func TestBranchHeadChecksExactNameAndCanonicalSHA(t *testing.T) {
	valid := strings.Repeat("a", 40)
	for _, tc := range []struct{ name, branch, sha string }{
		{"slash", "release/main", valid}, {"mismatch", "other", valid},
		{"uppercase", "release/main", strings.ToUpper(valid)}, {"short", "release/main", valid[:8]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.EscapedPath() != "/repos/owner/repo/branches/release%2Fmain" {
					t.Error("branch path", r.URL.EscapedPath())
				}
				fmt.Fprintf(w, `{"name":%q,"commit":{"sha":%q}}`, tc.branch, tc.sha)
			}))
			defer service.Close()
			got, err := testGitHub(service, "").BranchHead(t.Context(), "owner/repo", "release/main")
			if tc.name == "slash" {
				if err != nil || got != valid {
					t.Fatal(got, err)
				}
			} else if err == nil || got != "" {
				t.Fatal(got, err)
			}
		})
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
