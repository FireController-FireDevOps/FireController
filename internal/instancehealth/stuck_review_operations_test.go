package instancehealth

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

func TestTypedStuckFaultUsesRetainedIdentity(t *testing.T) {
	project, other := "project_"+strings.Repeat("a", 32), "project_"+strings.Repeat("b", 32)
	worker := "worker_" + strings.Repeat("c", 32)
	attempt, stale := "review_attempt_"+strings.Repeat("d", 32), "review_attempt_"+strings.Repeat("e", 32)
	_, identity := healthidentity.Report(project, worker, "controller_fault", attempt)
	for _, tc := range []struct {
		name, subject, state, proof string
		want                        bool
	}{
		{"matched", project + "/" + worker + "/" + attempt, "open", identity, true},
		{"other project", other + "/" + worker + "/" + attempt, "open", identity, false},
		{"stale under current identity", project + "/" + worker + "/" + stale, "open", identity, false},
		{"automatic", project + "/" + worker + "/" + attempt, "open", "", false},
		{"resolved", project + "/" + worker + "/" + attempt, "resolved", identity, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := typedStuckFault(Issue{Kind: "controller_fault", State: tc.state, Subject: tc.subject}, tc.proof)
			if ok != tc.want || ok && got != (stuckFaultKey{project, attempt}) {
				t.Fatalf("proof projected as %#v, matched %v", got, ok)
			}
		})
	}
}
