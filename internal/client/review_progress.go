package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const maxReviewProgressResponse = 1 << 20

// ReviewProgressChannel contains current native allowance facts only. Pending
// counts operations bound to this epoch, not coverage or permission to dispatch.
type ReviewProgressChannel struct {
	Wait                *ReviewOperationWait `json:"wait,omitempty"`
	Channel             string               `json:"channel"`
	Configured          bool                 `json:"configured"`
	Revision            int64                `json:"revision"`
	Epoch               int64                `json:"epoch"`
	Closed              bool                 `json:"closed"`
	Minimum             int64                `json:"minimum"`
	Maximum             int64                `json:"maximum"`
	MaximumUnbounded    bool                 `json:"maximum_unbounded,omitempty"`
	Taper               int64                `json:"taper"`
	Used                int64                `json:"used"`
	Dry                 int64                `json:"dry"`
	Tapered             bool                 `json:"tapered"`
	Pending             int64                `json:"pending"`
	PendingExecution    *int64               `json:"pending_execution,omitempty"`
	PendingAdjudication *int64               `json:"pending_adjudication,omitempty"`
}

type ReviewProgressItem struct {
	PullNumber int64                   `json:"pull_number"`
	Channels   []ReviewProgressChannel `json:"channels"`
}

type ReviewProgress struct {
	ProjectID   string               `json:"project_id"`
	EvaluatedAt string               `json:"evaluated_at"`
	Items       []ReviewProgressItem `json:"items"`
}

func ValidateReviewProgressPulls(numbers []int64) error {
	if len(numbers) < 1 || len(numbers) > 100 {
		return validation()
	}
	seen := make(map[int64]bool, len(numbers))
	for _, number := range numbers {
		if !validPullNumber(number) || seen[number] {
			return validation()
		}
		seen[number] = true
	}
	return nil
}

// validReviewProgressAllowance checks only the allowance facts exposed by
// the progress projection. Imported origin and initial streak fields are
// absent here, so do not infer a new streak or apply scheduling policy.
func validReviewProgressAllowance(lane ReviewProgressChannel) bool {
	if !lane.Configured {
		// The absent control projects zero facts. A separately observed wait
		// can still be present and is checked independently.
		return lane.Revision == 0 && lane.Epoch == 0 && !lane.Closed &&
			lane.Minimum == 0 && lane.Maximum == 0 && !lane.MaximumUnbounded &&
			lane.Taper == 0 && lane.Used == 0 && lane.Dry == 0 && !lane.Tapered && lane.Pending == 0
	}
	if lane.Revision < 1 || lane.Epoch < 1 || lane.Epoch > lane.Revision {
		return false
	}
	const safe = 1<<53 - 1 // same retained counter bound as ReviewRoundControl
	if lane.Minimum < 0 || lane.Minimum > safe || lane.Taper < 1 || lane.Taper > 1000 ||
		lane.Used < 0 || lane.Used > safe || lane.Dry < 0 || lane.Dry > safe ||
		lane.Pending < 0 || lane.Pending > safe {
		return false
	}
	if lane.MaximumUnbounded {
		return lane.Maximum == 0
	}
	// A bounded imported allowance may legitimately have a zero maximum.
	return lane.Maximum >= 0 && lane.Maximum <= safe &&
		lane.Minimum <= lane.Maximum && lane.Used <= lane.Maximum
}

// ReviewProgress reads the lanes of 1 to 100 distinct PRs with the same query
// the website sends, so both show the same waits. It is provider-free.
func (c *Client) ReviewProgress(ctx context.Context, numbers []int64) (ReviewProgress, error) {
	if err := ValidateReviewProgressPulls(numbers); err != nil {
		return ReviewProgress{}, err
	}
	selected := make([]string, len(numbers))
	for i, number := range numbers {
		selected[i] = strconv.FormatInt(number, 10)
	}
	query := url.Values{"pull_numbers": {strings.Join(selected, ",")}, "view": {"stages"}}
	var out ReviewProgress
	if err := c.requestBoundedOptions(ctx, http.MethodGet, c.projectPath("reviews", "rounds", "progress"), query, true, "", nil, http.StatusOK, false, &out, maxReviewProgressResponse, decodeReviewResponse, &sourceWaitOptions{reviewProgress: true}); err != nil {
		return ReviewProgress{}, err
	}
	if out.ProjectID != c.identity.ProjectID || len(out.Items) != len(numbers) || !validTimestamp(out.EvaluatedAt) {
		return ReviewProgress{}, invalidResponse()
	}
	for i, item := range out.Items {
		if item.PullNumber != numbers[i] || len(item.Channels) != 2 {
			return ReviewProgress{}, invalidResponse()
		}
		for j, lane := range item.Channels {
			wait := lane.Wait
			if wait != nil {
				if n := wait.QueueAheadPullNumber; n == item.PullNumber || n != 0 && !validPullNumber(n) {
					return ReviewProgress{}, invalidResponse()
				}
				plain := *wait
				plain.QueueAheadPullNumber = 0
				wait = &plain
			}
			if lane.Channel != []string{"hosted", "cli"}[j] || !validReviewProgressAllowance(lane) || lane.PendingExecution == nil || lane.PendingAdjudication == nil ||
				*lane.PendingExecution < 0 || *lane.PendingExecution > lane.Pending || *lane.PendingAdjudication != lane.Pending-*lane.PendingExecution || !validReviewOperationWait(wait, lane.Channel, "queued", "") {
				return ReviewProgress{}, invalidResponse()
			}
		}
	}
	return out, nil
}
