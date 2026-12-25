package instancehealth_test

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestMonitorBackupReminderUsesReconciledAgeSeverity(t *testing.T) {
	for _, tc := range []struct {
		retry, issueState, severity string
		reminders                   int
	}{
		{"running", "open", "critical", 1},
		{"healthy", "resolved", "warning", 0},
	} {
		t.Run(tc.retry, func(t *testing.T) {
			f := setup(t)
			if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator}}); w.Code != http.StatusOK {
				t.Fatal("settings", w.Code, w.Body.String())
			}
			now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
			state := "held"
			m := instancehealth.New(f.store, instancehealth.Config{
				DataDir:   filepath.Join(f.dir, "unavailable-disk-sample"),
				CgroupDir: filepath.Join(f.dir, "unavailable-cgroup-sample"),
				Now:       func() time.Time { return now },
				LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
					record := backuphealth.LocalRecord{Configured: true, State: state, Interval: time.Hour, Timeout: time.Minute}
					switch state {
					case "running":
						record.LastAttemptAt, record.AttemptInstance = now.Format(time.RFC3339Nano), f.store.InstanceID()
					case "healthy":
						record.LastSnapshotAt, record.SuccessInstance = now.Format(time.RFC3339Nano), f.store.InstanceID()
					}
					return record, nil
				},
			})
			if err := m.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			if issue := issues(t, f.store)["backup_local/open"]; issue.Severity != "warning" || issue.NotifiedAt == "" {
				t.Fatalf("want one initial backup warning: %+v", issue)
			}
			now = now.Add(24 * time.Hour)
			// A normal startup report must not consume another detector's
			// reminder before the monitor refreshes that detector's severity.
			if _, err := instancehealth.RecordBoot(t.Context(), f.store, now.Add(-time.Minute), instancehealth.BootServing); err != nil {
				t.Fatal(err)
			}
			boot, err := instancehealth.RecordBoot(t.Context(), f.store, now, instancehealth.BootServing)
			if err != nil {
				t.Fatal(err)
			}
			if err = boot.ReportPrevious(t.Context()); err != nil {
				t.Fatal(err)
			}
			if issue := issues(t, f.store)["backup_local/open"]; issue.Reminders != 0 {
				t.Fatalf("boot selected another detector's reminder: %+v", issue)
			}
			state = tc.retry
			if err := m.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			issue := issues(t, f.store)["backup_local/"+tc.issueState]
			if issue.Severity != tc.severity || issue.Reminders != tc.reminders {
				t.Fatalf("want %s backup with %d reminders: %+v", tc.severity, tc.reminders, issue)
			}
			var found int
			for _, notice := range pending(t, f.store, f.operator) {
				if strings.Contains(notice, "reminder 1 of") && strings.Contains(notice, "backup_local") {
					found++
					if !strings.Contains(notice, "[critical] backup_local") {
						t.Fatal("backup reminder does not match retained severity")
					}
				}
			}
			if found != tc.reminders {
				t.Fatalf("got %d backup reminders, want %d", found, tc.reminders)
			}
			if tc.retry == "running" {
				now = now.Add(-time.Hour)
				state = "held"
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				if got := issues(t, f.store)["backup_local/open"]; got.ID != issue.ID || got.Severity != "critical" {
					t.Fatalf("rollback demoted the same backup episode: %+v", got)
				}
				state = "healthy"
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				state = "held"
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				if got := issues(t, f.store)["backup_local/open"]; got.ID == issue.ID || got.Severity != "warning" {
					t.Fatalf("new episode did not begin at warning: %+v", got)
				}
			}

		})
	}
}
