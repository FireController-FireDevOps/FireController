package reviewexec

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type runSourceBudgetExceeded struct{}

func (runSourceBudgetExceeded) Error() string { return "selection source budget exhausted" }
func (runSourceBudgetExceeded) Unwrap() error { return context.DeadlineExceeded }

var errRunSourceBudget error = runSourceBudgetExceeded{}

// sourceLimits keeps the retry time GitHub gave each project's last limited
// walk, so that no walk of the same facts starts before it. It lives in memory:
// after a restart only the ordinary retry delays apply.
type sourceLimits struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func (l *sourceLimits) active(project string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return now.Before(l.until[project])
}

// sourceReason classifies a failed read of a walk and keeps a proven retry time.
func (e *Engine) sourceReason(project string, err error) string {
	var limited *reviewprovider.Error
	if errors.As(err, &limited) && limited.Code == "provider_rate_limited" && limited.RetryTiming.State == "proven" {
		e.sourceLimits.mu.Lock()
		defer e.sourceLimits.mu.Unlock()
		if e.sourceLimits.until == nil {
			e.sourceLimits.until = map[string]time.Time{}
		}
		e.sourceLimits.until[project] = limited.RetryTiming.NotBefore
	}
	return runReason(err)
}

// Only finite classifications cross the retained selection boundary. Provider
// messages, URLs, response bodies and arbitrary adapter details never do.
func runReason(err error) string {
	if errors.Is(err, errRunSourceBudget) {
		return "source_budget_exhausted"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "source_fetch_timeout"
	}
	var provider *reviewprovider.Error
	if errors.As(err, &provider) {
		switch provider.Code {
		case "provider_rate_limited":
			return "source_rate_limited"
		case "provider_unauthorized":
			return "source_unauthorized"
		case "provider_not_found":
			return "source_not_found"
		case "provider_invalid_response":
			return "source_response_invalid"
		case "provider_unavailable":
			return "source_provider_unavailable"
		}
	}
	var failure *core.Error
	if errors.As(err, &failure) && failure.Code == "review_held" {
		if details, ok := failure.Details.(map[string]string); ok {
			switch reason := details["reason"]; reason {
			case "pull_draft", "repository_changed", "target_changed", "parent_identity_changed", "parent_unavailable", "default_base_changed", "parent_moved", "observation_incomplete", "comparison_changed":
				return reason
			}
		}
	}
	return "source_unavailable"
}
