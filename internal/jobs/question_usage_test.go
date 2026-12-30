package jobs_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestQuestionCodexWaitFollowsAssignee(t *testing.T) {
	f := newQuestionFixture(t)
	if err := instancehealth.EnsureSchema(context.Background(), f.store); err != nil {
		t.Fatal(err)
	}
	user := f.login(f.admin, f.project)
	base := "/api/v1/projects/" + f.project
	f.want(f.browse(user, "POST", base+"/my-profile", map[string]any{"name": "Sam"}), 200, "")
	job := f.job("", "active")
	id := f.ask(job, map[string]any{"question": "Go on?", "options": []string{"Yes", "No"}, "whole_job": true})
	now := time.Now().UTC()
	raw, err := json.Marshal(computers.Record{Seen: now, State: computers.OK, Codex: &computers.CodexUsage{Sampled: now.Unix(), Reached: true, Held: true, Windows: []computers.UsageWindow{}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec("INSERT INTO computers(project_id,host,held,record_json) VALUES(?,'desk',0,?)", f.project, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DB().Exec(`INSERT INTO worker_wake_locations(project_id,worker_id,revision,kind,host,target,actor_id,actor_worker_id,claimed_at) VALUES(?,?,1,'codex','desk','thread','','','')`, f.project, f.builder); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		body := f.want(f.browse(user, "GET", base+"/my-questions", nil), 200, "").Body.String()
		if !strings.Contains(body, id) || strings.Contains(body, "hold_until") != want {
			t.Fatal(body)
		}
	}
	check(false)
	_, current := f.question(job, id)
	f.want(f.agent("PATCH", "/jobs/"+job, f.asker, map[string]any{"expected_revision": current.Revision, "worker_id": f.builder}), 200, "")
	check(true)
}
