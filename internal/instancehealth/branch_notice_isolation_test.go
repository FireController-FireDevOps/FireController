package instancehealth_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestScheduledBranchNoticeFailureDoesNotBlockBackupInboxOrPush(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}

	provider := &branchFixture{head: strings.Repeat("a", 40), red: true}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	var pushed atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Title"), "backup_local") {
			pushed.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	m := instancehealth.New(f.store, instancehealth.Config{
		Now:     func() time.Time { return now },
		DataDir: filepath.Join(f.dir, "no-disk-sample"), CgroupDir: filepath.Join(f.dir, "no-cgroup-sample"),
		LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{Configured: true, State: "held", Interval: time.Hour, Timeout: time.Minute}, nil
		},
		Pusher: instancehealth.NewPusher(receiver.URL, receiver.Client()),
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader {
			if pushed.Load() != 1 {
				t.Error("remote polling started before unrelated critical push")
			}
			var notified string
			if err := f.store.DB().QueryRow(`SELECT notified_at FROM instance_health_issues WHERE kind='backup_local'`).Scan(&notified); err != nil || notified == "" {
				t.Errorf("remote polling started before unrelated Inbox delivery: %v", err)
			}
			return provider
		},
	})
	// Establish a real unrelated warning without an operator inbox configured.
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	prior := issues(t, f.store)["backup_local/open"]
	if prior.ID == "" || prior.Severity != "warning" || prior.NotifiedAt != "" {
		t.Fatalf("expected unnotified local backup warning: %+v", prior)
	}
	healthSettings := "/api/v1/projects/" + f.home + "/health/settings"
	if w := f.do(http.MethodPut, healthSettings, f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator},
	}); w.Code != http.StatusOK {
		t.Fatalf("replace roster: %d", w.Code)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.observer); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`CREATE TRIGGER test_refuse_branch_notice BEFORE INSERT ON inbox_messages
		WHEN NEW.body LIKE 'Branch develop is red at %'
		BEGIN SELECT RAISE(ABORT, 'fixture branch notice refused'); END`); err != nil {
		t.Fatal(err)
	}
	beforeOperator, beforeContact := len(pending(t, f.store, f.operator)), len(pending(t, f.store, f.observer))
	now = now.Add(25 * time.Hour)
	if err := m.Check(t.Context()); !errors.Is(err, instancehealth.ErrBranchContactDelivery) || !strings.Contains(err.Error(), "fixture branch notice refused") {
		t.Fatalf("Check did not report the injected branch contact failure: %v", err)
	}
	retained := issues(t, f.store)
	backup := retained["backup_local/open"]
	if backup.ID != prior.ID || backup.Severity != "critical" || backup.NotifiedAt == "" || backup.LastPushAt == "" || pushed.Load() != 1 {
		t.Fatalf("failed branch notice blocked unrelated state or notification: backup=%+v pushes=%d", backup, pushed.Load())
	}
	got := pending(t, f.store, f.operator)
	if len(got) != beforeOperator+2 {
		t.Fatalf("scheduled operator inbox did not preserve both openings: %v", got)
	}
	var backupOpenings, branchOpenings int
	for _, message := range got[beforeOperator:] {
		if strings.Contains(message, "backup_local") {
			backupOpenings++
		}
		if strings.HasPrefix(message, "FireController health issue opened: [warning] branch_ci_failed:") {
			branchOpenings++
		}
	}
	if backupOpenings != 1 || branchOpenings != 1 {
		t.Fatalf("wanted one backup and one branch opening: %v", got)
	}
	hasBranch := false
	for _, issue := range retained {
		hasBranch = hasBranch || issue.Kind == "branch_ci_failed" && issue.State == "open"
	}
	if !hasBranch || len(pending(t, f.store, f.observer)) != beforeContact {
		t.Fatal("contact failure must keep the observed health issue without committing a contact notice")
	}
	if _, err := f.store.DB().Exec("DROP TRIGGER test_refuse_branch_notice"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	contact := pending(t, f.store, f.observer)
	if len(contact) != beforeContact+1 || !strings.Contains(contact[len(contact)-1], "Branch develop is red") {
		t.Fatalf("next eligible check should deliver one recovered branch notice: %v", contact)
	}
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := pending(t, f.store, f.observer); len(got) != len(contact) {
		t.Fatalf("second check duplicated the recovered notice: %v", got)
	}
}
