package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/adoptionholds"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

// Real Store startup and Jobs API writes create the owner bytes. Legacy cases
// remove the later additive objects and their stamps; older writers never
// created these objects. The original store is never reopened/migrated by
// backup, inspect, or inactive restore.
func jobsInventoryFixture(t *testing.T, extraSchemas ...func(context.Context, *core.Store) error) (*restoreFixture, string) {
	t.Helper()
	return jobsInventoryFixtureWithEncoding(t, "", extraSchemas...)
}

func jobsInventoryFixtureWithEncoding(t *testing.T, encoding string, extraSchemas ...func(context.Context, *core.Store) error) (*restoreFixture, string) {
	t.Helper()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "source")
	if encoding != "" {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.ExecContext(ctx, "PRAGMA encoding='"+encoding+"'; PRAGMA auto_vacuum=INCREMENTAL; CREATE TABLE fixture_encoding(x); DROP TABLE fixture_encoding")
		closeErr := db.Close()
		if err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
		if err := os.Chmod(filepath.Join(dir, "firecontroller.sqlite"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := jobs.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	for _, ensure := range extraSchemas {
		if err := ensure(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	handler := server.New(store, server.WithRepositoryResolver(func(context.Context, string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 991, FullName: "synthetic/restore"}, nil
	}))
	jobs.Register(handler, store)
	f := &restoreFixture{dir: dir, store: store, handler: handler, token: strings.TrimSpace(string(raw))}
	project := f.request(t, "POST", "/api/v1/projects", map[string]any{"name": "Jobs inventory proof", "repository": "synthetic/restore"})
	f.project = project["id"].(string)
	base := "/api/v1/projects/" + f.project
	f.worker = f.request(t, "POST", base+"/workers", map[string]any{"name": "Assigning worker"})["id"].(string)
	peer := f.request(t, "POST", base+"/workers", map[string]any{"name": "Assigned worker"})["id"].(string)
	blocker := f.request(t, "POST", base+"/jobs", map[string]any{"title": "Blocker proof", "brief": "An existing dependency", "status": "active"})["id"].(string)
	created := f.request(t, "POST", base+"/jobs", map[string]any{"title": "Current job", "brief": "Synthetic backup proof", "status": "active", "worker_id": peer})["id"].(string)
	f.request(t, "PATCH", base+"/jobs/"+created, map[string]any{
		"expected_revision": 1,
		"progress":          map[string]any{"summary": "Preserved exact progress", "next": "Retain owner revision", "evidence": []string{"proof-local"}},
		"blocked_by":        []string{blocker},
	})
	f.request(t, "PUT", base+"/jobs/"+created+"/summary", map[string]any{"expected_job_revision": 2, "expected_revision": 0, "title": "Retained summary", "body": "Exact private summary text 🍃"})
	return f, created
}

func TestJobsInventoryCreateInspectInactiveRestore(t *testing.T) {
	f, _ := jobsInventoryFixture(t)
	statements := []string{
		"SELECT * FROM jobs", "SELECT * FROM job_history",
		"SELECT * FROM job_summaries", "SELECT * FROM job_summary_history",
		"SELECT * FROM job_progress", "SELECT * FROM job_progress_history",
		"SELECT * FROM job_typed_blockers", "SELECT * FROM job_assignment_cutover",
		"SELECT * FROM job_assignment_provenance",
	}
	want := make([][][]any, 0, len(statements))
	for _, statement := range statements {
		rows := restoreRows(t, f.store.DB(), statement)
		if len(rows) == 0 {
			t.Fatal("writer failed to materialize evidence", statement)
		}
		want = append(want, rows)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	bundle, err := CreateFromDirectory(t.Context(), f.dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal("Create", err)
	}
	original := restoreTree(t, bundle.Path)
	if _, err = Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal("Inspect", err)
	}
	dest := filepath.Join(t.TempDir(), "inactive")
	result, err := Restore(t.Context(), bundle.Path, dest)
	if err != nil || result.State != "inactive" {
		t.Fatal("Restore", result, err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(dest, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var actual int
	if err = db.QueryRow("SELECT value FROM metadata WHERE key='schema:jobs'").Scan(&actual); err != nil || actual != jobs.SchemaVersion {
		t.Fatal("restore rewrote schema version", actual, err)
	}
	for i, statement := range statements {
		if got := restoreRows(t, db, statement); !reflect.DeepEqual(got, want[i]) {
			t.Fatalf("%s changed: %v versus %v", statement, got, want[i])
		}
	}
	if !reflect.DeepEqual(original, restoreTree(t, bundle.Path)) {
		t.Fatal("backup operations modified source bundle")
	}
}

func TestInstalledV7ProgressBoundaryPreservesBlockerClearing(t *testing.T) {
	f, id := jobsInventoryFixture(t)
	ctx := t.Context()
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE job_progress_history SET blocker='Retained predecessor blocker' WHERE job_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := jobs.ValidateHistorySnapshot(ctx, tx); err == nil {
		t.Fatal("ordinary history accepted a mismatched blocker")
	}
	if err := jobs.RecordInstalledV7ProgressBoundary(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := jobs.ValidateHistorySnapshot(ctx, tx); err != nil {
		t.Fatal("inherited blocker clearing was unavailable:", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO job_progress_history
	 (id,project_id,job_id,job_revision,actor_id,worker_id,summary,next,blocker,evidence_json,created_at)
	 SELECT 'job_progress_post_cutover',project_id,job_id,job_revision,actor_id,worker_id,summary,next,blocker,evidence_json,created_at
	 FROM job_progress_history WHERE job_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := jobs.ValidateHistorySnapshot(ctx, tx); err == nil {
		t.Fatal("the installed boundary accepted a later divergent archive row")
	}
}

func TestJobsInventoryDoesNotAdmitMissingOwnedIndexOrFutureStamp(t *testing.T) {
	f, _ := jobsInventoryFixture(t)
	bundle := restoreBundle(t, f)
	for _, statement := range []string{
		"DROP INDEX job_progress_history_retention",
		"DROP INDEX jobs_project_worker_status_order",
		"UPDATE metadata SET value='99' WHERE key='schema:jobs'",
	} {
		t.Run(statement, func(t *testing.T) {
			selected := restoreModifiedBundle(t, bundle, statement)
			_, err := Inspect(t.Context(), selected)
			backupCode(t, err, "backup_invalid")
		})
	}
}

func TestFullyInitializedCurrentInventoryRoundTrips(t *testing.T) {
	f, _ := jobsInventoryFixture(t, presentation.EnsureSchema)
	ctx := t.Context()
	for _, ensure := range []func(context.Context, *core.Store) error{
		projectmap.EnsureSchema, inbox.EnsureSchema,
		reviews.EnsureSchema, reviews.EnsureActiveQueueProjectionSchema,
		publicsite.EnsureSchema, reviewexec.EnsureSchema, reviewexec.EnsureEvidenceSchema,
		reviewexec.EnsureAdjudicationSchema, reviewexec.EnsurePolicySchema,
		reviewexec.EnsureSourceRefreshSchema, reviewexec.EnsureCheckpointSchema,
		reviewexec.EnsureFrontSchema, reviewexec.EnsureRoundSchema, reviewexec.EnsureSelectionSchema,
		reviews.EnsureNotificationSchema, adoptionholds.EnsureSchema,
		EnsureManagedSchema,
	} {
		if err := ensure(ctx, f.store); err != nil {
			t.Fatal(err)
		}
	}
	count := func(db *sql.DB) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	want := count(f.store.DB())
	if want <= 128 {
		t.Fatalf("current fixture did not exceed the old table cap: %d", want)
	}
	bundle := restoreBundle(t, f)
	if _, err := Inspect(ctx, bundle.Path); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "inactive")
	if result, err := Restore(ctx, bundle.Path, dest); err != nil || result.State != "inactive" {
		t.Fatal(result, err)
	}
	db, err := openSnapshot(ctx, filepath.Join(dest, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := count(db); got != want {
		t.Fatalf("table inventory changed: got %d, want %d", got, want)
	}
}

func TestJobsInventoryUTF16PreservesValidProgressAndSummary(t *testing.T) {
	for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
		t.Run(encoding, func(t *testing.T) {
			f, job := jobsInventoryFixtureWithEncoding(t, encoding)
			ctx := t.Context()
			path := "/api/v1/projects/" + f.project + "/jobs/" + job
			progress := strings.Repeat("p", 8192)
			title := strings.Repeat("t", 240)
			body := strings.Repeat("b", 2000)
			f.request(t, "PATCH", path, map[string]any{"expected_revision": 2, "progress": map[string]any{"summary": progress}})
			f.request(t, "PUT", path+"/summary", map[string]any{"expected_job_revision": 3, "expected_revision": 1, "title": title, "body": body})
			current := f.request(t, "GET", path, nil)
			if current["progress"].(map[string]any)["summary"] != progress {
				t.Fatal("current API did not return the exact summary")
			}
			for _, query := range []string{"?collection=jobs", "?collection=jobs&view=cards"} {
				delivery := f.request(t, "GET", "/api/v1/projects/"+f.project+"/delivery"+query, nil)
				var found bool
				for _, raw := range delivery["jobs"].(map[string]any)["items"].([]any) {
					item := raw.(map[string]any)
					if item["id"] != job {
						continue
					}
					found = true
					projected := item["progress"].(map[string]any)
					summary, ok := projected["summary"].(string)
					// Both wire views project the same 240-byte ASCII preview.
					if !ok || len(summary) != 240 || !strings.HasPrefix(progress, summary) || projected["summary_truncated"] != true {
						t.Fatal("delivery did not return a bounded preview of the exact progress")
					}
				}
				if !found {
					t.Fatalf("delivery %s lost the job", query)
				}
			}
			page := f.request(t, "GET", path+"/progress/history?limit=1", nil)
			items := page["items"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["progress"].(map[string]any)["summary"] != progress {
				t.Fatal("history API did not return the exact summary")
			}
			var bytes int
			if err := f.store.DB().QueryRowContext(ctx, "SELECT octet_length(summary) FROM job_progress WHERE job_id=?", job).Scan(&bytes); err != nil || bytes != 2*len(progress) {
				t.Fatalf("not a UTF-16 storage boundary: %d, %v", bytes, err)
			}
			bundle := restoreBundle(t, f)
			if _, err := Inspect(ctx, bundle.Path); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(t.TempDir(), "inactive")
			if result, err := Restore(ctx, bundle.Path, dest); err != nil || result.State != "inactive" {
				t.Fatal(result, err)
			}
			db, err := openSnapshot(ctx, filepath.Join(dest, "firecontroller.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, table := range []string{"job_progress", "job_progress_history", "job_history", "job_summaries", "job_summary_history", "job_change_entries"} {
				q := "SELECT * FROM " + table + " ORDER BY rowid"
				if want, got := restoreRows(t, f.store.DB(), q), restoreRows(t, db, q); len(want) == 0 || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s did not round trip exactly", table)
				}
			}
		})
	}
}

func TestJobsInventoryUTF16PreservesWideProjectHistory(t *testing.T) {
	for _, encoding := range []string{"UTF-16le", "UTF-16be"} {
		t.Run(encoding, func(t *testing.T) {
			f, _ := jobsInventoryFixtureWithEncoding(t, encoding)
			ctx := t.Context()
			const name = "Wide Project History"
			projectID := strings.Repeat("p", 530_000)
			tx, err := f.store.DB().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,?,?,?)", projectID, name, 17770, "synthetic/wide-history"); err != nil {
				t.Fatal(err)
			}
			handle, err := core.AssignProjectHandle(ctx, tx, projectID, name, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			// Use a scoped bearer and the resolved handle, as a normal caller does.
			f.worker = ""
			jobsPath := "/api/v1/projects/" + handle + "/jobs"
			workersPath := "/api/v1/projects/" + handle + "/workers"
			peer := f.request(t, "POST", workersPath, map[string]any{"name": "Retained owner"})["id"].(string)
			f.request(t, "POST", workersPath, map[string]any{"name": "Next worker"})
			f.request(t, "POST", jobsPath, map[string]any{"title": "Other open job"})
			created := f.request(t, "POST", jobsPath, map[string]any{"title": "Wide history", "worker_id": peer})
			delivery := "/api/v1/projects/" + handle + "/delivery"
			for _, singular := range []string{"job", "worker"} {
				collection := singular + "s"
				firstPath := delivery + "?collection=" + collection + "&" + singular + "_limit=1"
				first := f.request(t, "GET", firstPath, nil)[collection].(map[string]any)
				token := first["cursor"].(string)
				next := f.request(t, "GET", firstPath+"&"+singular+"_cursor="+url.QueryEscape(token), nil)[collection].(map[string]any)
				if len(token) > 4096 || len(next["items"].([]any)) != 1 ||
					first["items"].([]any)[0].(map[string]any)["id"] == next["items"].([]any)[0].(map[string]any)["id"] {
					t.Fatal("delivery cursor did not bound and resume after the wide project")
				}
			}
			jobID := created["id"].(string)
			path := jobsPath + "/" + jobID
			f.request(t, "PATCH", path, map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "Native progress"}})
			var storedBytes int
			if err := f.store.DB().QueryRowContext(ctx, "SELECT octet_length(state_json) FROM job_history WHERE project_id=? AND job_id=? AND revision=2", projectID, jobID).Scan(&storedBytes); err != nil || storedBytes <= 1<<20 || storedBytes/2 >= 1<<20 {
				t.Fatalf("fixture did not cross only the encoded UTF-16 limit: %d, %v", storedBytes, err)
			}
			exact := f.request(t, "GET", path+"/history/2", nil)["state"].(map[string]any)
			if exact["project_id"] != projectID || exact["progress"].(map[string]any)["summary"] != "Native progress" {
				t.Fatal("exact read did not preserve the retained project ID and progress")
			}
			items := f.request(t, "GET", path+"/history", nil)["items"].([]any)
			if len(items) != 2 || !reflect.DeepEqual(items[1].(map[string]any)["state"], exact) {
				t.Fatal("paged history did not preserve both retained job states")
			}
			bundle := restoreBundle(t, f)
			if _, err := Inspect(ctx, bundle.Path); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(t.TempDir(), "inactive")
			if result, err := Restore(ctx, bundle.Path, dest); err != nil || result.State != "inactive" {
				t.Fatal(result, err)
			}
			db, err := openSnapshot(ctx, filepath.Join(dest, "firecontroller.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, table := range []string{"projects", "job_history"} {
				q := "SELECT * FROM " + table + " ORDER BY rowid"
				if want, got := restoreRows(t, f.store.DB(), q), restoreRows(t, db, q); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s did not round trip exactly", table)
				}
			}
		})
	}
}

func TestJobsInventoryPreservesOpaqueSummaryWorker(t *testing.T) {
	f, job := jobsInventoryFixture(t)
	const workerID = "legacy%dispatcher"
	if _, err := f.store.DB().ExecContext(t.Context(), "INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.project, workerID, "Retained Dispatcher"); err != nil {
		t.Fatal(err)
	}
	f.worker = workerID
	path := "/api/v1/projects/" + f.project + "/jobs/" + job + "/summary"
	f.request(t, "PUT", path, map[string]any{"expected_job_revision": 2, "expected_revision": 1, "title": "Opaque attribution", "body": "Keep the authenticated worker identity."})
	if row := f.request(t, "GET", path+"/history/2", nil); row["worker_id"] != workerID {
		t.Fatal("exact history discarded worker attribution", row)
	}
	page := f.request(t, "GET", path+"/history?limit=1", nil)
	if row := page["items"].([]any)[0].(map[string]any); row["worker_id"] != workerID {
		t.Fatal("paged history discarded worker attribution", row)
	}
	bundle := restoreBundle(t, f)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "inactive")
	if result, err := Restore(t.Context(), bundle.Path, dest); err != nil || result.State != "inactive" {
		t.Fatal(result, err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(dest, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const query = "SELECT worker_id FROM job_summary_history WHERE job_id=? AND revision=2"
	var got string
	if err := db.QueryRowContext(t.Context(), query, job).Scan(&got); err != nil || got != workerID {
		t.Fatal("restore changed worker attribution", got, err)
	}
}

func TestTypedWaitAuditCatalogCreateInspectInactiveRestore(t *testing.T) {
	ctx := t.Context()
	f, j := jobsInventoryFixture(t)
	// Model a pre-v1 source before the new runtime installer is called.
	if _, err := f.store.DB().ExecContext(ctx, "DROP TABLE job_typed_wait_audit_v1; DELETE FROM metadata WHERE key=?", "schema:"+jobs.TypedWaitAuditDomain); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSource(ctx, f.dir); err != nil {
		t.Fatal("predecessor without audit domain should remain admissible", err)
	}
	for range 2 {
		if err := jobs.EnsureTypedWaitAuditSchema(ctx, f.store); err != nil {
			t.Fatal("private owner install and reopen must succeed", err)
		}
	}
	reason := []byte(strings.Repeat("\u5b57&", 1024))
	digest := sha256.Sum256(reason)
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	seq, err := core.AppendEventSequence(ctx, tx, core.Scope{ProjectID: f.project, PrincipalID: f.worker},
		"job.blocker_cleared", j, 2, map[string]string{
			"blocker_id": "blocker_fixture", "reason_storage": "v1", "reason_sha256": hex.EncodeToString(digest[:]),
		})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO job_typed_wait_audit_v1 VALUES(?,?)`, seq, reason); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	bundle, err := CreateFromDirectory(ctx, f.dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal("create", err)
	}
	if _, err = Inspect(ctx, bundle.Path); err != nil {
		t.Fatal("inspect", err)
	}
	dest := filepath.Join(t.TempDir(), "inactive")
	if got, err := Restore(ctx, bundle.Path, dest); err != nil || got.State != "inactive" {
		t.Fatal("inactive restore", got, err)
	}
	db, err := openSnapshot(ctx, filepath.Join(dest, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got []byte
	var gotSequence int64
	if err = db.QueryRowContext(ctx, "SELECT event_sequence,reason FROM job_typed_wait_audit_v1").Scan(&gotSequence, &got); err != nil ||
		gotSequence != seq || !reflect.DeepEqual(got, reason) {
		t.Fatal("inactive restore changed sequence or reason bytes", err)
	}

	// Neither installed and incomplete nor an unstamped side schema can be
	// treated as a legacy clean snapshot. No path may activate or repair it.
	requireInvalid := func() {
		t.Helper()
		var failure *core.Error
		bundle, err := CreateFromDirectory(ctx, f.dir, filepath.Join(t.TempDir(), "invalid-bundles"))
		if !errors.As(err, &failure) || failure.Code != "backup_invalid" || bundle.State == "complete" {
			t.Fatal("invalid audit source must never publish a verified bundle", bundle.State, err)
		}
	}
	if _, err = f.store.DB().ExecContext(ctx, "DELETE FROM job_typed_wait_audit_v1 WHERE event_sequence=?", seq); err != nil {
		t.Fatal(err)
	}
	requireInvalid()
	if _, err = f.store.DB().ExecContext(ctx, "DROP TABLE job_typed_wait_audit_v1; DELETE FROM metadata WHERE key=?", "schema:"+jobs.TypedWaitAuditDomain); err != nil {
		t.Fatal(err)
	}
	requireInvalid()
	if err := jobs.EnsureTypedWaitAuditSchema(ctx, f.store); err == nil {
		t.Fatal("migration must not adopt preexisting unattached audit marker")
	}
	var occupied int
	if err := f.store.DB().QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name=?", jobs.TypedWaitAuditTable).Scan(&occupied); err != nil || occupied != 0 {
		t.Fatal("failed install left a table", occupied, err)
	}
}
