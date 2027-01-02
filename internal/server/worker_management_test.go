package server_test

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
)

func TestWorkerManagementPage(t *testing.T) {
	f, project, actor, target := retirementFixture(t)
	if err := opvars.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + project
	writer := "management-writer"
	f.grant(t, project, writer, true)
	read := func(query, worker string) client.Page[client.Worker] {
		t.Helper()
		w := request(f.handler, "GET", base+"/workers"+query, writer, "", worker, "")
		var page client.Page[client.Worker]
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return page
	}
	get := func(view string) client.Worker {
		t.Helper()
		page := read("?view="+view, actor)
		if len(page.Items) != 1 || page.Items[0].ID != target || page.Items[0].Management == nil || !page.Items[0].Management.ValidFor(view) {
			t.Fatalf("%s: %+v", view, page)
		}
		return page.Items[0]
	}
	if page := read("", actor); len(page.Items) != 2 || page.Items[0].Management != nil {
		t.Fatal(page)
	}
	page := read("?view=free&limit=1", actor)
	if len(page.Items) != 1 || !page.HasMore || page.Cursor == "" {
		t.Fatal(page)
	}
	cursor := url.QueryEscape(page.Cursor)
	if next := read("?view=free&limit=1&cursor="+cursor, actor); len(next.Items) != 1 || next.HasMore || next.Items[0].ID == page.Items[0].ID {
		t.Fatal(next)
	}
	for _, q := range []string{"?view=no", "?view=", "?view=free&include_retired=true", "?cursor=" + cursor, "?view=management&cursor=" + cursor} {
		require(t, request(f.handler, "GET", base+"/workers"+q, writer, "", actor, ""), 400)
	}
	create := func(path string, body map[string]any) string {
		return retirementJSON(t, f, "POST", base+path, writer, actor, body, 201)["id"].(string)
	}
	job := create("/jobs", map[string]any{"worker_id": target, "title": "One task"})
	if m := get("working").Management; m.Active != 1 || m.CanRetire || !slices.Equal(m.JobIDs, []string{job}) {
		t.Fatal(m)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE jobs SET created_at='2000-01-01T00:00:00Z' WHERE project_id=? AND id=?`, project, job)
	exec(`UPDATE job_wait_clocks SET quiet_since_unix=1 WHERE project_id=? AND job_id=?`, project, job)
	if m := get("quiet").Management; m.Quiet != 1 {
		t.Fatal(m)
	}
	exec(`INSERT INTO job_usage_holds(project_id,job_id,started_unix,until_unix) VALUES(?,?,unixepoch()-60,unixepoch()+240)`, project, job)
	if m := get("waiting").Management; m.Quiet != 0 {
		t.Fatal(m)
	}
	exec(`DELETE FROM job_usage_holds WHERE project_id=? AND job_id=?`, project, job)
	exec(`INSERT INTO job_typed_blockers(project_id,job_id,id,kind,detail) VALUES(?,?,'test','ci','build')`, project, job)
	if m := get("waiting").Management; m.Quiet != 0 || !slices.Equal(m.WaitingOn, []string{"ci"}) {
		t.Fatal(m)
	}
	exec(`DELETE FROM job_typed_blockers WHERE project_id=? AND job_id=?`, project, job)
	exec(`INSERT INTO worker_pause_state(project_id,worker_id,revision,paused,reason) VALUES(?,?,1,1,'break')`, project, target)
	if m := get("paused").Management; !m.Paused {
		t.Fatal(m)
	}
	exec(`DELETE FROM worker_pause_state WHERE project_id=? AND worker_id=?`, project, target)
	exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,1,'codex','pc','chat','test',?,'2026-01-01T00:00:00Z')`, project, target, actor)
	exec(`INSERT INTO worker_host_wake_claims(project_id,worker_id,generation) VALUES(?,?,1)`, project, target)
	finishJob(t, f, base, writer, actor, job)
	// A pre-type worker still uses the launch heuristic.
	exec(`DELETE FROM worker_lifecycles WHERE project_id=? AND worker_id=?`, project, target)
	exec(`INSERT INTO worker_launches(project_id,id,instance_id,worker_id,job_id,host,kind,state,launch_json,created_unix) VALUES(?,'test',?,?,?,'pc','codex','started','',1)`, project, f.store.InstanceID(), target, job)
	exec(`INSERT INTO worker_role_briefs(project_id,worker_id,revision,body,actor_id,actor_worker_id,updated_at) VALUES(?,?,1,'Task','test',?,'2026-01-01T00:00:00Z')`, project, target, actor)
	if m := get("finished").Management; !m.CanRetire || m.LastJobChange == "" || m.Connection != "unknown" || m.ChatArchive != "wake_helper" {
		t.Fatal(m)
	}
	create("/messages", map[string]any{"recipient_worker_id": target, "body": "Inbox"})
	if m := get("finished").Management; m.MessagesToForward != 1 || !m.CanRetire {
		t.Fatal(m)
	}
	if self := read("?view=blocked", target); len(self.Items) != 1 || !slices.Contains(self.Items[0].Management.RetirementBlockers, "no_forwarding_destination") {
		t.Fatal(self)
	}
	note := func(w, j, phase string) string {
		return create("/notes", map[string]any{"worker_id": w, "job_id": j, "body": "Reminder", "phase": phase, "kind": "reminder"})
	}
	note(target, "", "friction")
	note("", job, "")
	for i := 0; i < 5; i++ {
		note(target, "", "")
	}
	m := get("blocked").Management
	preview := retirementStatus(t, f, base+"/workers/"+target+"/retirement", writer)
	if m.PendingNotes != 6 || m.PendingNotes != preview.Blockers.Notes.Count || !slices.Equal(m.NoteIDs, preview.Blockers.Notes.IDs[:5]) || m.CanRetire {
		t.Fatal(m, preview)
	}
	exec(`UPDATE worker_role_briefs SET revision=2 WHERE project_id=? AND worker_id=?`, project, target)
	if len(read("?view=blocked", actor).Items) != 0 {
		t.Fatal("repurposed worker offered for retirement")
	}
	exec(`INSERT INTO project_roles(project_id,role,worker_id,revision,actor_id,updated_at) VALUES(?,'coordinator',?,1,'test','2026-01-01T00:00:00Z')`, project, target)
	if m := get("assigned").Management; !slices.Equal(m.Roles, []string{"coordinator"}) {
		t.Fatal(m)
	}
}
