package reviewexec

import (
	"context"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestRunSelectionRetainsCompleteFrontBeyondMergedPredecessors(t *testing.T) {
	queue := make([]int64, 101)
	for i := range queue {
		queue[i] = int64(i + 1)
	}
	f := selectionFixtureWithQueue(t, queue)
	tail := queue[len(queue)-1]
	reader := &refreshTestReader{pull: func(_ context.Context, _ string, number int64) (reviewprovider.Pull, error) {
		p := reviewprovider.Pull{
			Number: number, RepositoryID: 801, State: "open",
			HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40),
			BaseRef: "main", ChangedFiles: 1,
		}
		if number != tail {
			p.State, p.Merged = "closed", true
		}
		return p, nil
	}}
	r, _ := selectionEnqueue(t, f, "retain-long-front", "hosted", &tail)
	selectionNext(t, f, reader)
	selected := selectionRead(t, f, r.ID)
	if selected.State != "selected" || selected.OperationID == "" {
		t.Fatalf("expected selected tail behind merged predecessors, got %+v", selected)
	}

	frame, found, err := readFrontFrame(t.Context(), f.store.DB(), attemptProject, "hosted")
	if err != nil || !found || !frame.complete || frame.sourceReason != "" || len(frame.prefix) != len(queue) {
		t.Fatalf("expected complete retained front of %d, got found=%v complete=%v reason=%q prefix=%d err=%v",
			len(queue), found, frame.complete, frame.sourceReason, len(frame.prefix), err)
	}
	for i, pull := range frame.prefix {
		if pull.Number != queue[i] || (i < len(queue)-1 && (pull.State != "closed" || !pull.Merged)) {
			t.Fatalf("retained predecessor order or lifecycle differs at index %d: %+v", i, pull)
		}
	}
	last := frame.prefix[len(frame.prefix)-1]
	if last.State != "open" || last.Merged {
		t.Fatalf("expected open tail, got %+v", last)
	}
}
