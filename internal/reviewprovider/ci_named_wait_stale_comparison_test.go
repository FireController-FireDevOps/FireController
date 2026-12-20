package reviewprovider

import (
	"strings"
	"testing"
	"time"
)

// Even matching old run/attempt/suite/check and a satisfied required gate on the
// old merge must not qualify a named watch after the tested base parent changes.
func TestF3RejectsStaleMergeAfterBaseParentMoves(t *testing.T) {
	first, request := namedWaitProofFixture(true, 0)
	last, _ := namedWaitProofFixture(true, time.Second)
	for _, observation := range []*CIObservation{&first, &last} {
		observation.Authority.Checks = []RequiredCheck{{Context: request.checkName, AppID: request.checkApp}}
		gate, err := AssessRequiredCI(observation.Authority, *observation.Results, *observation.Actions, observation.Attempts)
		if err != nil || gate.State != "satisfied" {
			t.Fatalf("baseline exact required check not satisfied: %s: %v", gate.State, err)
		}
	}
	registered := namedWaitIdentity{job: 70, check: 1070, suite: 40}
	if _, ok := qualifySuccessfulNamedWait(first, last, request, registered); !ok {
		t.Fatal("baseline exact fresh comparison did not qualify")
	}
	last.Candidate.MergeBaseParentSHA = strings.Repeat("d", 40)
	if _, ok := qualifySuccessfulNamedWait(first, last, request, registered); ok {
		t.Fatal("satisfied old check roster was incorrectly credited across a changed merge parent")
	}
}
