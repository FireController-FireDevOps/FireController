package client

import (
	"context"
	"math"
	"net/http"
)

// HostedUnreadComment is one raw CodeRabbit comment of a review FireController
// could not read. Body is the provider's verbatim text.
type HostedUnreadComment struct {
	Kind      string `json:"kind"`
	CommentID int64  `json:"comment_id"`
	ReviewID  int64  `json:"review_id,omitempty"`
	Path      string `json:"path,omitempty"`
	Line      int64  `json:"line,omitempty"`
	StartLine int64  `json:"start_line,omitempty"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Body      string `json:"body"`
	Truncated bool   `json:"truncated,omitempty"`
}

// HostedUnreadComments is a finished Hosted review FireController could not
// read, with its raw comments for the review agent to record by hand.
type HostedUnreadComments struct {
	Status          string                `json:"status"`
	AttemptID       string                `json:"attempt_id"`
	AttemptRevision int64                 `json:"attempt_revision"`
	OperationID     string                `json:"operation_id"`
	PullNumber      int64                 `json:"pull_number"`
	Round           int64                 `json:"round"`
	HeadSHA         string                `json:"head_sha"`
	Released        bool                  `json:"released"`
	ReleaseReason   string                `json:"release_reason,omitempty"`
	Comments        []HostedUnreadComment `json:"comments"`
	CommentsOmitted int64                 `json:"comments_omitted,omitempty"`
	NextAction      string                `json:"next_action"`
}

func ValidateHostedUnreadAttempt(id string) error {
	if !validReviewOpaqueID(id, "review_attempt_") {
		return validation()
	}
	return nil
}

// HostedUnreadComments reads the raw comments of an unread Hosted review.
func (c *Client) HostedUnreadComments(ctx context.Context, attemptID string) (HostedUnreadComments, error) {
	if err := ValidateHostedUnreadAttempt(attemptID); err != nil {
		return HostedUnreadComments{}, err
	}
	var value HostedUnreadComments
	if err := c.get(ctx, c.projectPath("reviews", "attempts", attemptID, "unread-comments"), nil, true, &value); err != nil {
		return HostedUnreadComments{}, err
	}
	if value.Status != "couldnt_read" || value.AttemptID != attemptID || value.AttemptRevision < 3 || ValidateReviewOperationID(value.OperationID) != nil || !validPullNumber(value.PullNumber) || !controlHex(value.HeadSHA, 40) || value.Round < 1 || value.Comments == nil || len(value.Comments) > 200 || value.CommentsOmitted < 0 {
		return HostedUnreadComments{}, invalidResponse()
	}
	return value, nil
}

// ReleaseUnreadHostedRequest releases the lane hold of a finished Hosted
// review that could not be imported, without recovering it.
type ReleaseUnreadHostedRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	OperationID      string `json:"operation_id"`
	Reason           string `json:"reason"`
}

type UnreadHostedReleaseReceipt struct {
	AttemptID   string `json:"attempt_id"`
	OperationID string `json:"operation_id"`
	Revision    int64  `json:"revision"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	ReleasedAt  string `json:"released_at"`
}

func ValidateReleaseUnreadHosted(id string, r ReleaseUnreadHostedRequest) error {
	if !validReviewOpaqueID(id, "review_attempt_") || r.ExpectedRevision < 3 || r.ExpectedRevision == math.MaxInt64 ||
		ValidateReviewOperationID(r.OperationID) != nil || !ownerText(r.Reason, 1024, true) {
		return mutationValidation()
	}
	return nil
}

func (c *Client) ReleaseUnreadHosted(ctx context.Context, key, id string, r ReleaseUnreadHostedRequest) (UnreadHostedReleaseReceipt, error) {
	var receipt UnreadHostedReleaseReceipt
	if !validMutationKey(key) || ValidateReleaseUnreadHosted(id, r) != nil {
		return receipt, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("reviews", "attempts", id, "unread-release"), key, r, http.StatusOK, &receipt); err != nil {
		return receipt, err
	}
	if receipt.AttemptID != id || receipt.OperationID != r.OperationID || receipt.Revision != r.ExpectedRevision || receipt.State != "released" || receipt.Reason != r.Reason || !controlTime(receipt.ReleasedAt) {
		return UnreadHostedReleaseReceipt{}, unknownMutation("invalid_response", "The release receipt was invalid; retain the original key and request.", 200)
	}
	return receipt, nil
}
