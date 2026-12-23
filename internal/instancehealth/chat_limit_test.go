package instancehealth_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// Every CodeRabbit chat limit reaches the phone once for its account, whatever
// the number of PRs, checks or restarts, and clears by itself once it is over
// (Ben, 23 Dec 2026).
func TestChatLimitAlertsOncePerHitAndClears(t *testing.T) {
	f := setup(t)
	start := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	now := start
	for _, project := range []string{f.home, f.other} {
		if err := seedExecutionConfig(t.Context(), f.store.DB(), project); err != nil {
			t.Fatal(err)
		}
	}
	worker := f.create("/api/v1/projects/"+f.home+"/workers", map[string]any{"name": "Reviewer"})
	elsewhere := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Reviewer"})
	hits := 0
	hit := func(project, account string, met time.Time, wait time.Duration) {
		t.Helper()
		hits++
		id, reviewer := fmt.Sprintf("chat-%d", hits), worker
		if project == f.other {
			reviewer = elsewhere
		}
		at := met.Format(time.RFC3339Nano)
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO review_operations (id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision) VALUES (?,?,'',?,1,?,'hosted',?,'queued',1,'','',?,?,'',1)`,
				[]any{"op-" + id, project, reviewer, 40 + hits, strings.Repeat("a", 40), at, at}},
			{`INSERT INTO review_execution_attempts(id,operation_id,project_id,provider,account,state,revision,anchor_json,intent,external_id) VALUES(?,?,?,'coderabbit',?,'held',2,'null','','')`,
				[]any{id, "op-" + id, project, account}},
			{`INSERT INTO review_hosted_preflight(attempt_id,project_id,body_json) VALUES(?,?,json_object('input',json_object('observation',json_object('State','cooldown_observed','Reason',?,'ResponseCreatedAt',?,'RetryNotBefore',?))))`,
				[]any{id, project, reviewprovider.HostedChatCooldownReason, at, met.Add(wait).Format(time.RFC3339Nano)}},
		} {
			if _, err := f.store.DB().Exec(statement.sql, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	var pushed []string
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if title := r.Header.Get("Title"); strings.Contains(title, "chat_limit") {
			pushed = append(pushed, title+"|"+r.Header.Get("Priority"))
		}
	}))
	defer receiver.Close()
	// Every check runs on a new monitor, as after a restart.
	check := func(at time.Duration, open int, wantPushed ...string) {
		t.Helper()
		now, pushed = start.Add(at), nil
		m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{}, nil
		}, Pusher: instancehealth.NewPusher(receiver.URL, receiver.Client()), Now: func() time.Time { return now }})
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		count := 0
		for name, issue := range issues(t, f.store) {
			if issue.Kind == "coderabbit_chat_limit" && strings.HasSuffix(name, "/open") {
				count++
				if issue.Severity != "critical" {
					t.Fatal("alert cannot reach the phone", issue)
				}
			}
		}
		slices.Sort(pushed)
		if count != open || !slices.Equal(pushed, wantPushed) {
			t.Fatalf("after %s: %d open, pushed %q; want %d, %q", at, count, pushed, open, wantPushed)
		}
	}
	const opened, cleared = "FireController critical: coderabbit_chat_limit:", "FireController cleared: coderabbit_chat_limit:"

	check(0, 0)
	hit(f.home, "one", start.Add(time.Minute), 19*time.Minute)
	hit(f.other, "one", start.Add(2*time.Minute), 23*time.Minute) // the same limit, met by another project
	first := "one 2026-12-23T05:01:00Z"
	check(5*time.Minute, 1, opened+first+"|urgent")
	var detail string
	if err := f.store.DB().QueryRow(`SELECT detail FROM instance_health_issues WHERE kind='coderabbit_chat_limit'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Home #41 at 05:01 UTC", "account one waits until 05:25 UTC", "by itself"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail %q lacks %q", detail, want)
		}
	}
	check(10*time.Minute, 1)
	check(24*time.Minute, 1)
	check(25*time.Minute, 0, cleared+first+"|default")
	check(30*time.Minute, 0)

	// The retry meets the limit again, and another account meets its own: each
	// is a new alert, also when it is over before the next check.
	hit(f.home, "one", start.Add(31*time.Minute), 2*time.Minute)
	hit(f.home, "two", start.Add(32*time.Minute), 20*time.Minute)
	second, other := "one 2026-12-23T05:31:00Z", "two 2026-12-23T05:32:00Z"
	check(35*time.Minute, 2, opened+second+"|urgent", opened+other+"|urgent")
	check(40*time.Minute, 1, cleared+second+"|default")
	check(55*time.Minute, 0, cleared+other+"|default")
	check(3*time.Hour, 0)
}
