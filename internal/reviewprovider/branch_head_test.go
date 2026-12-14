package reviewprovider

import (
	"io"
	"net/http"
	"net/http/httptest"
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
	g := &GitHub{baseURL: service.URL, httpClient: service.Client()}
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
