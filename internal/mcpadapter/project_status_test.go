package mcpadapter

import (
	"slices"
	"testing"
)

func TestProjectStatusToolArguments(t *testing.T) {
	got, err := projectStatusArguments("review_progress_read", []byte(`{"pull_numbers":[41,42.0]}`))
	if err != nil || !slices.Equal(got.projectStatus.pulls, []int64{41, 42}) {
		t.Fatalf("progress: %+v %v", got.projectStatus, err)
	}
	got, err = projectStatusArguments("job_changes_list", []byte(`{"days":7}`))
	if err != nil || got.projectStatus.days != 7 {
		t.Fatalf("changes: %+v %v", got.projectStatus, err)
	}
	got, err = projectStatusArguments("job_questions_list", []byte(`{"person":"Sam","since":"2026-12-31T00:00:00Z","state":"replied","limit":5}`))
	if q := got.projectStatus; err != nil || q.questions.Person != "Sam" || q.questions.State != "replied" || q.questions.Limit != 5 {
		t.Fatalf("questions: %+v %v", got.projectStatus, err)
	}
	for _, bad := range []string{`{"state":"settled"}`, `{"since":"yesterday"}`, `{"limit":0}`, `{"job_id":"../x"}`} {
		if _, err := projectStatusArguments("job_questions_list", []byte(bad)); err == nil {
			t.Errorf("accepted questions %s", bad)
		}
	}
	for _, name := range []string{"review_next_read", "health_stuck_work_list", "backup_health_read", "health_computers_list", "job_changes_list", "job_questions_list", "worker_inboxes_list"} {
		for _, empty := range []string{"", "{}"} {
			if _, err := projectStatusArguments(name, []byte(empty)); err != nil {
				t.Errorf("%s refused %q", name, empty)
			}
		}
		if _, err := projectStatusArguments(name, []byte(`{"unknown":1}`)); err == nil {
			t.Errorf("%s accepted an unknown field", name)
		}
	}
	for _, bad := range []string{`{}`, `{"pull_numbers":[]}`, `{"pull_numbers":[1,1]}`, `{"pull_numbers":[0]}`, `{"pull_numbers":["1"]}`, `{"pull_numbers":[1.5]}`, `{"pull_numbers":null}`} {
		if _, err := projectStatusArguments("review_progress_read", []byte(bad)); err == nil {
			t.Errorf("progress accepted %s", bad)
		}
	}
	for _, bad := range []string{`{"days":0}`, `{"days":31}`, `{"days":null}`} {
		if _, err := projectStatusArguments("job_changes_list", []byte(bad)); err == nil {
			t.Errorf("changes accepted %s", bad)
		}
	}
}

func TestHealthIssuesListPages(t *testing.T) {
	got, err := healthArguments("health_issues_list", []byte(`{"cursor":"next","all":true}`))
	if err != nil || !got.health.paged || got.health.cursor != "next" || !got.health.all {
		t.Fatalf("cursor: %+v %v", got.health, err)
	}
	if got, err = healthArguments("health_issues_list", []byte(`{"page":true}`)); err != nil || !got.health.paged {
		t.Fatalf("page: %+v %v", got.health, err)
	}
	for name, bad := range map[string]string{"health_issues_list": `{"cursor":""}`, "health_settings_read": `{"page":true}`} {
		if _, err := healthArguments(name, []byte(bad)); err == nil {
			t.Errorf("%s accepted %s", name, bad)
		}
	}
}
