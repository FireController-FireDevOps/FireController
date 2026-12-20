package reviewprovider

import (
	"context"
	"errors"
	"net/http"
	"time"
)

var githubCohortRequestDeadline = errors.New("GitHub request deadline")

// A diagnostic read never outlives its initiating caller. The selected
// operator scope and original transport still authorize each physical read.
func beginGitHubRead(ctx context.Context, _ string, _ time.Time, limit time.Duration) (context.Context, func(error), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, providerTransportError(ctx, err, false)
	}
	if limit <= 0 {
		return ctx, func(error) {}, nil
	}
	bounded, cancel := context.WithTimeoutCause(ctx, limit, githubCohortRequestDeadline)
	return bounded, func(error) { cancel() }, nil
}

func GitHubBackoffEligible(err error) bool {
	var failure *Error
	return !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) &&
		errors.As(err, &failure) && failure != nil && !failure.retainedLimit && !failure.requestDeadline &&
		(failure.transport || failure.Status == http.StatusForbidden || failure.Status == http.StatusTooManyRequests ||
			failure.Status >= 500 && failure.Status <= 599 ||
			failure.Code == "provider_rate_limited" && failure.RetryTiming.State == "proven")
}
