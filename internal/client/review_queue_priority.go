package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
)

type ReviewQueuePriority struct {
	ProjectID     string  `json:"project_id"`
	Revision      int64   `json:"revision"`
	PriorityPulls []int64 `json:"priority_pulls"`
}

type ReviewQueuePriorityChange struct {
	ExpectedRevision int64   `json:"expected_revision"`
	PullNumbers      []int64 `json:"pull_numbers"`
	Priority         bool    `json:"priority"`
}

func (c *Client) ReadReviewQueuePriority(ctx context.Context) (ReviewQueuePriority, error) {
	var out ReviewQueuePriority
	if err := c.get(ctx, c.projectPath("reviews", "queue-priority"), nil, true, &out); err != nil {
		return ReviewQueuePriority{}, err
	}
	if !validReviewQueuePriority(out, c.identity.ProjectID) {
		return ReviewQueuePriority{}, invalidResponse()
	}
	return out, nil
}

func (c *Client) SetReviewQueuePriority(ctx context.Context, key string, change ReviewQueuePriorityChange) (ReviewQueuePriority, error) {
	var out ReviewQueuePriority
	body, err := json.Marshal(change)
	if err != nil {
		return out, err
	}
	if err := c.request(ctx, http.MethodPost, c.projectPath("reviews", "queue-priority"), nil, true, key, body, http.StatusOK, true, &out); err != nil {
		return ReviewQueuePriority{}, queuePriorityError(err)
	}
	if !validReviewQueuePriority(out, c.identity.ProjectID) {
		return ReviewQueuePriority{}, unknownMutation("invalid_response", "The service returned invalid queue priority facts; its outcome is unknown.", http.StatusOK)
	}
	return out, nil
}

// Match the service's bounded, sorted and unique priority list contract.
// An unconfigured project has revision zero and an explicitly empty list.
func validReviewQueuePriority(value ReviewQueuePriority, project string) bool {
	if value.ProjectID != project || value.Revision < 0 || value.PriorityPulls == nil || len(value.PriorityPulls) > 100 {
		return false
	}
	if value.Revision == 0 && len(value.PriorityPulls) != 0 {
		return false
	}
	for i, pull := range value.PriorityPulls {
		if !validPullNumber(pull) || i > 0 && pull <= value.PriorityPulls[i-1] {
			return false
		}
	}
	return true
}

// queuePriorityError adds the next step to a confirmed refusal.
func queuePriorityError(err error) error {
	var failure *Error
	if errors.As(err, &failure) && failure.Code == "queue_priority_unenrolled" && !failure.OutcomeUnknown {
		copy := *failure
		copy.Message = "A selected PR is not in the configured queue, so it can't be marked as priority."
		copy.Action = "Add it with reviews queue-add (MCP review_queue_add), then mark it with the current priority revision and a new key. No mark was changed."
		return &copy
	}
	return schedulingConflictGuidance(err, "queue priority", "reviews queue-priority / review_queue_priority_read")
}

// queuePriorityPath matches the reads that can show Priority marks: the queue,
// its active view and one PR. Servers that predate the header ignore it.
func queuePriorityPath(segments []string) bool {
	if len(segments) < 2 || !slices.Contains(segments, "reviews") {
		return false
	}
	rest := segments[slices.Index(segments, "reviews")+1:]
	return slices.Equal(rest, []string{"queue"}) || slices.Equal(rest, []string{"queue", "active"}) || len(rest) == 2 && rest[0] == "pulls"
}
