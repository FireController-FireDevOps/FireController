package cli_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/cli"
	"github.com/benhook1013/FireController/internal/client"
)

func TestWhatChangedCLI(t *testing.T) {
	f := setupServiceFixture(t)
	project := f.project(t, "cli-search")
	worker := f.worker(t, project, "Builder")
	job := f.call(t, "POST", "/api/v1/projects/"+project+"/jobs", f.admin, worker, map[string]any{"title": "Echidna search"})["id"].(string)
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
	invoke("jobs", "update", job, "--expect-revision", "2", "--key", "clear", "--what-changed=", "--what-changed-detail=", "--expect-summary-revision", "1")
	if json.Unmarshal([]byte(invoke("jobs", "changes")), &changes) != nil || len(changes.Items) != 0 {
		t.Fatal(changes)
	}
}

func TestWhatChangedCLIRejectBeforeProfile(t *testing.T) {
	base := []string{"jobs", "update", "job-one", "--key", "key", "--expect-revision", "1"}
	for _, args := range [][]string{append(append([]string{}, base...), "--what-changed=title"), append(append([]string{}, base...), "--what-changed-detail="), append(append([]string{}, base...), "--expect-summary-revision", "0"), append(append([]string{}, base...), "--what-changed=title", "--what-changed-detail=body", "--expect-summary-revision=-1"), append(append([]string{}, base...), "--what-changed=title", "--what-changed-detail=body", "--expect-summary-revision=9223372036854775807"), {"jobs", "changes", "--days", "31"}} {
		code, out, _ := run(append([]string{"--profile", "absent", "--profiles-file", "/missing/profiles.json"}, args...), nil)
		if code != cli.ExitUsage || out != "" {
			t.Fatalf("invalid command reached profile: %v", args)
		}
	}
	for _, args := range [][]string{{"jobs", "changes", "--help"}} {
		code, out, err := run(args, nil)
		if code != 0 || out == "" || err != "" {
			t.Fatal(args, code, out, err)
		}
	}
}
