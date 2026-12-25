package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func TestV7AdvanceStampsBackfillsRetainedJobChanges(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "source")
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := ensureDaemonStorage(ctx, store, true); err != nil {
		t.Fatal(err)
	}
	template, err := core.Open(ctx, filepath.Join(t.TempDir(), "template"))
	if err != nil {
		t.Fatal(err)
	}
	defer template.Close()
	if err := ensureDaemonStorage(ctx, template, true); err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	mux := server.New(store, server.WithRepositoryResolver(func(context.Context, string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 991, FullName: "synthetic/v7"}, nil
	}))
	jobs.Register(mux, store)
	call := func(method, path, worker string, body any, want int) map[string]any {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(data))
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		r.Header.Set("X-FC-Instance", store.InstanceID())
		r.Header.Set("X-FC-Worker", worker)
		r.Header.Set("Idempotency-Key", core.NewID("v7-test"))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	project := call("POST", "/api/v1/projects", "", map[string]any{"name": "Retained project", "repository": "synthetic/v7"}, 200)["id"].(string)
	base := "/api/v1/projects/" + project
	worker := call("POST", base+"/workers", "", map[string]any{"name": "Retained worker"}, 200)["id"].(string)
	job := call("POST", base+"/jobs", worker, map[string]any{"title": "Retained job", "status": "active"}, 201)["id"].(string)
	for i, note := range [][2]string{{"Old title", "old body"}, {"", ""}, {"New title", "first"}, {"Other title", "other"}, {"New title", "corrected"}} {
		call("PUT", base+"/jobs/"+job+"/summary", worker, map[string]any{"expected_job_revision": 1, "expected_revision": i, "title": note[0], "body": note[1]}, 200)
	}
	gapJob := call("POST", base+"/jobs", worker, map[string]any{"title": "Pruned job", "status": "active"}, 201)["id"].(string)
	for i, note := range [][2]string{{"Unknown old title", "old"}, {"Pruned title", "gone"}, {"Surviving title", "first"}, {"Surviving title", "corrected"}} {
		call("PUT", base+"/jobs/"+gapJob+"/summary", worker, map[string]any{"expected_job_revision": 1, "expected_revision": i, "title": note[0], "body": note[1]}, 200)
	}
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Model applyV7Catalog's output: the target table exists but its
	// retained-history projection and new domain stamp are absent.
	if _, err := tx.ExecContext(ctx, "DELETE FROM job_change_entries; DELETE FROM metadata WHERE key='schema:job_change_entries'"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM job_summary_history WHERE project_id=? AND job_id=? AND revision=2", project, gapJob); err != nil {
		t.Fatal(err)
	}
	retained := func() string {
		t.Helper()
		var value string
		if err := tx.QueryRowContext(ctx, `SELECT json_array(
  (SELECT json_group_array(json_array(project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at)) FROM (SELECT * FROM job_summary_history ORDER BY project_id,job_id,revision)),
  (SELECT json_group_array(json_array(project_id,job_id,revision,job_revision,title,body,actor_id,worker_id,created_at)) FROM (SELECT * FROM job_summaries ORDER BY project_id,job_id)))`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := retained()
	if err := advanceV7DomainStamps(ctx, tx, template.DB()); err != nil {
		t.Fatal(err)
	}
	if err := backup.ValidateInstalledV7Destination(ctx, tx); err != nil {
		t.Fatalf("destination rejected retained job changes: %v", err)
	}
	if after := retained(); before != after {
		t.Fatal("retained authored source changed")
	}
	changes, err := jobs.ReadChanges(ctx, tx, project, time.Now().AddDate(0, 0, -14))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var expectedDate string
	if err := tx.QueryRowContext(ctx, "SELECT created_at FROM job_summary_history WHERE project_id=? AND job_id=? AND revision=3", project, gapJob).Scan(&expectedDate); err != nil {
		t.Fatal(err)
	}
	for _, c := range changes {
		got[c.Title] = c.Body
		if c.JobID == gapJob {
			if c.At != expectedDate || !c.AtIsLatestPossibleStart {
				t.Fatalf("uncertain date not preserved: %+v", c)
			}
		} else if c.AtIsLatestPossibleStart {
			t.Fatalf("retained clear should prove epoch: %+v", c)
		}
	}
	if want := map[string]string{"New title": "corrected", "Other title": "other", "Surviving title": "corrected"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("changes=%v want=%v", got, want)
	}
}
