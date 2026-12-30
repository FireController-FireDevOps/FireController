package client_test

import (
	"net/http/httptest"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestJobQuestionsRealClient(t *testing.T) {
	f := newMutationFixture(t)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	c := f.newClient(t, f.admin, f.sender, server.URL)
	job, err := c.CreateJob(t.Context(), "question-job", client.CreateJobRequest{Title: "Paint"})
	if err != nil {
		t.Fatal(err)
	}
	asked, err := c.AskJobQuestion(t.Context(), "ask", job.ID, client.AskJobQuestionRequest{Question: "Which?", Options: []string{"Red", "Blue"}, Recommended: "Blue", HeldStep: "Paint"})
	if err != nil {
		t.Fatal(err)
	}
	page, err := c.JobQuestions(t.Context(), client.JobQuestionsOptions{JobID: job.ID, State: "open"})
	if err != nil || len(page.Items) != 1 || page.Items[0].QuestionID != asked.ID || page.Items[0].AnsweredAt != "" || page.Items[0].AsRecommended != nil {
		t.Fatalf("unanswered: %+v %v", page, err)
	}
	for _, statement := range []string{
		`INSERT INTO users(id,name,created_at,actor_id) VALUES('user_sam','Sam','2026-12-30T00:00:00Z','')`,
		`INSERT INTO job_question_replies(project_id,question_id,writer,user_id,worker_id,actor_id,body,message_id,created_at) SELECT project_id,id,'user','user_sam','','','Blue','',updated_at FROM job_questions`,
		`UPDATE job_questions SET state='answered',taken_by='user_sam'`,
	} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	page, err = c.JobQuestions(t.Context(), client.JobQuestionsOptions{Person: "Sam", Since: "2026-01-01T00:00:00+13:00"})
	if err != nil || len(page.Items) != 1 || page.Items[0].Answer != "Blue" || page.Items[0].UserName != "Sam" || page.Items[0].JobTitle != "Paint" || page.Items[0].AsRecommended == nil || !*page.Items[0].AsRecommended {
		t.Fatalf("answered: %+v %v", page, err)
	}
	for _, bad := range []client.JobQuestionsOptions{{State: "settled"}, {Since: "today"}, {PageOptions: client.PageOptions{Limit: 101}}} {
		if _, err := c.JobQuestions(t.Context(), bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
