package reviewexec

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// notifyIncomingRoute tells the receiving PR's review worker that a routed
// finding now needs its work: a new route needs a decision, an accepted one
// needs a fix. Nothing else in the controller pushes this; the incoming count
// only shows in waits on that PR, which nobody runs once its own review lanes
// have closed. The acting worker is told too, because routing or accepting a
// finding is not fixing it. One message per route revision; rejections, fixes
// and routes with no target stay silent.
func notifyIncomingRoute(ctx context.Context, tx *sql.Tx, scope core.Scope, route ReviewRoute) error {
	if route.TargetPullNumber < 1 || route.State != "active" || route.FixSHA != "" {
		return nil
	}
	var next string
	switch route.Disposition {
	case "unadjudicated":
		next = "Decide it on this PR, and fix it here if you accept it."
	case "accepted":
		next = "It was accepted and still needs its fix on this PR."
	default:
		return nil
	}
	recipient, err := reviews.FollowerNoticeRecipient(ctx, tx, scope.ProjectID, route.TargetPullNumber, false)
	if err != nil || recipient == "" {
		return err
	}
	body := fmt.Sprintf("PR #%d has an incoming finding from PR #%d (finding %d, route %s). %s Its own review rounds being closed does not end this work. Read it with `reviews routes --pr %d` (MCP review_routes_list / review_route_read), then use reviews route-decide / route-fix (review_route_decide / review_route_fix).",
		route.TargetPullNumber, route.SourcePullNumber, route.Finding, route.ID, next, route.TargetPullNumber)
	key := fmt.Sprintf("review-route:%s:%d", route.ID, route.Revision)
	_, err = inbox.PublishControllerMessage(ctx, tx, scope, key, recipient, body)
	return err
}
