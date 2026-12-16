package main

import (
	"context"
	"errors"
	"testing"
)

func TestQueuedWakeResumesSameChatWithIndependentBoundedRetry(t *testing.T) {
	const target, socket = "existing-chat", "/local-fixture/control.sock"
	var enqueues, loads int
	var queueCtx, firstResumeCtx context.Context
	err := enqueueThenResumeWake(t.Context(), target, socket,
		func(ctx context.Context, got string) error {
			enqueues++
			queueCtx = ctx
			if _, ok := ctx.Deadline(); !ok || got != target {
				t.Fatal("enqueue lost its timeout or existing target")
			}
			return nil
		},
		func(ctx context.Context, path, got string) (bool, error) {
			loads++
			if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil || path != socket || got != target ||
				!errors.Is(queueCtx.Err(), context.Canceled) {
				t.Fatal("resume lost its independent timeout or exact target")
			}
			if loads == 1 {
				firstResumeCtx = ctx
				return false, context.DeadlineExceeded
			}
			if !errors.Is(firstResumeCtx.Err(), context.Canceled) {
				t.Fatal("retry retained its previous attempt context")
			}
			return true, nil
		})
	if err != nil || enqueues != 1 || loads != 2 {
		t.Fatalf("enqueues=%d resumes=%d: %v", enqueues, loads, err)
	}
}

func TestQueuedWakeDoesNotResumeWithoutLocalHomeOrAfterParentStops(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		socket := ""
		if stop {
			socket = "/local-fixture/control.sock"
		}
		calls := 0
		err := enqueueThenResumeWake(ctx, "existing-chat", socket,
			func(context.Context, string) error {
				calls++
				if stop {
					cancel()
				}
				return nil
			},
			func(context.Context, string, string) (bool, error) {
				t.Fatal("unexpected resume")
				return false, nil
			})
		cancel()
		if calls != 1 || stop && !errors.Is(err, context.Canceled) || !stop && err != nil ||
			errors.Is(err, errWakeQueueNotStarted) {
			t.Fatalf("stopped=%v calls=%d: %v", stop, calls, err)
		}
	}
}

func TestWakeAlreadyLoadedDoesNotRepeatResumeAfterUnsubscribeTimeout(t *testing.T) {
	loads := 0
	err := enqueueThenResumeWake(t.Context(), "existing-chat", "/local-fixture/control.sock",
		func(context.Context, string) error { return nil },
		func(context.Context, string, string) (bool, error) {
			loads++
			return true, context.DeadlineExceeded // Resume receipt exists; unsubscribe did not finish.
		})
	if loads != 1 || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errWakeQueueNotStarted) {
		t.Fatalf("resume calls=%d: %v", loads, err)
	}
}
