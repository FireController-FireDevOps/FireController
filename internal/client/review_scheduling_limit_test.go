package client_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestReviewSchedulingReadsEntirePausedQueue(t *testing.T) {
	const path = "/api/v1/projects/project-one/reviews/scheduling"
	schedule := client.ReviewScheduling{ProjectID: "project-one"}
	for n := int64(1); n <= 400; n++ {
		schedule.PausedPulls = append(schedule.PausedPulls, client.ReviewPullScheduling{
			ProjectID: schedule.ProjectID, PullNumber: n, Revision: 1, Paused: true,
			Reason: strings.Repeat("<", 256), ActorID: "principal-one", UpdatedAt: "2026-12-28T08:00:00Z",
		})
	}
	for _, count := range []int{101, 400} {
		want := schedule
		want.PausedPulls = schedule.PausedPulls[:count]
		body := progressJSON(t, want)
		if count == 400 && len(body) <= 512<<10 {
			t.Fatal("fixture should exceed the former byte limit")
		}
		got, err := newReviewMock(t, body, path).client.ReviewScheduling(t.Context())
		if err != nil || !slices.Equal(got.PausedPulls, want.PausedPulls) {
			t.Errorf("requested %d paused PRs, got %d: %v", count, len(got.PausedPulls), err)
		}
	}

	body := progressJSON(t, schedule)
	oversized := body + strings.Repeat(" ", core.MaxResponseBytes+1-len(body))
	_, err := newReviewMock(t, oversized, path).client.ReviewScheduling(t.Context())
	checkError(t, err, "invalid_response")

	schedule.PausedPulls[399] = schedule.PausedPulls[0]
	_, err = newReviewMock(t, progressJSON(t, schedule), path).client.ReviewScheduling(t.Context())
	checkError(t, err, "invalid_response")
}
