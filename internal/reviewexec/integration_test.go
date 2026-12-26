package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// seedOpenPull records an open PR in the project's current review snapshot.
func seedOpenPull(t *testing.T, f *attemptFixture, project string, pull int64, head, base string) {
	t.Helper()
	snapshot := fmt.Sprintf("review_snapshot_integration_%d_%s", pull, head[:6])
	for _, stmt := range []string{
		`DELETE FROM review_current_pulls WHERE project_id=?1 AND number=?2`,
		`INSERT INTO review_snapshots(project_id,snapshot_id,revision,repository_id,source,observed_at,recorded_at,payload_sha256) VALUES(?1,?5,(SELECT coalesce(max(revision),0)+1 FROM review_snapshots WHERE project_id=?1),1,'native-executor','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','` + strings.Repeat("a", 64) + `')`,
		`UPDATE review_pull_memberships SET end_revision=(SELECT revision FROM review_snapshots WHERE project_id=?1 AND snapshot_id=?5) WHERE project_id=?1 AND number=?2 AND end_revision IS NULL`,
		`INSERT INTO review_pull_versions(project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,recent_runs_json,latest_attempts_json) VALUES(?1,?2,(SELECT revision FROM review_snapshots WHERE project_id=?1 AND snapshot_id=?5),'Stacked','open',?3,?4,'` + strings.Repeat("b", 40) + `','success','mergeable',1,0,0,'[]','[]')`,
		`INSERT INTO review_pull_memberships(project_id,number,start_revision,end_revision,version_revision,position) SELECT ?1,?2,revision,NULL,revision,?2 FROM review_snapshots WHERE project_id=?1 AND snapshot_id=?5`,
		`INSERT INTO review_current_pulls(project_id,number,start_revision,position) SELECT ?1,?2,revision,?2 FROM review_snapshots WHERE project_id=?1 AND snapshot_id=?5`,
	} {
		if _, err := f.store.DB().Exec(stmt, project, pull, head, base, snapshot); err != nil {
			t.Fatal(stmt, err)
		}
	}
}

// A queued PR head the integration branch lacks is merged into it; a head
// already there, a PR into that branch and a project without the setting are
// left alone. A conflict reaches the owner and is retried only once the
// branch moves; a new PR head clears it.
func TestIntegrationMergesMissingHeadsAndReportsConflicts(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	admissionSQL(t, f, `UPDATE projects SET github_repository_id=1 WHERE id=?`, attemptProject)
	t.Cleanup(func() {
		restacks.mu.Lock()
		clear(restacks.last)
		clear(integrations.last)
		clear(restacks.push)
		restacks.mu.Unlock()
	})
	stacked, other := strings.Repeat("a", 40), strings.Repeat("c", 40)
	seedOpenPull(t, f, attemptProject, 2, stacked, "main")
	seedOpenPull(t, f, attemptProject, 4, other, "develop")
	mux := http.NewServeMux()
	opvars.Register(mux, f.store)
	set := func(key, value string, revision int) {
		t.Helper()
		body := fmt.Sprintf(`{"scope":"project","value":%q,"expected_revision":%d}`, value, revision)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+attemptProject+"/settings/"+key, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.admin)
		req.Header.Set("Idempotency-Key", fmt.Sprintf("integration-%s-%d", key, revision))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("set %s %s: %d %s", key, value, w.Code, w.Body.String())
		}
	}
	var tried []IntegrationTarget
	result := IntegrationOutcome{Outcome: "conflict", Tip: strings.Repeat("d", 40), Conflicts: []string{"go.mod"}}
	f.e.SetRestacker("test-capability", func(context.Context, RestackTarget) (RestackOutcome, error) { return RestackOutcome{}, nil })
	f.e.SetRestackPermission("test-capability", func(context.Context, int64) (bool, error) { return true, nil })
	f.e.SetIntegrator("test-capability", func(_ context.Context, target IntegrationTarget) (IntegrationOutcome, error) {
		tried = append(tried, target)
		if target.UnchangedTip != "" && target.UnchangedTip == result.Tip {
			return IntegrationOutcome{Outcome: "unchanged", Tip: result.Tip}, nil
		}
		return result, nil
	})
	blocked := func() []BlockedPull {
		t.Helper()
		var out []BlockedPull
		if err := readOnly(t.Context(), f.e.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			out, err = BlockedPulls(ctx, tx, time.Now().Add(-time.Hour))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	set(settingsmodel.AutoRestack, "on", 0)
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 0 {
		t.Fatal("integrated without an integration branch", tried)
	}
	set(settingsmodel.IntegrationReport, "contains-head.yml", 0)
	set(settingsmodel.IntegrationBranch, "develop", 0)
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 1 || tried[0].PullNumber != 2 || tried[0].Head != stacked || tried[0].Branch != "develop" || tried[0].RepositoryID != 1 || tried[0].ReportWorkflow != "contains-head.yml" {
		t.Fatal("integration target", tried)
	}
	got := blocked()
	if len(got) != 1 || got[0].PullNumber != 2 || got[0].Reason != "integration_blocked" || !strings.Contains(got[0].RestackConflict, "conflicts in go.mod") {
		t.Fatal("a conflict must reach the owner", got)
	}
	if got[0].Recipient != "" {
		t.Fatal("no coordinator: only the review owner hears", got[0].Recipient)
	}
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?,'coordinating-worker','Coordinating')`, attemptProject)
	admissionSQL(t, f, `INSERT INTO project_roles VALUES(?,'coordinator','coordinating-worker',1,'principal','2026-12-19T07:00:00Z')`, attemptProject)
	if got = blocked(); len(got) != 1 || got[0].Recipient != "coordinating-worker" {
		t.Fatal("the coordinator hears about integration conflicts", got)
	}
	admissionSQL(t, f, `DELETE FROM project_roles WHERE project_id=? AND role='coordinator'`, attemptProject)
	queue := storedConfigurationQueue(t, f.store.DB(), attemptProject)
	setConfiguredQueue(t, f, attemptProject, []int64{4})
	if got := blocked(); len(got) != 0 {
		t.Fatal("unenrolled PR still blocks", got)
	}
	setConfiguredQueue(t, f, attemptProject, queue)
	admissionSQL(t, f, `UPDATE review_pull_versions SET base_ref='develop' WHERE project_id=? AND number=2`, attemptProject)
	if got := blocked(); len(got) != 0 {
		t.Fatal("PR retargeted to the integration branch still blocks", got)
	}
	admissionSQL(t, f, `UPDATE review_pull_versions SET base_ref='main' WHERE project_id=? AND number=2`, attemptProject)
	// Same tip: asked again, the integrator reports nothing new and the
	// notice stays.
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 2 || tried[1].UnchangedTip != result.Tip || tried[1].ReportWorkflow != "" || len(blocked()) != 1 {
		t.Fatal("an unchanged tip was retried or cleared the notice", tried, blocked())
	}
	// The branch moved and now contains the head (resolved by hand).
	result = IntegrationOutcome{Outcome: "contained", Tip: strings.Repeat("e", 40)}
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 3 || len(blocked()) != 0 {
		t.Fatal("a resolved conflict kept blocking", blocked())
	}
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 3 {
		t.Fatal("a contained head was tried again")
	}
	// A new head is integrated; the old head's conflict never outlives it.
	result = IntegrationOutcome{Outcome: "conflict", Tip: strings.Repeat("f", 40), Conflicts: []string{"a.go"}}
	moved := strings.Repeat("9", 40)
	seedOpenPull(t, f, attemptProject, 2, moved, "main")
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 4 || tried[3].Head != moved || tried[3].ReportWorkflow == "" || len(blocked()) != 1 {
		t.Fatal("new head", tried, blocked())
	}
	seedOpenPull(t, f, attemptProject, 2, strings.Repeat("8", 40), "main")
	result = IntegrationOutcome{Outcome: "pushed", NewTip: strings.Repeat("7", 40)}
	f.e.restackPass(t.Context(), io.Discard)
	if got := blocked(); len(got) != 0 {
		t.Fatal("a superseded head's conflict still blocks", got)
	}
	// A stacked head whose parent the branch lacks waits quietly: no notice,
	// and it is looked at again on the short CI-pending schedule.
	seedOpenPull(t, f, attemptProject, 2, strings.Repeat("5", 40), "main")
	result = IntegrationOutcome{Outcome: "parent_pending", Tip: strings.Repeat("7", 40)}
	before := len(tried)
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != before+1 || len(blocked()) != 0 {
		t.Fatal("parent_pending", tried, blocked())
	}
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != before+1 {
		t.Fatal("a parent_pending head was retried before the short retry")
	}
	// The same head on a new branch needs a new attempt. A conflict
	// on that branch must not be reported against the previous one.
	set(settingsmodel.IntegrationBranch, "next", 1)
	result = IntegrationOutcome{Outcome: "conflict", Tip: strings.Repeat("d", 40)}
	tried = nil
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 2 || tried[0].Branch != "next" || tried[0].ReportWorkflow == "" || len(blocked()) != 2 {
		t.Fatal("new branch inherited old decisions", tried, blocked())
	}
	set(settingsmodel.IntegrationBranch, "develop", 2)
	if len(blocked()) != 0 {
		t.Fatal("old branch conflict remained", blocked())
	}
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 3 || tried[2].UnchangedTip != "" || tried[2].ReportWorkflow == "" {
		t.Fatal("old conflict suppressed the new branch", tried)
	}
	// Auto-restack off stops integration too.
	set(settingsmodel.AutoRestack, "off", 1)
	seedOpenPull(t, f, attemptProject, 2, strings.Repeat("6", 40), "main")
	before = len(tried)
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != before {
		t.Fatal("integrated with auto-restack off")
	}
}

func TestIntegrationReportSettingNeedsAWorkflowFile(t *testing.T) {
	desc, ok := settingsmodel.Lookup(settingsmodel.IntegrationReport)
	if !ok {
		t.Fatal("setting not registered")
	}
	for value, want := range map[string]bool{"": true, "contains-head.yml": true, "a.yaml": true, "x": false, ".github/workflows/a.yml": false, "../a.yml": false} {
		if desc.ValidValue(value) != want {
			t.Errorf("ValidValue(%q) = %v", value, !want)
		}
	}
}

func TestIntegrationBranchSettingNeedsABranchName(t *testing.T) {
	desc, ok := settingsmodel.Lookup(settingsmodel.IntegrationBranch)
	if !ok {
		t.Fatal("setting not registered")
	}
	for value, want := range map[string]bool{"": true, "develop": true, "release/1.0": true, "refs/heads/develop": false, "a..b": false, "has space": false} {
		if desc.ValidValue(value) != want {
			t.Errorf("ValidValue(%q) = %v", value, !want)
		}
	}
}

// Only a head whose own latest Actions runs all passed is integrated.
func TestIntegrationHeadCI(t *testing.T) {
	at := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)
	run := func(id, workflow int64, event, status, conclusion string, minute int) reviewprovider.ActionsHeadRun {
		return reviewprovider.ActionsHeadRun{ID: id, WorkflowID: workflow, Event: event, Status: status, Conclusion: conclusion, CreatedAt: at.Add(time.Duration(minute) * time.Minute)}
	}
	for _, tc := range []struct {
		name string
		runs []reviewprovider.ActionsHeadRun
		want string
	}{
		{"no runs yet", nil, "pending"},
		{"all passed", []reviewprovider.ActionsHeadRun{run(1, 1, "pull_request", "completed", "success", 0), run(2, 2, "pull_request", "completed", "skipped", 0)}, "green"},
		{"one still running", []reviewprovider.ActionsHeadRun{run(1, 1, "pull_request", "completed", "success", 0), run(2, 2, "pull_request", "queued", "", 0)}, "pending"},
		{"one failed while another runs", []reviewprovider.ActionsHeadRun{run(1, 1, "pull_request", "completed", "failure", 0), run(2, 2, "pull_request", "in_progress", "", 0)}, "failed"},
		{"cancelled is not green", []reviewprovider.ActionsHeadRun{run(1, 1, "pull_request", "completed", "cancelled", 0)}, "failed"},
		{"newer run replaces a failed one", []reviewprovider.ActionsHeadRun{run(1, 1, "pull_request", "completed", "failure", 0), run(2, 1, "pull_request", "completed", "success", 5)}, "green"},
		{"each event counts", []reviewprovider.ActionsHeadRun{run(1, 1, "pull_request", "completed", "success", 5), run(2, 1, "push", "completed", "failure", 0)}, "failed"},
	} {
		if got := IntegrationHeadCI(tc.runs); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestIntegrationQueueMembershipAtSelectionAndPush(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	admissionSQL(t, f, `UPDATE projects SET github_repository_id=1 WHERE id=?`, attemptProject)
	setFullCISetting(t, f, settingsmodel.AutoRestack, "on")
	setFullCISetting(t, f, settingsmodel.IntegrationBranch, "develop")
	t.Cleanup(func() {
		restacks.mu.Lock()
		defer restacks.mu.Unlock()
		clear(restacks.push)
		clear(integrations.last)
	})
	for _, n := range []int64{2, 3, 4} {
		seedOpenPull(t, f, attemptProject, n, fmt.Sprintf("%040d", n), "main")
	}
	// Only 2 and 4 are queued. Drop 4 during preparation.
	f.e.SetRestackPermission("test-capability", func(context.Context, int64) (bool, error) { return true, nil })
	f.e.SetRestacker("test-capability", func(context.Context, RestackTarget) (RestackOutcome, error) { return RestackOutcome{}, nil })
	var tried, pushed []int64
	f.e.SetIntegrator("test-capability", func(ctx context.Context, target IntegrationTarget) (IntegrationOutcome, error) {
		tried = append(tried, target.PullNumber)
		if target.PullNumber == 4 {
			setConfiguredQueue(t, f, attemptProject, []int64{2})
		}
		if !target.BeforePush(ctx) {
			return IntegrationOutcome{Outcome: "disabled"}, nil
		}
		pushed = append(pushed, target.PullNumber)
		return IntegrationOutcome{Outcome: "pushed"}, nil
	})
	f.e.restackPass(t.Context(), io.Discard)
	if !slices.Equal(tried, []int64{2, 4}) || !slices.Equal(pushed, []int64{2}) {
		t.Fatalf("tried %v, pushed %v", tried, pushed)
	}
}

func TestIntegrationQueueRotatesPastTwoHundredOpenPulls(t *testing.T) {
	f := queueEnrollmentFixture(t)
	var queue []int64
	for n := int64(1); n <= 201; n++ {
		queue = append(queue, n)
	}
	// Publish the full queue without also granting 402 new review plans.
	// The scan only needs the current pulls and their positions.
	seedLegacyExecutionConfiguration(t, f, attemptProject, "integration-queue", enrollmentConfiguration(0, queue, []string{"cli", "hosted"}))
	configureQueue(t, f, 1, queue...)
	admissionSQL(t, f, `UPDATE review_pull_versions SET state='open',base_ref='main',head_sha=printf('%040d',number) WHERE project_id=?`, attemptProject)
	t.Cleanup(func() { restacks.mu.Lock(); defer restacks.mu.Unlock(); delete(integrations.next, attemptProject) })
	for i, want := range []int{200, 1, 200} {
		if err := readOnly(t.Context(), f.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
			got, err := integrationPulls(ctx, tx, attemptProject, "develop", queue)
			if err != nil {
				return err
			}
			if len(got) != want || i == 1 && got[0].number != 201 || i == 2 && got[0].number != 1 {
				t.Fatalf("page %d: %d rows, want %d in queue order", i, len(got), want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIntegrationRechecksSkippedHead(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	setFullCISetting(t, f, settingsmodel.IntegrationBranch, "develop")
	setFullCISetting(t, f, settingsmodel.IntegrationReport, "report.yml")
	head := strings.Repeat("8", 40)
	seedOpenPull(t, f, attemptProject, 2, head, "main")
	t.Cleanup(func() { restacks.mu.Lock(); defer restacks.mu.Unlock(); clear(integrations.last) })
	f.e.recordIntegration(integrationCandidate{target: IntegrationTarget{ProjectID: attemptProject, PullNumber: 2, Head: head, Branch: "develop"}}, IntegrationOutcome{Outcome: "skipped"})
	if err := readOnly(t.Context(), f.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
		for _, delay := range []time.Duration{0, integrationRetryAfter} {
			due, err := integrationCandidates(ctx, tx, attemptProject, 1, "test-capability", []int64{2}, time.Now().Add(delay))
			if err != nil {
				return err
			}
			if delay == 0 && len(due) != 0 || delay > 0 && (len(due) != 1 || due[0].target.ReportWorkflow != "report.yml") {
				t.Fatalf("after %v: %+v", delay, due)
			}
			if delay == 0 {
				continue
			}
			for _, outcome := range []string{"ci_pending", "skipped", "ci_pending", "failed"} {
				f.e.recordIntegration(due[0], IntegrationOutcome{Outcome: outcome})
				due, err = integrationCandidates(ctx, tx, attemptProject, 1, "test-capability", []int64{2}, time.Now().Add(delay))
				if err != nil {
					return err
				}
				if len(due) != 1 || due[0].target.ReportWorkflow != "" {
					t.Fatalf("after %s: %+v", outcome, due)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
