package reviewprovider

import (
	"context"
	"testing"
)

func TestCICohortOfflineFixture(t *testing.T) {
	for _, tc := range []struct {
		movement bool
		state    string
	}{{false, "matched"}, {true, "inconclusive"}} {
		got, err := RunCICohortFixture(t.Context(), tc.movement)
		if err != nil || got.State != tc.state || got.Requests != 5 || got.Bucket != "" || got.Before != [2]int64{1, 1} || got.Batched != got.Before {
			t.Fatalf("case %s, result %+v, error %v", tc.state, got, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := RunCICohortFixture(ctx, false)
	if err == nil || got.Requests != 0 {
		t.Fatalf("closed caller attempted a fixture read: %+v %v", got, err)
	}
}

func TestCIMergeHeadFallbackMatchesSerialStatusSelection(t *testing.T) {
	gate := CICommitStatus{Context: MergeGateContext}
	ordinary := CICommitStatus{Context: "Build and Test"}
	for _, tc := range []struct {
		name         string
		inventory    CIResultInventory
		wantFallback bool
	}{
		{"empty", CIResultInventory{}, true},
		{"gate only", CIResultInventory{Statuses: []CICommitStatus{gate}}, true},
		{"mixed", CIResultInventory{Statuses: []CICommitStatus{gate, ordinary}}, false},
		{"ordinary only", CIResultInventory{Statuses: []CICommitStatus{ordinary}}, false},
		{"check present", CIResultInventory{Checks: []CICheckRun{{Name: "Build and Test"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ciMergeNeedsHead(tc.inventory); got != tc.wantFallback {
				t.Fatalf("head fallback = %t, want %t", got, tc.wantFallback)
			}
		})
	}
}
