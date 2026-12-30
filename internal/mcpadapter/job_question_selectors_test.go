package mcpadapter

import "testing"

func TestJobQuestionAndFileSelectors(t *testing.T) {
	const head = `{"job_id":"job-one","idempotency_key":"key",`
	ask, err := jobQuestionArguments(jobQuestionAskTool, []byte(head+`"question":"Which?", "held_step":"publish", "options":["a","b"],"recommended":"a","files":["file-one"]}`))
	if err != nil || ask.id != "job-one" || ask.ask.HeldStep != "publish" || len(ask.ask.Files) != 1 || ask.ask.Recommended != "a" {
		t.Fatal(ask, err)
	}
	for _, suffix := range []string{`"question":"Which?","whole_job":true,"held_step":"publish"`, `"question":"Which?","Whole_Job":true`, `"question":"Which?","whole_job":true,"whole_job":false`, `"question":"Which?","whole_job":true,"JobID":"job-two"`, `"question":"Which?","whole_job":true,"files":["one","one"]`} {
		if _, err := jobQuestionArguments(jobQuestionAskTool, []byte(head+suffix+"}")); err == nil {
			t.Fatal(suffix)
		}
	}
	upd, err := jobQuestionArguments(jobQuestionUpdateTool, []byte(head+`"question_id":"q","action":"withdraw","text":"Solved","expected_revision":4}`))
	if err != nil || upd.itemID != "q" || upd.question.ExpectedRevision != 4 || upd.question.Text != "Solved" {
		t.Fatal(upd, err)
	}
	f, err := jobFileArguments(jobFileAddTool, []byte(head+`"caption":"test","html":"test"}`))
	if err != nil || f.file.Data != "dGVzdA==" {
		t.Fatal(f, err)
	}
	if _, err := jobFileArguments(jobFileAddTool, []byte(head+`"caption":"test","html":"test","image_base64":"dGVzdA=="}`)); err == nil {
		t.Fatal("accepted two file bodies")
	}
}
