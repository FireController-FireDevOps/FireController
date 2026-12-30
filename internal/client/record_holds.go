package client

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

var recordHoldToken = regexp.MustCompile(`^[a-f0-9]{64}$`)

// ReviewRecordHold is something that a review record nobody can read holds
// back, with the ways out of it.
type ReviewRecordHold struct {
	ProjectID       string                  `json:"project_id"`
	PullNumber      int64                   `json:"pull_number"`
	Record          string                  `json:"record"`
	Channel         string                  `json:"channel,omitempty"`
	OperationID     string                  `json:"operation_id,omitempty"`
	Revision        int64                   `json:"revision,omitempty"`
	Used            int64                   `json:"used,omitempty"`
	Problem         string                  `json:"problem"`
	Actions         []ReviewRecordFixOption `json:"actions"`
	SettlesByItself bool                    `json:"settles_by_itself,omitempty"`
	Token           string                  `json:"token"`
}

type ReviewRecordFixOption struct {
	Action string `json:"action"`
	Label  string `json:"label"`
	Effect string `json:"effect"`
}

type ReviewRecordHolds struct {
	Items            []ReviewRecordHold `json:"items"`
	CoordinatorAsked bool               `json:"coordinator_asked"`
	CanFix           bool               `json:"can_fix"`
}

type FixReviewRecordRequest struct {
	PullNumber  int64  `json:"pull_number"`
	Token       string `json:"token"`
	Action      string `json:"action"`
	Reason      string `json:"reason"`
	ReviewsLeft *int64 `json:"reviews_left,omitempty"`
}

type FixReviewRecordReceipt struct {
	PullNumber int64    `json:"pull_number"`
	Record     string   `json:"record"`
	Channel    string   `json:"channel,omitempty"`
	Action     string   `json:"action"`
	Reason     string   `json:"reason"`
	WorkerID   string   `json:"worker_id"`
	FixedAt    string   `json:"fixed_at"`
	Check      []string `json:"check,omitempty"`
}

// ReviewRecordHolds lists the holds of one PR, or of the project when pull is 0.
func (c *Client) ReviewRecordHolds(ctx context.Context, pull int64) (ReviewRecordHolds, error) {
	var value ReviewRecordHolds
	query := url.Values{}
	if pull != 0 {
		if !validPullNumber(pull) {
			return value, validation()
		}
		query.Set("pull_number", strconv.FormatInt(pull, 10))
	}
	if err := c.get(ctx, c.projectPath("reviews", "record-holds"), query, true, &value); err != nil {
		return ReviewRecordHolds{}, err
	}
	if value.Items == nil {
		return ReviewRecordHolds{}, invalidResponse()
	}
	return value, nil
}

func ValidateFixReviewRecord(r FixReviewRecordRequest) error {
	left := r.ReviewsLeft
	if r.PullNumber != 0 && !validPullNumber(r.PullNumber) || !recordHoldToken.MatchString(r.Token) || !settlementText(r.Reason, true) ||
		!oneReviewOf(r.Action, "treat_as_ended", "set_reviews_left", "keep_paused", "resume", "findings_checked", "save_settings") ||
		(r.Action == "set_reviews_left") != (left != nil) || left != nil && (*left < 0 || *left > 1000) {
		return mutationValidation()
	}
	return nil
}

func (c *Client) FixReviewRecord(ctx context.Context, key string, r FixReviewRecordRequest) (FixReviewRecordReceipt, error) {
	var receipt FixReviewRecordReceipt
	if !validMutationKey(key) || ValidateFixReviewRecord(r) != nil {
		return receipt, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("reviews", "record-holds", "fix"), key, r, http.StatusOK, &receipt); err != nil {
		return receipt, err
	}
	if receipt.PullNumber != r.PullNumber || receipt.Action != r.Action || receipt.Record == "" || !controlTime(receipt.FixedAt) {
		return FixReviewRecordReceipt{}, unknownMutation("invalid_response", "The receipt was invalid; retain the original key and request.", 200)
	}
	return receipt, nil
}
