package client

import (
	"context"
	"net/http"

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
	// The service allows 2 MiB of raw comment text. Escaped HTML can take
	// six bytes per character on the wire, within its 16 MiB response cap.
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("reviews", "attempts", attemptID, "unread-comments"), nil, true, "", nil, http.StatusOK, false, &value, 16<<20, decodeResponse); err != nil {
		return HostedUnreadComments{}, err
	}
	if value.Status != "couldnt_read" || value.AttemptID != attemptID || value.Comments == nil {
		return HostedUnreadComments{}, invalidResponse()
	}
	return value, nil
}
