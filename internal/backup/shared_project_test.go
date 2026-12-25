package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/presentationmodel"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

// All accepted data comes through the canonical project/job/summary handlers.
func seedBackupJobSummaries(t *testing.T, f *restoreFixture) string {
	t.Helper()
	job := restoreRows(t, f.store.DB(), `SELECT id FROM jobs LIMIT 1`)[0][0].(string)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job
	f.request(t, "PUT", base+"/summary", map[string]any{"expected_job_revision": 1, "expected_revision": 0, "title": "First concise title", "body": "Original selected summary <literal> 雪\n\tline"})
	f.request(t, "PATCH", base, map[string]any{"expected_revision": 1, "brief": "Private standing instructions change without rewriting summary history"})
	f.request(t, "PUT", base+"/summary", map[string]any{"expected_job_revision": 2, "expected_revision": 1, "title": "Independent second summary", "body": "Separate authored body"})
	f.request(t, "PUT", base+"/summary", map[string]any{"expected_job_revision": 2, "expected_revision": 2, "title": "", "body": ""})
	f.request(t, "PUT", base+"/summary", map[string]any{"expected_job_revision": 2, "expected_revision": 3, "title": strings.Repeat("<", 240), "body": strings.Repeat("<", 1990) + "雪\r\n\tend"})
	return job
}

func TestSharedProjectBackupRetainsHandlesAndExactSummaryHistory(t *testing.T) {
	f := newRestoreFixture(t)
	seedBackupJobSummaries(t, f)
	// Preserve bounded opaque audit attribution in both linked rows.
	for _, query := range []string{`UPDATE job_summaries SET worker_id=?`, `UPDATE job_summary_history SET worker_id=? WHERE revision=4`} {
		if _, err := f.store.DB().Exec(query, "retained/worker\t雪"); err != nil {
			t.Fatal(err)
		}
	}
	before := backupRows(t, f.store.DB())
	bundle := restoreBundle(t, f)
	immutable := restoreTree(t, bundle.Path)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive")
	restored, err := Restore(t.Context(), bundle.Path, destination)
	if err != nil || restored.State != "inactive" || restored.InstanceID == f.store.InstanceID() {
		t.Fatal(restored, err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	after := backupRows(t, db)
	for table, rows := range before {
		if table != "metadata" && table != "credentials" && after[table] != rows {
			t.Fatal("retained table changed", table)
		}
	}
	if got := restoreRows(t, db, `SELECT count(*) FROM credentials WHERE revoked=0`)[0][0].(int64); got != 0 {
		t.Fatal("restored access revived")
	}
	if len(restoreRows(t, db, `SELECT * FROM job_summary_history`)) != 4 || len(restoreRows(t, db, `SELECT * FROM job_change_entries`)) != 1 || len(restoreRows(t, db, `SELECT * FROM project_handles`)) != 1 {
		t.Fatal("new records missing")
	}
	if !reflect.DeepEqual(before, backupRows(t, f.store.DB())) || !reflect.DeepEqual(immutable, restoreTree(t, bundle.Path)) {
		t.Fatal("source or immutable bundle changed")
	}
}

func assertSharedProjectBundleRefused(t *testing.T, path string) {
	t.Helper()
	before := restoreTree(t, path)
	_, err := Inspect(t.Context(), path)
	backupCode(t, err, "backup_invalid")
	destination := filepath.Join(t.TempDir(), "refused")
	_, err = Restore(t.Context(), path, destination)
	backupCode(t, err, "backup_invalid")
	if _, err = os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid bundle created restore destination", err)
	}
	if !reflect.DeepEqual(before, restoreTree(t, path)) {
		t.Fatal("refused bundle changed")
	}
}

func TestSharedProjectBackupRefusesResealedSemanticAndPhysicalCorruption(t *testing.T) {
	f := newRestoreFixture(t)
	seedBackupJobSummaries(t, f)
	before := backupRows(t, f.store.DB())
	copyBundle := historyInventoryBundleCopies(restoreBundle(t, f))
	cases := []struct{ name, sql string }{
		{"missing-handle", `DELETE FROM project_handles`},
		{"handle-blob", `PRAGMA ignore_check_constraints=ON;UPDATE project_handles SET handle=CAST(handle AS BLOB);PRAGMA ignore_check_constraints=OFF`},
		{"missing-change-current", `DELETE FROM job_change_entries`},
		{"wrong-change-body", `UPDATE job_change_entries SET body='Different text'`},
		{"wrong-change-date", `UPDATE job_change_entries SET original_at='2025-01-01T00:00:00Z'`},
		{"future-change-revision", `UPDATE job_change_entries SET last_revision=99`},
		{"missing-summary-first", `DELETE FROM job_summary_history WHERE revision=1`},
		{"missing-summary-latest", `DELETE FROM job_summary_history WHERE revision=4`},
		{"missing-summary-current", `DELETE FROM job_summaries`},
		{"divergent-current", `UPDATE job_summaries SET body='Different current prose'`},
		{"future-source-job-revision", `UPDATE job_summaries SET job_revision=99;UPDATE job_summary_history SET job_revision=99 WHERE revision=4`},
		{"invalid-historical-actor", `UPDATE job_summary_history SET actor_id='../other' WHERE revision=1`},
		{"oversized-escaped-original", `UPDATE job_summary_history SET body=replace(hex(zeroblob(1001)),'0','<') WHERE revision=1`},
		{"historical-body-blob", `UPDATE job_summary_history SET body=CAST(body AS BLOB) WHERE revision=1`},
		{"unexpected-summary-index", `CREATE INDEX unexpected_summary ON job_summary_history(body)`},
		{"changed-handle-check", `PRAGMA writable_schema=ON;UPDATE sqlite_schema SET sql=replace(sql,'BETWEEN 1 AND 63','BETWEEN 1 AND 64') WHERE name='project_handles';PRAGMA writable_schema=OFF`},
		{"changed-summary-type", `PRAGMA writable_schema=ON;UPDATE sqlite_schema SET sql=replace(sql,'revision INTEGER NOT NULL CHECK (revision >= 1)','revision REAL NOT NULL CHECK (revision >= 1)') WHERE name='job_summaries';PRAGMA writable_schema=OFF`},
		{"changed-summary-foreign-action", `PRAGMA writable_schema=ON;UPDATE sqlite_schema SET sql=replace(sql,'ON DELETE CASCADE','ON DELETE RESTRICT') WHERE name='job_summary_history';PRAGMA writable_schema=OFF`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bundle := copyBundle(t)
			mutateBundleSQL(t, bundle.Path, tc.sql)
			assertSharedProjectBundleRefused(t, bundle.Path)
		})
	}
	if !reflect.DeepEqual(before, backupRows(t, f.store.DB())) {
		t.Fatal("corruption tests changed canonical source")
	}
}

func TestSharedProjectBackupRefusesOtherProjectsPublicationSlug(t *testing.T) {
	f, _ := publicSiteRestoreFixture(t, true)
	originalHandler, originalWorker := f.handler, f.worker
	f.worker = ""
	f.handler = server.New(f.store, server.WithRepositoryResolver(func(context.Context, string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 992, FullName: "synthetic/other"}, nil
	}))
	second := f.request(t, http.MethodPost, "/api/v1/projects", map[string]any{"name": "Second project", "handle": "second-project", "repository": "synthetic/other"})["id"].(string)
	f.handler, f.worker = originalHandler, originalWorker
	// The public manifest and retained public snapshots remain valid; only the
	// other project's handle is resealed into an ambiguous publication address.
	bundle := restoreBundle(t, f)
	mutateBundleSQL(t, bundle.Path, `UPDATE project_handles SET handle='restore-showcase' WHERE project_id=?`, second)
	assertSharedProjectBundleRefused(t, bundle.Path)
}

// Retained linked sources are authored through their native HTTP handlers. No
// source tables or publication snapshots are fabricated for the valid fixture.
func linkedSharedProjectBackupFixture(t *testing.T) (*restoreFixture, *publicsite.Service, string, *atomic.Bool) {
	t.Helper()
	f := newRestoreFixture(t)
	for _, ensure := range []func(context.Context, *core.Store) error{projectmap.EnsureSchema, publicsite.EnsureSchema} {
		if err := ensure(t.Context(), f.store); err != nil {
			t.Fatal(err)
		}
	}
	failure := &atomic.Bool{}
	reader := func(context.Context, *sql.Tx, string, publicsite.Manifest, string) ([]publicsite.ReviewFacts, error) {
		if failure.Load() {
			return nil, errors.New("synthetic optional projection failure")
		}
		return []publicsite.ReviewFacts{}, nil
	}
	// Rebuild only the fixture mux to install the canonical transactional job
	// publication hook; the already retained store and all records stay intact.
	mux := server.New(f.store)
	jobs.Register(mux, f.store, jobs.WithPublicProjection(func(ctx context.Context, tx *sql.Tx, project, job string) error {
		return publicsite.RefreshForJob(ctx, tx, project, job, reader)
	}))
	projectmap.Register(mux, f.store, nil)
	service := publicsite.New(f.store, reader)
	service.Register(mux, t.Context())
	f.handler = mux
	job := seedBackupJobSummaries(t, f)
	entry := projectmap.Editable{Kind: "workstream", Title: "Approved original map title", Description: "Approved original map narrative", State: "in progress", Where: "PRIVATE_WHERE", Next: "PRIVATE_NEXT", Phases: []projectmap.Phase{}, Links: []projectmap.Link{{Label: "PRIVATE_MAP_LINK", URL: "https://private.invalid"}}}
	base := "/api/v1/projects/" + f.project
	created := f.request(t, "POST", base+"/map/entries", entry)
	mapID := created["id"].(string)
	entry.Title, entry.Description, entry.Archived = "Later private map title", "Later unselected map narrative", true
	f.request(t, "PUT", base+"/map/entries/"+mapID, map[string]any{"expected_revision": 1, "entry": entry})
	manifest := publicsite.Manifest{
		Slug: "linked-backup", Presentation: presentationmodel.Config{Name: "Linked public project"}, Description: "Explicitly approved linked content",
		JobRefs:    []publicsite.JobRef{{Key: "selected-job", JobID: job, SummaryRevision: 1}},
		MapRefs:    []publicsite.MapRef{{Key: "selected-map", EntryID: mapID, Revision: 1}},
		WorkerRefs: []publicsite.WorkerRef{{Key: "selected-worker", WorkerID: f.worker, Label: "Approved worker label"}},
	}
	publicSiteApply(t, f, manifest, 0, true)
	current, err := service.Current(t.Context(), manifest.Slug)
	if err != nil || len(current.Content.Progress) != 1 || current.Content.Progress[0].Title != "First concise title" || current.Content.Progress[0].Description != "Original selected summary <literal> 雪\n\tline" || current.Content.Progress[0].Status != "active" || len(current.Content.ProjectMap) != 1 || current.Content.ProjectMap[0].Title != "Approved original map title" || len(current.Content.WorkerLanes) != 1 || current.Content.WorkerLanes[0].Headline != "First concise title" {
		t.Fatal("canonical linked publication did not use exact selected history", current, err)
	}
	return f, service, job, failure
}

func TestSharedProjectLinkedPublicationBackupPreservesExactRefsAndPublicBytes(t *testing.T) {
	for _, mode := range []string{"current", "last-good-after-assignment-status-change"} {
		t.Run(mode, func(t *testing.T) {
			f, service, job, failure := linkedSharedProjectBackupFixture(t)
			publicBefore := publicSiteAnonymous(t, service, "/api/v1/public/projects/linked-backup")
			if publicBefore.Code != http.StatusOK {
				t.Fatal(publicBefore.Code, publicBefore.Body.String())
			}
			for _, private := range []string{f.project, f.worker, job, "job_refs", "map_refs", "worker_refs", "PRIVATE_WHERE", "PRIVATE_NEXT", "PRIVATE_MAP_LINK", "Later private map title", "Separate authored body", "Private standing instructions"} {
				if strings.Contains(publicBefore.Body.String(), private) {
					t.Fatalf("public linked content leaked unselected field %q", private)
				}
			}
			if mode != "current" {
				failure.Store(true)
				base := "/api/v1/projects/" + f.project
				f.request(t, "PATCH", base+"/jobs/"+job, map[string]any{"expected_revision": 2, "status": "blocked", "worker_id": ""})
				configuration := f.request(t, "GET", base+"/publication", nil)
				if configuration["refresh_error"] != "projection_unavailable" {
					t.Fatal("optional failure was not retained", configuration)
				}
				if current := f.request(t, "GET", base+"/jobs/"+job, nil); current["status"] != "blocked" || current["worker_id"] != "" {
					t.Fatal("optional publication failure discarded authoritative change", current)
				}
				lastGood := publicSiteAnonymous(t, service, "/api/v1/public/projects/linked-backup")
				if lastGood.Code != http.StatusOK || lastGood.Body.String() != publicBefore.Body.String() {
					t.Fatal("failed projection rewrote last-good bytes")
				}
			}
			before := backupRows(t, f.store.DB())
			publications := restoreRows(t, f.store.DB(), `SELECT * FROM project_publications ORDER BY project_id`)
			snapshots := restoreRows(t, f.store.DB(), `SELECT * FROM public_project_snapshots ORDER BY project_id,generation,revision`)
			var retained publicsite.Manifest
			if err := json.Unmarshal([]byte(publications[0][4].(string)), &retained); err != nil || len(retained.JobRefs) != 1 || retained.JobRefs[0].JobID != job || retained.JobRefs[0].SummaryRevision != 1 || len(retained.MapRefs) != 1 || retained.MapRefs[0].Revision != 1 || len(retained.WorkerRefs) != 1 || retained.WorkerRefs[0].WorkerID != f.worker {
				t.Fatal("private exact source references unavailable", retained, err)
			}
			bundle := restoreBundle(t, f)
			immutable := restoreTree(t, bundle.Path)
			if _, err := Inspect(t.Context(), bundle.Path); err != nil {
				t.Fatal("valid linked publication bundle refused", err)
			}
			destination := filepath.Join(t.TempDir(), "linked-inactive")
			restored, err := Restore(t.Context(), bundle.Path, destination)
			if err != nil || restored.State != "inactive" || restored.InstanceID == f.store.InstanceID() {
				t.Fatal(restored, err)
			}
			db, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			after := backupRows(t, db)
			for table, hash := range before {
				if table != "metadata" && table != "credentials" && after[table] != hash {
					t.Fatal("linked inactive restore changed retained table", table)
				}
			}
			if !reflect.DeepEqual(publications, restoreRows(t, db, `SELECT * FROM project_publications ORDER BY project_id`)) || !reflect.DeepEqual(snapshots, restoreRows(t, db, `SELECT * FROM public_project_snapshots ORDER BY project_id,generation,revision`)) {
				t.Fatal("exact private manifest or public snapshot bytes changed")
			}
			if got := restoreRows(t, db, `SELECT count(*) FROM credentials WHERE revoked=0`)[0][0].(int64); got != 0 {
				t.Fatal("inactive restore revived access")
			}
			inactive, err := core.Open(t.Context(), destination)
			if err != nil {
				t.Fatal(err)
			}
			if response := publicSiteAnonymous(t, publicsite.New(inactive, nil), "/api/v1/public/projects/linked-backup"); response.Code != http.StatusNotFound {
				t.Fatal("inactive restore served retained public content", response.Code)
			}
			if err := inactive.Close(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, backupRows(t, f.store.DB())) || !reflect.DeepEqual(immutable, restoreTree(t, bundle.Path)) {
				t.Fatal("read-only backup qualification changed source or bundle")
			}
		})
	}
}

func TestSharedProjectLinkedPublicationBackupRefusesResealedPinnedSourceDamage(t *testing.T) {
	f, _, _, _ := linkedSharedProjectBackupFixture(t)
	before := backupRows(t, f.store.DB())
	var raw string
	if err := f.store.DB().QueryRow(`SELECT manifest_json FROM project_publications WHERE project_id=?`, f.project).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	for _, revision := range []int64{3, 99} {
		t.Run("unavailable-pinned-revision-"+strconv.FormatInt(revision, 10), func(t *testing.T) {
			manifest, err := publicsite.DecodeManifest([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			manifest.JobRefs[0].SummaryRevision = revision
			changed, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			bundle := restoreBundle(t, f)
			mutateBundleSQL(t, bundle.Path, `UPDATE project_publications SET manifest_json=?`, string(changed))
			assertSharedProjectBundleRefused(t, bundle.Path)
		})
	}
	t.Run("changed-retained-summary-prose", func(t *testing.T) {
		bundle := restoreBundle(t, f)
		// This remains valid bounded summary history, with the same current
		// revision4. Its selected revision1 can no longer justify published prose.
		mutateBundleSQL(t, bundle.Path, `UPDATE job_summary_history SET body='Different welltyped selected summary body' WHERE revision=1`)
		assertSharedProjectBundleRefused(t, bundle.Path)
	})
	if !reflect.DeepEqual(before, backupRows(t, f.store.DB())) {
		t.Fatal("resealed corruption proof changed canonical source")
	}
}

func TestSharedProjectBackupRequiresProvablyActiveChangeTitles(t *testing.T) {
	f := newRestoreFixture(t)
	job := seedBackupJobSummaries(t, f)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 4, "title": "Earlier still active", "body": "First text"})
	f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 5, "title": "Latest active", "body": "Second text"})
	bundle := restoreBundle(t, f)
	copyBundle := historyInventoryBundleCopies(bundle)
	t.Run("missing earlier active title", func(t *testing.T) {
		damaged := copyBundle(t)
		mutateBundleSQL(t, damaged.Path, `DELETE FROM job_change_entries WHERE title='Earlier still active'`)
		assertSharedProjectBundleRefused(t, damaged.Path)
	})
	t.Run("pruned source for a durable active title", func(t *testing.T) {
		retained := copyBundle(t)
		// Revision four was authored after the clear and is still an active entry,
		// even though its source revision has been legitimately pruned.
		mutateBundleSQL(t, retained.Path, `DELETE FROM job_summary_history WHERE revision=4`)
		if _, err := Inspect(t.Context(), retained.Path); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(t.TempDir(), "inactive")
		if got, err := Restore(t.Context(), retained.Path, dest); err != nil || got.State != "inactive" {
			t.Fatal(got, err)
		}
		db, err := openSnapshot(t.Context(), filepath.Join(dest, "firecontroller.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if got := restoreRows(t, db, `SELECT count(*) FROM job_change_entries`)[0][0].(int64); got != 3 {
			t.Fatalf("retained active entries %d", got)
		}
	})
}

func TestSharedProjectBackupRejectsLaterRetainedTitleCorrectionAcrossGap(t *testing.T) {
	f := newRestoreFixture(t)
	job := seedBackupJobSummaries(t, f)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	for i, change := range []struct{ title, body string }{
		{"Earlier title", "Old text"},
		{"Earlier title", "Corrected text"},
		{"Another title", "Separate text"},
		{"Current title", "Latest text"},
	} {
		f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 4 + i, "title": change.title, "body": change.body})
	}
	bundle := restoreBundle(t, f)
	copyBundle := historyInventoryBundleCopies(bundle)
	t.Run("valid gap with latest retained correction", func(t *testing.T) {
		retained := copyBundle(t)
		mutateBundleSQL(t, retained.Path, `DELETE FROM job_summary_history WHERE revision=7`)
		if _, err := Inspect(t.Context(), retained.Path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("missing active title before gap", func(t *testing.T) {
		damaged := copyBundle(t)
		mutateBundleSQL(t, damaged.Path, `DELETE FROM job_summary_history WHERE revision=7; DELETE FROM job_change_entries WHERE title='Earlier title'`)
		assertSharedProjectBundleRefused(t, damaged.Path)
	})
	t.Run("valid correction with last source pruned", func(t *testing.T) {
		retained := copyBundle(t)
		mutateBundleSQL(t, retained.Path, `DELETE FROM job_summary_history WHERE revision IN (6,7)`)
		if _, err := Inspect(t.Context(), retained.Path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("stale corrected entry before gap", func(t *testing.T) {
		damaged := copyBundle(t)
		mutateBundleSQL(t, damaged.Path, `DELETE FROM job_summary_history WHERE revision=7; UPDATE job_change_entries SET last_revision=5,body='Old text' WHERE title='Earlier title'`)
		assertSharedProjectBundleRefused(t, damaged.Path)
	})
}

func TestSharedProjectBackupRejectsLaterFirstTitleRevisionAcrossGap(t *testing.T) {
	f := newRestoreFixture(t)
	job := seedBackupJobSummaries(t, f)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	for i, change := range []struct{ title, body string }{
		{"Earlier title", "Original text"},
		{"Another title", "Intervening text"},
		{"Earlier title", "Corrected text"},
		{"Gap title", "Retained projection"},
		{"Current title", "Latest text"},
	} {
		f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 4 + i, "title": change.title, "body": change.body})
	}
	bundle := restoreBundle(t, f)
	copyBundle := historyInventoryBundleCopies(bundle)
	// The later gap hides revision eight, not the earlier uninterrupted
	// title correction at revisions five through seven.
	staleFirst := `UPDATE job_change_entries SET first_revision=7,
	 original_at=(SELECT created_at FROM job_summary_history WHERE revision=7)
	 WHERE title='Earlier title'`
	t.Run("stale first retained correction before gap", func(t *testing.T) {
		damaged := copyBundle(t)
		mutateBundleSQL(t, damaged.Path, `DELETE FROM job_summary_history WHERE revision=8; `+staleFirst)
		assertSharedProjectBundleRefused(t, damaged.Path)
	})
	t.Run("valid first with later gap", func(t *testing.T) {
		retained := copyBundle(t)
		mutateBundleSQL(t, retained.Path, `DELETE FROM job_summary_history WHERE revision=8`)
		if _, err := Inspect(t.Context(), retained.Path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("earlier source pruned so later first is not disproved", func(t *testing.T) {
		retained := copyBundle(t)
		mutateBundleSQL(t, retained.Path, `DELETE FROM job_summary_history WHERE revision IN (5,8); `+staleFirst)
		if _, err := Inspect(t.Context(), retained.Path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("earlier title across gap after surviving active first", func(t *testing.T) {
		damaged := copyBundle(t)
		mutateBundleSQL(t, damaged.Path, `DELETE FROM job_summary_history WHERE revision IN (6,8); `+staleFirst)
		assertSharedProjectBundleRefused(t, damaged.Path)
	})
	t.Run("durable first source itself pruned", func(t *testing.T) {
		retained := copyBundle(t)
		mutateBundleSQL(t, retained.Path, `DELETE FROM job_summary_history WHERE revision IN (5,8)`)
		if _, err := Inspect(t.Context(), retained.Path); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSharedProjectBackupAcceptsFirstTitleAfterPrunedClear(t *testing.T) {
	f := newRestoreFixture(t)
	job := seedBackupJobSummaries(t, f)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	for i, change := range []struct{ title, body string }{
		{"Earlier title", "Original text"},
		{"", ""},
		{"Earlier title", "New epoch"},
		{"Current title", "Latest text"},
	} {
		f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 4 + i, "title": change.title, "body": change.body})
	}
	bundle := restoreBundle(t, f)
	// The exact clear is gone, but no surviving entry asserts an earlier epoch.
	mutateBundleSQL(t, bundle.Path, `DELETE FROM job_summary_history WHERE revision=6`)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
}

func TestSharedProjectBackupAcceptsFirstTitleAfterRetainedClear(t *testing.T) {
	f := newRestoreFixture(t)
	job := seedBackupJobSummaries(t, f)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 4, "title": "First concise title", "body": "New epoch"})
	bundle := restoreBundle(t, f)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
}

func TestJobChangeEntryHistoryConsistencyUsesBoundedHistoryProbes(t *testing.T) {
	f := newRestoreFixture(t)
	seedBackupJobSummaries(t, f)
	plan := restoreRows(t, f.store.DB(), "EXPLAIN QUERY PLAN "+jobChangeEntryHistoryConsistency)
	scans, indexedAggregates := 0, 0
	for _, step := range plan {
		detail := step[3].(string)
		t.Log(detail)
		if strings.Contains(detail, "CORRELATED SCALAR SUBQUERY") {
			t.Errorf("per-entry correlated history probe: %s", detail)
		}
		if strings.HasPrefix(detail, "SCAN h ") {
			scans++
		}
		if (strings.HasPrefix(detail, "SEARCH corrected ") || strings.HasPrefix(detail, "SEARCH cleared ")) &&
			strings.Contains(detail, "COVERING INDEX") {
			indexedAggregates++
		}
	}
	if scans != 1 || indexedAggregates != 2 {
		t.Fatalf("expected one history scan and two indexed aggregate lookups, got %d and %d", scans, indexedAggregates)
	}
}

func TestSharedProjectBackupRejectsWithdrawnChangeAcrossGap(t *testing.T) {
	f := newRestoreFixture(t)
	job := seedBackupJobSummaries(t, f)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 4, "title": "Current title", "body": "Current text"})
	bundle := restoreBundle(t, f)
	// A retained clear at revision 3 withdraws the first title even if a gap
	// removes a different source revision. Do not resurrect it from history.
	mutateBundleSQL(t, bundle.Path, `DELETE FROM job_summary_history WHERE revision=2;
	 INSERT INTO job_change_entries(project_id,job_id,title,body,original_at,first_revision,last_revision,at_is_latest_possible_start)
	 SELECT project_id,job_id,title,body,created_at,revision,revision,0 FROM job_summary_history WHERE revision=1`)
	assertSharedProjectBundleRefused(t, bundle.Path)
}

func TestSharedProjectBackupRejectsPrunedFirstWithRetainedPredecessor(t *testing.T) {
	f := newRestoreFixture(t)
	job := seedBackupJobSummaries(t, f)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	for i, change := range []struct{ title, body string }{
		{"", ""},
		{"Retained title", "Original"},
		{"Retained title", "Correction"},
		{"Other title", "Latest"},
	} {
		f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 4 + i, "title": change.title, "body": change.body})
	}
	bundle := restoreBundle(t, f)
	copyBundle := historyInventoryBundleCopies(bundle)
	// Revision seven corrects the same title from revision six. A pruned
	// correction cannot be claimed as its first source: no clear fits between.
	t.Run("valid pruned correction", func(t *testing.T) {
		retained := copyBundle(t)
		mutateBundleSQL(t, retained.Path, `DELETE FROM job_summary_history WHERE revision=7`)
		if _, err := Inspect(t.Context(), retained.Path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("false first source with adjacent retained predecessor", func(t *testing.T) {
		damaged := copyBundle(t)
		mutateBundleSQL(t, damaged.Path, `UPDATE job_change_entries SET first_revision=7, original_at=(SELECT created_at FROM job_summary_history WHERE revision=7) WHERE title='Retained title';
            DELETE FROM job_summary_history WHERE revision=7`)
		assertSharedProjectBundleRefused(t, damaged.Path)
	})
}

func TestSharedProjectBackupRejectsCollidingPrunedTitleEndpoints(t *testing.T) {
	f := newRestoreFixture(t)
	job := seedBackupJobSummaries(t, f)
	base := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	for i, change := range []struct{ title, body string }{
		{"", ""},
		{"Title A", "Original A"},
		{"Title B", "Original B"},
		{"Title A", "Correction A"},
		{"Title B", "Correction B"},
		{"Current title", "Latest"},
	} {
		f.request(t, "PUT", base, map[string]any{"expected_job_revision": 2, "expected_revision": 4 + i, "title": change.title, "body": change.body})
	}
	bundle := restoreBundle(t, f)
	copyBundle := historyInventoryBundleCopies(bundle)
	const prune = "DELETE FROM job_summary_history WHERE revision BETWEEN 6 AND 9"
	t.Run("valid interleaved pruned titles", func(t *testing.T) {
		retained := copyBundle(t)
		mutateBundleSQL(t, retained.Path, prune)
		if _, err := Inspect(t.Context(), retained.Path); err != nil {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct{ name, mutation string }{
		{"first-first", "UPDATE job_change_entries SET first_revision=6,original_at=(SELECT created_at FROM job_summary_history WHERE revision=6) WHERE title='Title B'"},
		{"first-last", "UPDATE job_change_entries SET first_revision=8,original_at=(SELECT created_at FROM job_summary_history WHERE revision=8) WHERE title='Title B'"},
		{"last-first", "UPDATE job_change_entries SET last_revision=7 WHERE title='Title A'"},
		{"last-last", "UPDATE job_change_entries SET last_revision=8 WHERE title='Title B'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			damaged := copyBundle(t)
			mutateBundleSQL(t, damaged.Path, tc.mutation+"; "+prune)
			assertSharedProjectBundleRefused(t, damaged.Path)
		})
	}
}
