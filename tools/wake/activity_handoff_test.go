package main

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func TestActivityHandsOffAfterConcurrentDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newWakeActivity()
		for range 2 {
			if err := a.RLock(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		waiting := make(chan error, 1)
		go func() { waiting <- a.Lock(t.Context()) }()
		synctest.Wait()
		ctx, stop := context.WithCancel(t.Context())
		late := make(chan error, 1)
		go func() { late <- a.RLock(ctx) }()
		synctest.Wait()
		stop()
		if err := <-late; !errors.Is(err, context.Canceled) {
			t.Fatal("delivery overtook pending replacement", err)
		}
		a.RUnlock()
		synctest.Wait()
		select {
		case <-waiting:
			t.Fatal("moved during delivery")
		default:
		}
		a.RUnlock()
		if err := <-waiting; err != nil {
			t.Fatal(err)
		}
		a.Unlock()
		if err := a.RLock(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, stop = context.WithCancel(t.Context())
		go func() { waiting <- a.Lock(ctx) }()
		synctest.Wait()
		stop()
		if err := <-waiting; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := a.RLock(t.Context()); err != nil {
			t.Fatal(err)
		}
		a.RUnlock()
		a.RUnlock()
		if !a.TryLock() {
			t.Fatal("cancel left work locked")
		}
		a.Unlock()
	})
}
