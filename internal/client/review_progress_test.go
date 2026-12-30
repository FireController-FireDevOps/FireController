package client_test

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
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

func TestReviewProgressValidatesAllowanceDisplayCounters(t *testing.T) {
	const safe = int64(1<<53 - 1)
	for _, tc := range []struct {
		name   string
		change func(*client.ReviewProgressChannel, *client.ReviewProgressChannel)
		bad    bool
	}{
		{"configured and unconfigured", func(_, _ *client.ReviewProgressChannel) {}, false},
		{"unconfigured independent wait", func(_, lane *client.ReviewProgressChannel) { lane.Wait = &client.ReviewOperationWait{Paused: true} }, false},
		{"imported zero maximum and initial dry", func(lane, _ *client.ReviewProgressChannel) {
			lane.Minimum, lane.Maximum, lane.Used, lane.Dry, lane.Tapered = 0, 0, 0, 2, true
		}, false},
		{"unbounded", func(lane, _ *client.ReviewProgressChannel) {
			lane.Maximum, lane.MaximumUnbounded, lane.Dry = 0, true, 3
		}, false},
		{"configured zero revision", func(lane, _ *client.ReviewProgressChannel) { lane.Revision = 0 }, true},
		{"configured negative revision", func(lane, _ *client.ReviewProgressChannel) { lane.Revision = -1 }, true},
		{"configured zero epoch", func(lane, _ *client.ReviewProgressChannel) { lane.Epoch = 0 }, true},
		{"configured negative epoch", func(lane, _ *client.ReviewProgressChannel) { lane.Epoch = -1 }, true},
		{"epoch exceeds revision", func(lane, _ *client.ReviewProgressChannel) { lane.Epoch = lane.Revision + 1 }, true},
		{"advanced revision and epoch", func(lane, _ *client.ReviewProgressChannel) { lane.Revision, lane.Epoch = 3, 2 }, false},
		{"unbounded invalid epoch", func(lane, _ *client.ReviewProgressChannel) {
			lane.Maximum, lane.MaximumUnbounded, lane.Epoch = 0, true, 0
		}, true},
		{"negative dry", func(lane, _ *client.ReviewProgressChannel) { lane.Dry = -1 }, true},
		{"dry beyond safe integer", func(lane, _ *client.ReviewProgressChannel) { lane.Dry = safe + 1 }, true},
		{"negative minimum", func(lane, _ *client.ReviewProgressChannel) { lane.Minimum = -1 }, true},
		{"negative maximum", func(lane, _ *client.ReviewProgressChannel) { lane.Maximum = -1 }, true},
		{"negative taper", func(lane, _ *client.ReviewProgressChannel) { lane.Taper = -1 }, true},
		{"minimum exceeds maximum", func(lane, _ *client.ReviewProgressChannel) { lane.Minimum = lane.Maximum + 1 }, true},
		{"used exceeds maximum", func(lane, _ *client.ReviewProgressChannel) { lane.Used = lane.Maximum + 1 }, true},
		{"unbounded nonzero maximum", func(lane, _ *client.ReviewProgressChannel) { lane.MaximumUnbounded = true }, true},
		{"unconfigured dry", func(_, lane *client.ReviewProgressChannel) { lane.Dry = 1 }, true},
		{"unconfigured nonzero allowance", func(_, lane *client.ReviewProgressChannel) { lane.Maximum = 1 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zero := int64(0)
			configured := client.ReviewProgressChannel{
				Channel: "hosted", Configured: true, Revision: 1, Epoch: 1,
				Minimum: 0, Maximum: 10, Taper: 3, Used: 2, Dry: 1,
				PendingExecution: &zero, PendingAdjudication: &zero,
			}
			unconfigured := client.ReviewProgressChannel{Channel: "cli", PendingExecution: &zero, PendingAdjudication: &zero}
			tc.change(&configured, &unconfigured)
			want := client.ReviewProgress{ProjectID: "project-one", EvaluatedAt: "2026-01-01T00:00:00Z",
				Items: []client.ReviewProgressItem{{PullNumber: 2, Channels: []client.ReviewProgressChannel{configured, unconfigured}}}}
			body, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			mock := newReviewMock(t, string(body), "/api/v1/projects/project-one/reviews/rounds/progress")
			got, err := mock.client.ReviewProgress(t.Context(), []int64{2})
			if tc.bad {
				checkError(t, err, "invalid_response")
				if !reflect.DeepEqual(got, client.ReviewProgress{}) {
					t.Fatal("invalid allowance display returned data")
				}
			} else if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("valid allowance display changed: %+v, %v", got, err)
			}
		})
	}
}

func TestNextReviewsRejectsDuplicateChannels(t *testing.T) {

	lane := client.NextReviewChannel{Channel: "cli", State: "held", Reason: "paused"}
	reply := client.NextReviews{ProjectID: "project-one", Configured: true, ConfigurationRevision: 1, Queue: []int64{2}, Channels: []client.NextReviewChannel{lane}}
	c := statusClient(t, "reviews/next", &reply)
	if got, err := c.NextReviews(t.Context()); err != nil || len(got.Channels) != 1 {
		t.Fatal(got, err)
	}
	reply.Channels = append(reply.Channels, lane)
	if _, err := c.NextReviews(t.Context()); err == nil {
		t.Fatal("duplicate lane")
	}

}

func TestNextReviewDetails(t *testing.T) {
	lane := client.NextReviewChannel{Channel: "cli", State: "ready", PullNumber: 2, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), BaseRef: "main", Selection: "automatic", CheckedAt: "2026-12-29T00:00:00Z"}
	reply := client.NextReviews{ProjectID: "project-one", Configured: true, ConfigurationRevision: 1, Queue: []int64{2}, Channels: []client.NextReviewChannel{lane}}
	c := statusClient(t, "reviews/next", &reply)
	if _, err := c.NextReviews(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, queue := range [][]int64{{0}, {2, 2}, {-1}} {
		reply.Queue = queue
		if _, err := c.NextReviews(t.Context()); err == nil {
			t.Fatalf("accepted queue %v", queue)
		}
	}
	reply.Queue = []int64{2}
	for _, mutate := range []func(*client.NextReviewChannel){
		func(v *client.NextReviewChannel) { v.HeadSHA = "" },
		func(v *client.NextReviewChannel) { v.BaseRef = "" },
		func(v *client.NextReviewChannel) { v.CheckedAt = "never" },
		func(v *client.NextReviewChannel) { v.State = "held"; v.Selection = ""; v.PullNumber = -1 },
		func(v *client.NextReviewChannel) { v.BusyPullNumber = -2 },
		func(v *client.NextReviewChannel) { v.QueuedPriority = &client.NextReviewPull{} },
		func(v *client.NextReviewChannel) { v.FileLimitHolds = []client.NextReviewPull{{}} },
		func(v *client.NextReviewChannel) { v.Selection = "invented" },
		func(v *client.NextReviewChannel) { v.AccountWait = "invented" },
	} {
		reply.Channels[0] = lane
		mutate(&reply.Channels[0])
		if _, err := c.NextReviews(t.Context()); err == nil {
			t.Fatalf("accepted %+v", reply)
		}
	}
}
