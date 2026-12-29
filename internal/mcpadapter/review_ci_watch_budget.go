package mcpadapter

import (
	"context"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// Spend only the remaining quiet time after setup. Keep the final read
// inside the same deadline, including the longer Actions diagnostic.
func fitReviewWait(ctx context.Context, name string, args arguments) arguments {
	deadline, ok := ctx.Deadline()
	if !ok {
		return args
	}
	remaining := time.Until(deadline)
	switch name {
	case "wait_for_messages":
		// Zero selects the client's default wait.
		if args.messageWaitSeconds > 0 {
			args.messageWaitSeconds = max(1, reviewWaitWithinBudget(args.messageWaitSeconds, remaining))
		}
		return args
	case "actions_run_read":
		requested := args.actionsRunDiagnostic.WaitSeconds
		if requested > 0 {
			// Connector setup is already elapsed, but the service's setup
			// occurs before it starts waiting. Reserve both service setup
			// and the final diagnostic budget from the existing client contract.
			overhead := client.ActionsRunBudget(requested) - time.Duration(requested)*time.Second
			available := max(0, remaining-overhead) / time.Second
			args.actionsRunDiagnostic.WaitSeconds = min(requested, int(available))
		}
		return args
	case "review_start", "review_selection_read", "review_request", "review_operation_read", "review_source_refresh", "review_checkpoint_publish", "review_checkpoint_recover", "wait_for_ci", "wait_for_reviews":
	default:
		return args
	}
	if args.reviewSourceWait <= 0 {
		return args
	}
	args.reviewSourceWait = reviewWaitWithinBudget(args.reviewSourceWait, remaining)
	if args.operationStatus != nil {
		input := *args.operationStatus
		input.WaitSeconds = args.reviewSourceWait
		args.operationStatus = &input
	}
	return args
}

func reviewWaitWithinBudget(requested int, remaining time.Duration) int {
	available := max(0, remaining-5*time.Second) / time.Second
	return min(requested, int(available))
}

func toolCallBudget(args arguments) time.Duration {
	return max(15*time.Second, client.ReviewOperationBudget(args.reviewSourceWait)+10*time.Second)
}
