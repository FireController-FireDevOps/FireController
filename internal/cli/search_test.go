package cli_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/search"
)

func TestSearchAndWhatChangedCLI(t *testing.T) {
	f := setupServiceFixture(t)
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	project := f.project(t, "cli-search")
	worker := f.worker(t, project, "Builder")
	job := f.call(t, "POST", "/api/v1/projects/"+project+"/jobs", f.admin, worker, map[string]any{"title": "Echidna search"})["id"].(string)
	index := search.New(f.store, t.TempDir())
	index.Register(f.handler.(*http.ServeMux))
	ctx, cancel := context.WithCancel(t.Context())
	done := index.Run(ctx)
	defer func() { cancel(); <-done }()
	service := httptest.NewServer(f.handler)
	defer service.Close()
	profiles := mutationProfiles(t, f, service.URL, map[string][2]string{"builder": {project, worker}})
	invoke := func(args ...string) string {
		t.Helper()
		code, out, err := mutationInvoke(t, profiles, "builder", args...)
		if code != cli.ExitSuccess || err != "" {
			t.Fatalf("CLI %d %s", code, err)
		}
		return out
	}
	update := []string{"jobs", "update", job, "--expect-revision", "1", "--key", "what-changed", "--what-changed", "--profile", "--what-changed-detail", "Literal summary", "--expect-summary-revision", "0"}
	first := invoke(update...)
	if first != invoke(update...) || strings.Contains(first, "Literal summary") {
		t.Fatal("update replay or echo")
	}
	var changes client.JobChanges
	if json.Unmarshal([]byte(invoke("jobs", "changes", "--days", "1")), &changes) != nil || len(changes.Items) != 1 || changes.Items[0].Title != "--profile" || changes.Items[0].Body != "Literal summary" {
		t.Fatal(changes)
	}
	// Verify the CLI keeps the uncertainty flag instead of presenting an
	// old migrated date as exact. Create the controlled historical flag
	// directly here; real migration is covered by the jobs integration test.
	if _, err := f.store.DB().Exec("UPDATE job_change_entries SET at_is_latest_possible_start=1 WHERE job_id=?", job); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal([]byte(invoke("jobs", "changes", "--days", "1")), &changes) != nil || len(changes.Items) != 1 || !changes.Items[0].AtIsLatestPossibleStart {
		t.Fatalf("CLI dropped date certainty: %+v", changes)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, out, _ := mutationInvoke(t, profiles, "builder", "search", "jobs", "echidna", "--limit", "1")
		var got client.SearchResults
		if code == 0 && json.Unmarshal([]byte(out), &got) == nil && len(got.Items) == 1 && got.Items[0].ID == job {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("index result not available")
		}
		time.Sleep(30 * time.Millisecond)
	}
	// Explicit empty CLI cursors have the same first-page semantics as omission.
	for _, args := range [][]string{
		{"search", "jobs", "echidna", "--limit", "1", "--cursor="},
		{"search", "jobs", "echidna", "--limit", "1", "--cursor", ""},
		{"search", "all", "echidna", "--cursor="},
	} {
		var got client.SearchResults
		if json.Unmarshal([]byte(invoke(args...)), &got) != nil || len(got.Items) != 1 || got.Items[0].ID != job || got.Cursor != "" || got.HasMore {
			t.Fatalf("empty cursor did not select the first page: %v, %+v", args, got)
		}
	}
	invoke("jobs", "update", job, "--expect-revision", "2", "--key", "clear", "--what-changed=", "--what-changed-detail=", "--expect-summary-revision", "1")
	if json.Unmarshal([]byte(invoke("jobs", "changes")), &changes) != nil || len(changes.Items) != 0 {
		t.Fatal(changes)
	}
}

func TestSearchAndWhatChangedCLIRejectBeforeProfile(t *testing.T) {
	base := []string{"jobs", "update", "job-one", "--key", "key", "--expect-revision", "1"}
	for _, args := range [][]string{append(append([]string{}, base...), "--what-changed=title"), append(append([]string{}, base...), "--what-changed-detail="), append(append([]string{}, base...), "--expect-summary-revision", "0"), append(append([]string{}, base...), "--what-changed=title", "--what-changed-detail=body", "--expect-summary-revision=-1"), append(append([]string{}, base...), "--what-changed=title", "--what-changed-detail=body", "--expect-summary-revision=9223372036854775807"), {"search", "all", "word", "--cursor", "cursor"}, {"search", "jobs", "word", "--limit", "101"}, {"search", "jobs", "word", "--limit="}, {"search", "jobs", "word", "--cursor"}, {"search", "jobs", "word", "--cursor=", "--cursor="}, {"jobs", "changes", "--days", "31"}} {
		code, out, _ := run(append([]string{"--profile", "absent", "--profiles-file", "/missing/profiles.json"}, args...), nil)
		if code != cli.ExitUsage || out != "" {
			t.Fatalf("invalid command reached profile: %v", args)
		}
	}
	for _, args := range [][]string{{"search", "help"}, {"search", "all", "--help"}, {"help", "search", "findings"}, {"jobs", "changes", "--help"}} {
		code, out, err := run(args, nil)
		if code != 0 || out == "" || err != "" {
			t.Fatal(args, code, out, err)
		}
	}
}
