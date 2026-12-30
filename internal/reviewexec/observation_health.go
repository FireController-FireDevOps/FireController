package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func lifecycleErrorCode(err error) string {
	if err == nil {
		return ""
	}
	if code := lifecycleLocalErrorCode(err); code != "" {
		return code
	}
	var failure *reviewprovider.Error
	if errors.As(err, &failure) && identifier.MatchString(failure.Code) {
		return failure.Code
	}
	return "provider_unavailable"
}
func lifecycleLocalErrorCode(err error) string {
	var local *core.Error
	switch {
	case reviewprovider.IsGitHubRequestDeadline(err), errors.Is(err, context.DeadlineExceeded):
		return "controller_timeout"
	case errors.Is(err, context.Canceled):
		return "controller_canceled"
	case errors.As(err, &local):
		switch local.Code {
		case "overloaded", "local_planning_overloaded":
			return "controller_overloaded"
		case "storage_unavailable":
			return "controller_unavailable"
		}
	}
	return ""
}

func observationTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// ObservationHealth reads current configuration and bounded process-local
// scheduler state only. Successful unchanged polls update this state without
// snapshots/events or provider calls from the read path. A restart starts fresh.
func (e *Engine) ObservationHealth(ctx context.Context, project string, pulls []reviews.PullSummary) (reviews.ObserverHealth, map[int64]reviews.PullObservationHealth, error) {
	out := reviews.ObserverHealth{State: "unconfigured"}
	items := make(map[int64]reviews.PullObservationHealth, len(pulls))
	if ctx == nil || e == nil || e.store == nil || !identifier.MatchString(project) || len(pulls) > 100 {
		return out, items, invalid()
	}
	var c Configuration
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		c, err = readLifecycleConfiguration(ctx, tx, project)
		return err
	})
	var failure *core.Error
	if errors.As(err, &failure) && failure.Code == "reviews_unconfigured" {
		return out, items, nil
	}
	if code := lifecycleStoredStateCode(err, project, 0); code != "" {
		out.State = "unavailable"
		for _, pull := range pulls {
			items[pull.Number] = reviews.PullObservationHealth{State: "unavailable", Error: code}
		}
		return out, items, nil
	}
	if err != nil {
		return out, items, err
	}
	out.State = "unavailable"
	e.lifecycleMu.RLock()
	s := e.lifecycleSchedule
	e.lifecycleMu.RUnlock()
	running := e.lifecycleRunning.Load() && s != nil && e.validateConfiguration(c) == nil
	if running {
		out.State = "running"
		out.StartedAt = observationTime(s.startedAt)
	}
	for _, pull := range pulls {
		h := reviews.PullObservationHealth{State: "not_enrolled"}
		if !slices.Contains(c.Queue, pull.Number) {
			items[pull.Number] = h
			continue
		}
		h.State = "unavailable"
		if running {
			now := s.options.Now()
			s.mu.Lock()
			due := s.due[lifecycleKey{project, pull.Number}]
			capability := e.capabilities[c.CapabilityID]
			account := s.accounts[capability.Provider+"\x00"+capability.Account]
			sameComparison := due.ciHead == pull.HeadSHA && due.ciBaseSHA == pull.BaseSHA && due.ciBaseRef == pull.BaseRef
			var timing *reviews.CITiming
			if sameComparison && due.ciGateState == "pending" && pull.State == "open" && !pull.ParentBaseMoved &&
				due.ciTiming.Fingerprint == capability.Fingerprint {
				timing = s.ciTimingForDisplay(due.ciTiming, pull.HeadSHA, now)
			}
			s.mu.Unlock()
			h = reviews.PullObservationHealth{State: "waiting", CheckedAt: observationTime(due.checkedAt), LastSuccessAt: observationTime(due.successAt), NextCheckAt: observationTime(due.next), Error: due.lastErrorCode, HostedCheckedAt: observationTime(due.hostedCheckedAt), HostedError: due.hostedError}
			if sameComparison {
				h.CIGateRef, h.CIGateState = due.ciGateRef, due.ciGateState
				h.CIRequiredChecks, h.CIFailedChecks = due.ciRequiredChecks, due.ciFailedChecks
				h.CIReviewCheck = due.ciReviewCheck
				h.CITiming = timing
				h.CICheckedAt, h.CIError = observationTime(due.ciCheckedAt), due.ciError
			}
			if h.Error == "" {
				// Repository/pull reads and local publication can fail before an
				// enrichment collector has a channel-specific diagnostic. Keep
				// that failure visible without replacing lifecycle check times.
				h.Error = due.enrichmentError
			}
			if !due.successAt.IsZero() {
				h.State = "current"
			}
			if h.State == "current" && (due.head != pull.HeadSHA || due.baseSHA != pull.BaseSHA || due.baseRef != pull.BaseRef) {
				h.State = "comparison_changed"
			}
			if !due.next.IsZero() && now.After(due.next.Add(30*time.Second)) {
				h.State = "overdue"
			}
			if h.Error != "" {
				h.State = "retrying"
			}
			if now.Before(account.until) {
				h.State = "retrying"
				h.Error = account.lastErrorCode
				h.NextCheckAt = observationTime(maxObservationTime(due.next, account.until))
			}
		}
		items[pull.Number] = h
	}
	return out, items, nil
}
func maxObservationTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
