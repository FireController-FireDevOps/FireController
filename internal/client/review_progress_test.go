package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"net/http/httptest"
	"testing"
)

func TestReviewProgressUsesStoredStageCounts(t *testing.T) {
	f, _ := executionFixture(t)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	c := f.newClient(t, f.admin, f.sender, server.URL)
	before := f.providerCalls.Load()
	got, err := c.ReviewProgress(t.Context(), []int64{2})
	if err != nil || len(got.Items) != 1 || got.Items[0].PullNumber != 2 || len(got.Items[0].Channels) != 2 {
		t.Fatalf("progress %+v, %v", got, err)
	}
	for i, lane := range got.Items[0].Channels {
		if lane.Channel != []string{"hosted", "cli"}[i] || lane.Pending != 0 || lane.PendingExecution == nil || *lane.PendingExecution != 0 || lane.PendingAdjudication == nil || *lane.PendingAdjudication != 0 {
			t.Fatalf("bad lane %+v", lane)
		}
	}
	if f.providerCalls.Load() != before {
		t.Fatal("progress contacted a provider")
	}
	for _, ns := range [][]int64{nil, {0}, {2, 2}, {2147483648}, make([]int64, 101)} {
		if client.ValidateReviewProgressPulls(ns) == nil {
			t.Fatal("invalid pull selection accepted", ns)
		}
	}
}
