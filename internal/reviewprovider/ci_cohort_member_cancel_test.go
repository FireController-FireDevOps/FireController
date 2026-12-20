package reviewprovider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCICohortLocalCancellationDoesNotShareAuthorityFailure(t *testing.T) {
	const repository = "fixture/project"
	first, canceled := context.WithCancel(t.Context())
	defer canceled()
	var reads int
	g := &GitHub{baseURL: "http://127.0.0.1:1", httpClient: &http.Client{
		Transport: actionsRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/repos/"+repository+"/branches/main/protection" {
				t.Fatalf("unexpected fixture read: %s", r.URL.Path)
			}
			reads++
			if reads == 1 {
				canceled()
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(`{"required_status_checks":7}`)), Request: r}, nil
		}),
	}}
	targets := make([]CITarget, 3)
	for i := range targets {
		targets[i] = CITarget{Repository: repository, RepositoryID: 1, PullNumber: int64(i + 1),
			BaseRef: "main", BaseSHA: strings.Repeat("b", 40), HeadSHA: strings.Repeat("a", 40)}
	}
	c, err := g.NewCIGateCohort(t.Context(), targets, "main")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	originalDeadline, _ := c.ctx.Deadline()
	if got, err := c.ObserveCIGate(first, targets[0], "main"); !errors.Is(err, context.Canceled) ||
		got.State != "unproven" || c.ctx.Err() != nil || c.initial != nil || !c.started.IsZero() {
		t.Fatalf("canceled member retained authority or consumed cohort lifetime: state=%s err=%v reads=%d", got.State, err, reads)
	}
	for i := 1; i < len(targets); i++ {
		obs, err := c.ObserveCIGate(t.Context(), targets[i], "main")
		var failure *Error
		if !errors.As(err, &failure) || failure.Code != "provider_invalid_response" || obs.State != "unproven" || reads != 2 {
			t.Fatalf("member %d did not reuse the actual authority failure: state=%s err=%v reads=%d", i, obs.State, err, reads)
		}
	}
	if _, err := c.ObserveCIGate(t.Context(), targets[0], "main"); err == nil || reads != 2 {
		t.Fatal("canceled member was allowed to consume another slot")
	}
	if current, _ := c.ctx.Deadline(); !current.Equal(originalDeadline) {
		t.Fatal("cohort deadline changed")
	}
}
