package backup

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestJobProgressBackupRoundTripPreservesIndependentHistory(t *testing.T) {
	f := newRestoreFixture(t)
	jobs := restoreRows(t, f.store.DB(), `SELECT id FROM jobs LIMIT 1`)
	jobID := jobs[0][0].(string)
	base := "/api/v1/projects/" + f.project + "/jobs/" + jobID
	f.request(t, "PATCH", base, map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "Independent retained progress <literal> 雪", "evidence": []string{"ref-first", "ref-second"}}})
	f.request(t, "PUT", base+"/checklist", map[string]any{"expected_job_revision": 2, "expected_revision": 0, "items": []map[string]any{{"id": "stable-one", "text": "Initial plan", "done": false}, {"id": "stable-two", "text": "Next plan", "done": true}}})
	f.request(t, "PUT", base+"/checklist", map[string]any{"expected_job_revision": 2, "expected_revision": 1, "items": []map[string]any{{"id": "stable-two", "text": "Next plan", "done": false}}})
	blocker := f.request(t, "POST", "/api/v1/projects/"+f.project+"/jobs", map[string]any{"title": "Retained prerequisite", "status": "active"})["id"].(string)
	f.request(t, "PATCH", base, map[string]any{"expected_revision": 2, "add_blocker": map[string]any{"kind": "job", "job_id": blocker}})
	if edges := restoreRows(t, f.store.DB(), `SELECT 1 FROM job_typed_blockers`); len(edges) != 1 {
		t.Fatal("round trip requires a real persisted dependency")
	}
	for _, table := range []string{"job_progress", "job_progress_history"} {
		var summary, evidence string
		err := f.store.DB().QueryRow(`SELECT summary,evidence_json FROM `+table+` WHERE project_id=? AND job_id=?`, f.project, jobID).Scan(&summary, &evidence)
		if err != nil || summary != "Independent retained progress <literal> 雪" || evidence != `["ref-first","ref-second"]` {
			t.Fatal("expected retained progress missing", table, err)
		}
	}
	at := "2026-12-22T00:00:00Z"
	for _, row := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users(id,name,created_at,actor_id) VALUES('user_kept','Sam',?,?)`, []any{at, f.principal}},
		{`INSERT INTO user_logins(principal_id,user_id,linked_at) VALUES(?,'user_kept',?)`, []any{f.principal, at}},
		{`INSERT INTO job_visitors(project_id,job_id) VALUES(?,?)`, []any{f.project, jobID}},
		{`INSERT INTO job_requesters(project_id,job_id,user_id,worker_id,actor_id,set_at) VALUES(?,?,'user_kept',?,?,?)`, []any{f.project, jobID, f.worker, f.principal, at}},
		{`INSERT INTO job_questions(project_id,id,job_id,worker_id,actor_id,user_id,question,detail,options_json,recommended,held_step,blocker_id,state,revision,created_at,updated_at)
			VALUES(?,'question_kept',?,?,?,'user_kept','Which <look>?','','["A","B"]','A','Pick it','','answered',2,?,?)`, []any{f.project, jobID, f.worker, f.principal, at, at}},
		{`INSERT INTO job_files VALUES(?,?,'file_kept','question_kept',?,?,'picture','image/png','The <look>',1,1,3,?,x'00ff0a')`, []any{f.project, jobID, f.worker, f.principal, at}},
		{`INSERT INTO job_question_replies(project_id,question_id,writer,user_id,worker_id,actor_id,body,message_id,created_at) VALUES(?,'question_kept','user','user_kept','',?,'A','',?)`, []any{f.project, f.principal, at}},
		{`INSERT INTO user_devices(id,user_id,principal_id,endpoint,public_key,auth_secret,origin,silent,created_at) VALUES('device_kept','user_kept',?,'https://web.push.apple.com/kept','key','secret','https://controller.example',0,?)`, []any{f.principal, at}},
		{`INSERT INTO question_pushes(project_id,question_id,device_id,due_at,created_at) VALUES(?,'question_kept','device_kept',1,1)`, []any{f.project}},
		{`INSERT INTO job_finish VALUES(?,?,'It is <live>',1,'Shipped','Opened it',?,?,?,'matches','Same',?,?,'Finish <it>',?,'','','','','','',0)`, []any{f.project, jobID, f.worker, f.worker, at, f.worker, at, f.worker}},
		{`INSERT INTO job_log(project_id,job_id,job_revision,kind,actor_id,worker_id,body,detail,created_at) VALUES(?,?,1,'done_when',?,?,'It is <live>','',?)`, []any{f.project, jobID, f.principal, f.worker, at}},
	} {
		if _, err := f.store.DB().Exec(row.query, row.args...); err != nil {
			t.Fatal(err)
		}
	}
	tables := []string{"users", "user_devices", "question_pushes", "user_logins", "job_requesters", "job_visitors", "job_questions", "job_files", "job_question_replies", "job_finish", "job_log", "jobs", "job_typed_blockers", "job_history", "job_progress", "job_progress_history", "job_checkpoints", "job_updates", "job_checklists", "job_checklist_history", "events", "receipts"}
	original := map[string][][]any{}
	for _, name := range tables {
		original[name] = restoreRows(t, f.store.DB(), `SELECT * FROM `+name)
	}
	bundle, err := Create(t.Context(), f.store, f.dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	immutable := restoreTree(t, bundle.Path)
	if _, err = Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal("jobs3 inspection failed", err)
	}
	destination := filepath.Join(t.TempDir(), "restored")
	if _, err = Restore(t.Context(), bundle.Path, destination); err != nil {
		t.Fatal("jobs3 restore failed", err)
	}
	for _, name := range tables {
		if !reflect.DeepEqual(original[name], generationRead(t, destination, `SELECT * FROM `+name)) {
			t.Fatal("independent progress or receipt history changed", name)
		}
		if !reflect.DeepEqual(original[name], restoreRows(t, f.store.DB(), `SELECT * FROM `+name)) {
			t.Fatal("backup changed source", name)
		}
	}
	if !reflect.DeepEqual(immutable, restoreTree(t, bundle.Path)) {
		t.Fatal("inspection/restore modified immutable bundle")
	}
}
