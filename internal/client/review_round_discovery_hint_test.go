package client

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestReviewRoundDiscoveryHintsIncludeCompletedOperations(t *testing.T) {
	c := &Client{token: "fixture-unused-sentinel", credentialFile: "/fixture/unused"}
	for _, code := range []string{"review_round_capacity", "review_round_complete"} {
		t.Run(code, func(t *testing.T) {
			data := []byte(fmt.Sprintf(`{"error":{"code":%q,"message":"fixture"},"request_id":"request-review-round"}`, code))
			got, ok := c.serviceError(data, http.StatusConflict)
			if !ok || got.Code != code || got.Status != http.StatusConflict || got.RequestID != "request-review-round" {
				t.Fatal("diagnostic lost refusal facts", got, ok)
			}
			for _, want := range []string{"review_operations_list", "status: all", "pull_number and channel", "reviews operations --pr NUMBER --channel CHANNEL --all"} {
				if !strings.Contains(got.Action, want) {
					t.Errorf("missing %q in %q", want, got.Action)
				}
			}
		})
	}
}
