package cli_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestCoordinatorJobHandoffCommands(t *testing.T) {
	f := setupServiceFixture(t)
	project := f.project(t, "cli-job-handoff")
	worker := f.worker(t, project, "Builder")
	job := f.call(t, "POST", "/api/v1/projects/"+project+"/jobs", f.admin, worker, map[string]any{"title": "Coordinator fixture", "brief": "Retained brief"})["id"].(string)
	service := httptest.NewServer(f.handler)
	defer service.Close()
	profiles := mutationProfiles(t, f, service.URL, map[string][2]string{"builder": {project, worker}})
	run := func(out any, args ...string) {
		t.Helper()
		code, body, stderr := mutationInvoke(t, profiles, "builder", args...)
		if code != cli.ExitSuccess || stderr != "" {
			t.Fatalf("%d %s", code, stderr)
		}
		if err := json.Unmarshal([]byte(body), out); err != nil {
			t.Fatal(err)
		}
	}
	var receipt client.JobReceipt
	run(&receipt, "jobs", "update", job, "--expect-revision", "1", "--key", "add-wait", "--add-blocker", `{"kind":"text","text":"Review scope"}`)
	var waits client.JobWaitView
	run(&waits, "jobs", "read", job, "--include-blockers")
	if waits.Revision != 2 || waits.Status != "blocked" || len(waits.Blockers) != 1 {
		t.Fatal(waits)
	}
	run(&receipt, "jobs", "update", job, "--expect-revision", "2", "--key", "clear-wait", "--clear-blocker", waits.Blockers[0].ID, "--clear-reason", "Reviewed scope")
	var history client.JobHistoryEntry
	run(&history, "jobs", "history", job, "--revision", "2")
	if history.Revision != 2 || history.State.Status != "blocked" || history.State.Brief != "Retained brief" {
		t.Fatal(history)
	}
	var checklist client.ChecklistReceipt
	run(&checklist, "jobs", "checklist-set", job, "--expect-revision", "3", "--expect-checklist-revision", "0", "--key", "initial-plan", "--items", `[{"id":"-review","text":"Compare scope","done":false}]`)
	run(&checklist, "jobs", "checklist-item", "--expect-checklist-revision", "1", "--key", "finish-check", "--done", "true", "--", job, "-review")
	if checklist.Revision != 2 || checklist.JobRevision != 3 {
		t.Fatal(checklist)
	}
}

func TestCoordinatorJobHelpIsAvailableWithoutProfile(t *testing.T) {
	for _, command := range []string{"read", "history", "checklist-item", "summary", "summary-set"} {
		code, body, stderr := mutationInvoke(t, "missing-job-help-profile", "builder", "jobs", command, "--help")
		var response map[string]any
		if code != cli.ExitSuccess || stderr != "" || json.Unmarshal([]byte(body), &response) != nil || response["documentation"] == nil {
			t.Fatalf("%s: %d %s %s", command, code, body, stderr)
		}
	}
}
