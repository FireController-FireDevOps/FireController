package cli

import "testing"

func TestChecklistItemLiteralDashPrefixedID(t *testing.T) {
	const job = "job_0123456789abcdef0123456789abcdef"
	options := []string{"jobs", "checklist-item", "--expect-checklist-revision", "1", "--key", "finish-check", "--done", "true"}
	call, ok := parseInvocation(append(options, "--", job, "-review"))
	if !ok || call.mutation == nil {
		t.Fatal("literal checklist item was not parsed")
	}
	request := call.mutation
	if request.id != job || request.itemID != "-review" || request.key != "finish-check" ||
		request.checklistItem.ExpectedRevision != 1 || !request.checklistItem.Done {
		t.Fatalf("wrong checklist item request: %+v", request)
	}
	if _, ok := parseInvocation(append(options, job, "-review")); ok {
		t.Fatal("dash-prefixed checklist item was accepted without the end-of-options marker")
	}
}
