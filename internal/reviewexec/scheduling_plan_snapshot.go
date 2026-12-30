package reviewexec

import (
	"context"
	"database/sql"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// A validated source frame is invariant inside one planning transaction. The
// memo is scoped to that plan, never stored on Engine or reused by its writer.
type automaticFrameKey struct{}
type automaticFrameSnapshot struct {
	project, channel string
	byNumber         map[int64]framePull
	found            bool
	err              error
}

func indexAutomaticFrame(frame sourceFrame) map[int64]framePull {
	byNumber := make(map[int64]framePull, len(frame.prefix))
	for _, p := range frame.prefix {
		byNumber[p.Number] = p
	}
	return byNumber
}

func automaticDependencyIndex(ctx context.Context, tx *sql.Tx, project, channel string) (map[int64]framePull, bool, error) {
	if memo, ok := ctx.Value(automaticFrameKey{}).(automaticFrameSnapshot); ok && memo.project == project && memo.channel == channel {
		return memo.byNumber, memo.found, memo.err
	}
	frame, found, err := readSourceFrame(ctx, tx, project, channel)
	if err != nil || !found {
		return nil, found, err
	}
	return indexAutomaticFrame(frame), true, nil
}

// Automatic planning reads local retained state, not GitHub. In particular,
// overloaded can mean a local deadline OR contention; do not invent a provider
// failure or claim which local cause was discarded by storage normalization.
func automaticPlanErrorReason(err error) string {
	if automaticProjectRefused(err) {
		return "local_planning_state_invalid"
	}
	var deadline *automaticProjectDeadlineError
	if errors.As(err, &deadline) || errors.Is(err, context.DeadlineExceeded) {
		return "local_planning_deadline"
	}
	if errors.Is(err, context.Canceled) {
		return "local_planning_cancelled"
	}
	var failure *core.Error
	if errors.As(err, &failure) {
		switch failure.Code {
		case "overloaded":
			return "local_planning_overloaded"
		case "storage_unavailable":
			return "local_planning_storage_unavailable"
		case "automation_authorization_changed", "forbidden":
			return "local_planning_authorization_changed"
		}
	}
	return "local_planning_failed"
}

// Only expiration of a project's own read, after it got a transaction, can
// give another project a chance in the same pass. The driver can return a
// deadline after lock waits or hide another failure once the context expires;
// require a successful callback instead of inferring locality from its error.
// Unknown query errors,
// shared storage pressure and caller cancellation are not project-local.
type automaticProjectDeadlineError struct{ error }

func (e *automaticProjectDeadlineError) Unwrap() error { return e.error }

func projectReadDeadline(parent, snapshot context.Context, started bool, readErr error) bool {
	return parent.Err() == nil && errors.Is(snapshot.Err(), context.DeadlineExceeded) &&
		started && readErr == nil
}

func scanAutomaticProjects(ctx context.Context, projects []string, cursor *string, generate func(string) (bool, error)) (bool, error) {
	var firstDeadline error
	for _, project := range projects {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		*cursor = project
		worked, err := generate(project)
		if automaticProjectRefused(err) {
			continue
		}
		var deadline *automaticProjectDeadlineError
		if errors.As(err, &deadline) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if firstDeadline == nil {
				firstDeadline = err
			}
			continue
		}
		if err != nil {
			return false, err
		}
		if worked {
			return true, nil
		}
	}
	return false, firstDeadline
}
