package main

import "context"

// One follower drains wake work synchronously, and one updater may replace
// the process. Reserve admission before waiting for the activity slot, so a
// pending replacement cannot be overtaken by another drain. Both waits are
// cancellable; a failed exec releases the same slot for delivery to resume.
type wakeActivity struct {
	admission chan struct{}
	inHand    chan struct{}
}

func newWakeActivity() *wakeActivity {
	return &wakeActivity{admission: make(chan struct{}, 1), inHand: make(chan struct{}, 1)}
}

var activity = newWakeActivity()

func takeActivity(ctx context.Context, slot chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case slot <- struct{}{}:
		// Cancellation may be ready at the same time as acquisition.
		if err := ctx.Err(); err != nil {
			<-slot
			return err
		}
		return nil
	}
}

func (a *wakeActivity) Lock(ctx context.Context) error {
	if err := takeActivity(ctx, a.admission); err != nil {
		return err
	}
	defer func() { <-a.admission }()
	return takeActivity(ctx, a.inHand)
}

func (a *wakeActivity) Unlock() { <-a.inHand }

func (a *wakeActivity) TryLock() bool {
	select {
	case a.admission <- struct{}{}:
		defer func() { <-a.admission }()
	default:
		return false
	}
	select {
	case a.inHand <- struct{}{}:
		return true
	default:
		return false
	}
}
