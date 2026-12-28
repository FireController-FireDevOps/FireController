package client

import (
	"strings"
	"testing"
)

func TestJobFinishAndWorkReadCompatibility(t *testing.T) {
	if !validJobFinish(nil) || !validJobWork(nil) {
		t.Fatal("missing optional fields rejected")
	}
	f := &JobFinish{DoneWhen: "Published", Versions: []JobDoneWhenVersion{}, ClosedAs: "done"}
	if !validJobFinish(f) {
		t.Fatal("valid finish rejected")
	}
	f.Check = &JobCheck{Note: "ok", WorkerID: "one", CreatedAt: "2026-12-01T00:00:00Z"}
	if validJobFinish(f) {
		t.Fatal("check without result accepted")
	}
	w := &JobWork{State: "nobody", Reason: "unassigned", LastMovedAt: "2026-12-01T00:00:00Z"}
	if !validJobWork(w) {
		t.Fatal("valid work rejected")
	}
	w.State = "working"
	if validJobWork(w) {
		t.Fatal("unassigned and working accepted")
	}
	if ValidateAddJobFile(AddJobFileRequest{Caption: "text", Data: strings.Repeat("a", 3<<20)}) == nil {
		t.Fatal("oversize file accepted")
	}
}
