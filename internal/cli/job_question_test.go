package cli

import "testing"

func TestJobQuestionParsing(t *testing.T) {
	ask := []string{"job-one", "--key", "key", "--whole-job", "--question", "Which?", "--option", "a", "--option", "b", "--recommended", "b", "--attach", "file-one"}
	got, ok := parseJobQuestion("ask", ask)
	if !ok || !got.ask.WholeJob || len(got.ask.Files) != 1 || got.ask.Recommended != "b" {
		t.Fatal(got, ok)
	}
	if _, ok := parseJobQuestion("ask", append(ask, "--held-step", "publish")); ok {
		t.Fatal("accepted two scopes")
	}
	move := []string{"job-one", "q", "--key", "key", "--expect-revision", "3", "--send-to", "Sam"}
	got, ok = parseJobQuestion("question", move)
	if !ok || got.question.ForUser != "Sam" || got.question.ExpectedRevision != 3 {
		t.Fatal(got, ok)
	}
	if _, ok := parseJobQuestion("question", append(move, "--accept")); ok {
		t.Fatal("accepted two actions")
	}
}
