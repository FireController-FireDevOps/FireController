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
