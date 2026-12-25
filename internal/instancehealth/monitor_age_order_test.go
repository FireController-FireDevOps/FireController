package instancehealth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestBootReportsUncleanPredecessorWithoutCountingLaterWallTimes(t *testing.T) {
	f := setup(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for _, offset := range []time.Duration{-time.Hour, 0, 3 * time.Hour, 5 * time.Hour} {
		if _, err := instancehealth.RecordBoot(t.Context(), f.store, now.Add(offset), instancehealth.BootServing); err != nil {
			t.Fatal(err)
		}
	}
	current, err := instancehealth.RecordBoot(t.Context(), f.store, now, instancehealth.BootServing)
	if err != nil {
		t.Fatal(err)
	}
	if err = current.ReportPrevious(t.Context()); err != nil {
		t.Fatal(err)
	}
	var severity, detail string
	err = f.store.DB().QueryRowContext(t.Context(), "SELECT severity,detail FROM instance_health_issues WHERE kind='unclean_restart' AND state='open'").Scan(&severity, &detail)
	if err != nil || severity != "warning" || !strings.Contains(detail, "2 unclean starts in the last hour") || !strings.Contains(detail, "T15:00:00") {
		t.Fatalf("want row-order predecessor and two wall-time starts: %q, %q (%v)", severity, detail, err)
	}
}

func TestMonitorEscalatesReportedIssueBeforeDueReminder(t *testing.T) {
	for _, mode := range []string{"check", "startup"} {
		t.Run(mode, func(t *testing.T) { checkEscalationBeforeReminder(t, mode == "startup") })
	}
}

func checkEscalationBeforeReminder(t *testing.T, startup bool) {
	t.Helper()
	f := setup(t)
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator}}); w.Code != http.StatusOK {
		t.Fatal("settings", w.Code, w.Body.String())
	}
	path := "/api/v1/projects/" + f.home + "/workers/" + f.observer + "/health-issues/controller_fault"
	w := f.do(http.MethodPut, path, f.admin, f.observer, map[string]string{"state": "open", "detail": "An ordinary reported fault."})
	var report instancehealth.ReportResult
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &report) != nil || report.Issue == nil || report.Issue.Severity != "warning" {
		t.Fatal("report", w.Code, w.Body.String())
	}
	start, err := time.Parse(time.RFC3339Nano, report.Issue.FirstSeenAt)
	if err != nil {
		t.Fatal(err)
	}
	now := start
	m := instancehealth.New(f.store, instancehealth.Config{
		DataDir:   filepath.Join(f.dir, "unavailable-disk-sample"),
		CgroupDir: filepath.Join(f.dir, "unavailable-cgroup-sample"),
		Now:       func() time.Time { return now },
		LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			return backuphealth.LocalRecord{Configured: true, State: "held", Interval: time.Hour, Timeout: time.Minute}, nil
		},
	})
	if startup {
		if _, err := instancehealth.RecordBoot(t.Context(), f.store, start.Add(-time.Minute), instancehealth.BootServing); err != nil {
			t.Fatal(err)
		}
		boot, err := instancehealth.RecordBoot(t.Context(), f.store, start, instancehealth.BootServing)
		if err != nil {
			t.Fatal(err)
		}
		if err := boot.ReportPrevious(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := boot.CleanShutdown(t.Context(), start.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	restart := issues(t, f.store)["unclean_restart/open"]
	now = start.Add(24 * time.Hour)
	if startup {
		if restart.ID == "" || restart.NotifiedAt == "" || restart.Reminders != 0 {
			t.Fatalf("expected a previous restart opening notice: %+v", restart)
		}
		clean, err := instancehealth.RecordBoot(t.Context(), f.store, now, instancehealth.BootServing)
		if err != nil {
			t.Fatal(err)
		}
		if err := clean.ReportPrevious(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	key := "controller_fault:" + f.home + "/" + f.observer + "/open"
	if startup {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		done := m.Run(ctx)
		defer func() { cancel(); <-done }()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for issues(t, f.store)[key].Reminders == 0 {
			select {
			case <-ctx.Done():
				t.Fatal("startup inbox pass did not deliver before the first detector tick")
			case <-tick.C:
			}
		}
	} else if err = m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if startup {
		if issue := issues(t, f.store)["unclean_restart/resolved"]; issue.ID != restart.ID || issue.Reminders != 0 {
			t.Fatalf("startup delivered a stale restart reminder instead of expiring the episode: %+v", issue)
		}
		if issue := issues(t, f.store)["backup_local/open"]; issue.Severity != "warning" || issue.Reminders != 0 {
			t.Fatalf("startup notified a backup before reconciliation: %+v", issue)
		}
	}
	if issue := issues(t, f.store)[key]; issue.Severity != "critical" || issue.Reminders != 1 {
		t.Fatalf("want one critical reminder: %+v", issue)
	}
	for _, notice := range pending(t, f.store, f.operator) {
		if strings.Contains(notice, "reminder 1 of") && strings.Contains(notice, "[critical] controller_fault:") {
			return
		}
	}
	t.Fatal("critical controller-fault reminder missing")
}

func TestReportedEscalationSurvivesEarlierRepeatAndResetsOnNewEpisode(t *testing.T) {
	f := setup(t)
	path := "/api/v1/projects/" + f.home + "/workers/" + f.observer + "/health-issues/controller_fault"
	report := func(state, detail string) instancehealth.ReportResult {
		t.Helper()
		w := f.do(http.MethodPut, path, f.admin, f.observer, map[string]string{"state": state, "detail": detail})
		var result instancehealth.ReportResult
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Issue == nil {
			t.Fatalf("ordinary health report %q: status %d", state, w.Code)
		}
		return result
	}
	first := report("open", "An ordinary reported fault.").Issue
	start, err := time.Parse(time.RFC3339Nano, first.FirstSeenAt)
	if err != nil {
		t.Fatal(err)
	}
	if first.Severity != "warning" {
		t.Fatalf("new issue severity = %q", first.Severity)
	}
	monitor := instancehealth.New(f.store, instancehealth.Config{
		DataDir: filepath.Join(f.dir, "unavailable-disk-sample"),
		Now:     func() time.Time { return start.Add(24 * time.Hour) },
	})
	if err := monitor.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	repeated := report("open", "The same fault remains open.").Issue
	if repeated.ID != first.ID || repeated.Severity != "critical" {
		t.Fatalf("earlier repeat lost the open issue's escalation: %+v", repeated)
	}
	report("resolved", "Cleared.")
	next := report("open", "An ordinary new episode.").Issue
	if next.ID == first.ID || next.Severity != "warning" {
		t.Fatalf("new episode inherited previous escalation: %+v", next)
	}
}
