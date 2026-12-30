package client_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestReviewRouteEntryBindsExplicitDestinationAndRevision(t *testing.T) {
	input := client.ReviewRouteEntryRequest{Title: "Old queue action", Reason: "Needs another owner", OriginPullNumber: 2}
	if client.ValidateReviewRouteEntryRequest(input) == nil {
		t.Fatal("missing destination accepted")
	}
	input.Unassigned = true
	if err := client.ValidateReviewRouteEntryRequest(input); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(input)
	if err != nil || !strings.Contains(string(b), `"target_pull_number":0`) || strings.Contains(string(b), "unassigned") {
		t.Fatal(string(b), err)
	}
	input.TargetPullNumber = 4
	if client.ValidateReviewRouteEntryRequest(input) == nil {
		t.Fatal("two destinations accepted")
	}
	input.Unassigned = false
	if err := client.ValidateReviewRouteEntryRequest(input); err != nil {
		t.Fatal(err)
	}
	input.TargetPullNumber = 2
	if client.ValidateReviewRouteEntryRequest(input) == nil {
		t.Fatal("self route accepted")
	}
	update := client.ReviewRouteEntryRequest{RouteID: routeClientID, Reason: input.Reason, TargetPullNumber: 4}
	if client.ValidateReviewRouteEntryRequest(update) == nil {
		t.Fatal("unguarded retarget accepted")
	}
	update.ExpectedRevision = 2
	if err := client.ValidateReviewRouteEntryRequest(update); err != nil {
		t.Fatal(err)
	}
	update.Title = "Replacement"
	if client.ValidateReviewRouteEntryRequest(update) == nil {
		t.Fatal("retarget also changed title")
	}
}
