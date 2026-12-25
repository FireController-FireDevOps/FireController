package jobs

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func currentProgressStore(t *testing.T) *core.Store {
	t.Helper()
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "jobs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if _, err = store.DB().Exec(`INSERT INTO projects VALUES('project_old','Fixture',991,'synthetic/jobs')`); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestUnifiedProgressSnapshotRejectsMalformedJobKeyBeforePaging(t *testing.T) {
	s := currentProgressStore(t)
	if _, err := s.DB().Exec(`INSERT INTO projects VALUES('','Malformed',992,'synthetic/malformed');INSERT INTO jobs VALUES('','','Title','Brief',NULL,'active',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');INSERT INTO job_progress VALUES('','',1,'','','','[]')`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ValidateProgressSnapshot(t.Context(), tx); err == nil {
		t.Fatal("malformed empty job key was skipped by maintenance paging")
	}
}

func TestPreparedProgressKeepsChronologyAcrossUTCYearBoundary(t *testing.T) {
	s := currentProgressStore(t)
	snapshot := PreparedJob{
		SourceKey: "chronological import", SourceRevision: 2, Title: "Historical job", Status: "parked",
		CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:01Z",
		Checkpoints: []PreparedCheckpoint{
			{SourceKey: "later", ActorID: "original-actor", Done: "Later", Next: "latest next", CreatedAt: "9999-12-31T23:59:59-01:00"},
			{SourceKey: "earlier", ActorID: "original-actor", Done: "Earlier", Next: "older next", CreatedAt: "9999-12-31T23:00:00Z"},
		},
	}
	ids := []string{"cp-z-later", "cp-a-earlier"}
	tx, err := s.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := InsertPreparedJob(t.Context(), tx, "project_old", "job_imported", snapshot, ids); err != nil {
		t.Fatal(err)
	}
	got, _, err := readProgress(t.Context(), tx, "project_old", "job_imported", 1)
	if err != nil || got.Summary != "Later" || got.Next != "latest next" {
		t.Fatalf("prepared import derived progress from the wrong instant: %+v, %v", got, err)
	}
	if err := ValidatePreparedSnapshot(t.Context(), tx, "project_old", "job_imported", snapshot, ids); err != nil {
		t.Fatal("the prepared original and its archive order must validate", err)
	}
}

func TestCombinedJobListSeeksWorkerStatusAndContinuation(t *testing.T) {
	s := currentProgressStore(t)
	if jobsListSource("", "blocked") != "jobs" || jobsListSource("worker", "") != "jobs" {
		t.Fatal("single-filter lists unexpectedly require the combined index")
	}
	for _, after := range []string{"", "job_cursor"} {
		query, args, err := jobsListQuery("project", "worker", "blocked", after, 3)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.DB().Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		err = rows.Err()
		rows.Close()
		want := "SEARCH jobs USING INDEX " + workerStatusIndexName + " (project_id=? AND worker_id=? AND status=? AND id>?)"
		var jobSeeks []string
		for _, step := range plan {
			if strings.HasPrefix(step, "SCAN jobs") {
				t.Fatalf("exact status list scans jobs: %v", plan)
			}
			if strings.HasPrefix(step, "SEARCH jobs ") {
				jobSeeks = append(jobSeeks, step)
			}
		}
		if err != nil || len(jobSeeks) != 1 || jobSeeks[0] != want {
			t.Fatalf("combined filters did not use one ordered index seek: %v (want %q): %v", plan, want, err)
		}
	}
}

func TestOpenJobListSeeksExactContinuation(t *testing.T) {
	s := currentProgressStore(t)
	for _, worker := range []string{"", "worker"} {
		t.Run(fmt.Sprintf("worker=%q", worker), func(t *testing.T) {
			for _, continuation := range []struct {
				after    string
				branches int
				seeks    int
			}{{"", 3, 0}, {`["blocked","job_cursor"]`, 2, 1}} {
				query, args, err := jobsListQuery("project_old", worker, "open", continuation.after, 2)
				if err != nil {
					t.Fatal(err)
				}
				rows, err := s.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
				if err != nil {
					t.Fatal(err)
				}
				var plan []string
				for rows.Next() {
					var id, parent, unused int
					var detail string
					if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
						rows.Close()
						t.Fatal(err)
					}
					plan = append(plan, detail)
				}
				err = rows.Err()
				rows.Close()
				if err != nil {
					t.Fatal(err)
				}
				branches, seeks := 0, 0
				for _, detail := range plan {
					if strings.Contains(detail, "SCAN jobs") {
						t.Fatalf("open list scans jobs: %v", plan)
					}
					if !strings.Contains(detail, "SEARCH jobs ") {
						continue
					}
					branches++
					if !strings.Contains(detail, "project_id=?") || !strings.Contains(detail, "status=?") ||
						(worker != "" && (!strings.Contains(detail, workerStatusIndexName) || !strings.Contains(detail, "worker_id=?"))) {
						t.Fatalf("open list branch did not seek the selected scope: %v", plan)
					}
					if strings.Contains(detail, "id>?") {
						seeks++
					}
				}
				if branches != continuation.branches || seeks != continuation.seeks {
					t.Fatalf("open list plan contains %d branches and %d continuation seeks, want %d and %d: %v",
						branches, seeks, continuation.branches, continuation.seeks, plan)
				}
			}
		})
	}
}
