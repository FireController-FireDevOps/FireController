package backupphase

import (
	"context"
	"errors"
)

// Stop records why a phase stopped before cleanup or another cancellation can
// change what its caller observes. NoStop includes independent failures.
type Stop uint8

const (
	NoStop Stop = iota
	CallerStop
	TimeoutStop
	DeployStop
)

func ContextStop(ctx context.Context) Stop {
	if ctx == nil || ctx.Err() == nil {
		return NoStop
	}
	if ctx.Err() == context.DeadlineExceeded {
		return TimeoutStop
	}
	if errors.Is(context.Cause(ctx), ErrCancelledByDeploy) {
		return DeployStop
	}
	return CallerStop
}

// stopped keeps the original public error code and only the observed cause.
type stopped struct {
	stop   Stop
	public error
}

func (e *stopped) Error() string { return e.public.Error() }
func (e *stopped) Unwrap() error { return e.public }
func (e *stopped) Is(target error) bool {
	switch e.stop {
	case DeployStop:
		return target == ErrCancelledByDeploy || target == context.Canceled
	case CallerStop:
		return target == context.Canceled
	case TimeoutStop:
		return target == context.DeadlineExceeded
	}
	return false
}
func (s Stop) With(public error) error {
	if s == NoStop || public == nil {
		return public
	}
	return &stopped{s, public}
}

// RecordedStop recognizes only stops already recorded by this package. It
// does not infer a cause from context or a caller's Is implementation.
// Every branch of a joined error must carry the same recorded stop.
func RecordedStop(err error) Stop {
	if e, ok := err.(*stopped); ok {
		return e.stop
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var result Stop
		for _, child := range joined.Unwrap() {
			reason := RecordedStop(child)
			if reason == NoStop || result != NoStop && reason != result {
				return NoStop
			}
			result = reason
		}
		return result
	}
	if err == nil {
		return NoStop
	}
	return RecordedStop(errors.Unwrap(err))
}

// Observe translates a raw operation result at its boundary. A previously
// recorded stop is final. A joined failure needs agreement from every cause.
// The optional classifier recognizes only exact package-specific markers.
func Observe(ctx context.Context, err error, marker func(error) bool) Stop {
	if err == nil {
		return NoStop
	}
	if e, ok := err.(*stopped); ok {
		return e.stop
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var result Stop
		for _, child := range joined.Unwrap() {
			reason := Observe(ctx, child, marker)
			if reason == NoStop || result != NoStop && reason != result {
				return NoStop
			}
			result = reason
		}
		return result
	}
	if marker != nil && marker(err) || err == context.Canceled || err == ErrCancelledByDeploy {
		if ContextStop(ctx) == DeployStop {
			return DeployStop
		}
		return CallerStop
	}
	if err == context.DeadlineExceeded {
		return TimeoutStop
	}
	return Observe(ctx, errors.Unwrap(err), marker)
}
