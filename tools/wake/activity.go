package main

import (
	"context"
	"math"

	"golang.org/x/sync/semaphore"
)

// Independent workers must be able to deliver concurrently. A queued
// replacement reserves the next turn while current deliveries finish.
// Only the outer operation takes a slot, including any nested reports.
const allSlots = math.MaxInt64

type wakeActivity struct{ slots *semaphore.Weighted }

func newWakeActivity() *wakeActivity { return &wakeActivity{slots: semaphore.NewWeighted(allSlots)} }

var activity = newWakeActivity()

func (a *wakeActivity) RLock(ctx context.Context) error { return a.slots.Acquire(ctx, 1) }
func (a *wakeActivity) RUnlock()                        { a.slots.Release(1) }
func (a *wakeActivity) Lock(ctx context.Context) error  { return a.slots.Acquire(ctx, allSlots) }
func (a *wakeActivity) Unlock()                         { a.slots.Release(allSlots) }
func (a *wakeActivity) TryLock() bool                   { return a.slots.TryAcquire(allSlots) }
