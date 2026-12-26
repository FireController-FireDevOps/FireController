package client

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/reviewmodel"
)

type HostedUnreadComment = reviewmodel.HostedUnreadComment

type HostedUnreadComments = reviewmodel.HostedUnreadComments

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
	if value.Status != "couldnt_read" || value.AttemptID != attemptID || value.Comments == nil {
		return HostedUnreadComments{}, invalidResponse()
	}
	return value, nil
}
