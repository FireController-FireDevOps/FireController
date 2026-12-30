//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestPendingReplacementGetsBoundaryBeforeNextDrain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fc-wake")
	if err := os.WriteFile(path, []byte("replacement"), 0700); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		// The activity channels must belong to this fake-time bubble so
		// synctest can observe the updater's blocked reservation.
		previous := activity
		activity = newWakeActivity()
		defer func() { activity = previous }()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		firstInHand := make(chan struct{})
		releaseFirst := make(chan struct{})
		order := make(chan string, 2)
		followDone, updateDone := make(chan struct{}), make(chan struct{})
		claim := client.HostWakeClaim{WorkerID: "worker", Kind: "codex", Target: "thread", ClaimGeneration: 3}
		next := func() wakeState {
			return wakeState{Cursor: "cursor", Pending: map[string]client.HostWakeAttentionItem{"worker": {HostWakeClaim: claim, Sequence: 9}}}
		}
		write := func(string, wakeState) error { return nil }
		go func() {
			defer close(followDone)
			first := next()
			if err := drainWithStateWriter(ctx, &fakeHostWake{}, "local-host", "", &first, func(context.Context, string) error {
				close(firstInHand)
				select {
				case <-releaseFirst:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}, write); err != nil {
				return
			}
			// Real follower behavior: the next batch can start immediately
			// when the previous durable enqueue and restoration completes.
			second := next()
			_ = drainWithStateWriter(ctx, &fakeHostWake{}, "local-host", "", &second, func(context.Context, string) error {
				order <- "drain"
				return nil
			}, write)
		}()
		defer func() {
			cancel()
			<-followDone
		}()
		<-firstInHand
		u := &selfUpdate{managed: true, executable: path, look: time.Millisecond,
			execute: func(string, []string, []string) error {
				order <- "replacement"
				return os.ErrPermission
			}}
		go func() { defer close(updateDone); u.run(ctx) }()
		defer func() { cancel(); <-updateDone }()
		// The update observes its new executable while the first wake is
		// in hand. With polling TryLock it misses the immediately following
		// safe boundary, since the next probe would be at 51ms.
		time.Sleep(2 * time.Millisecond)
		synctest.Wait()
		close(releaseFirst)
		select {
		case got := <-order:
			if got != "replacement" {
				t.Fatalf("pending replacement was overtaken by %s", got)
			}
		case <-time.After(time.Second):
			t.Fatal("replacement never obtained the safe boundary")
		}
		select {
		case got := <-order:
			if got != "drain" {
				t.Fatalf("delivery did not resume after failed exec: %s", got)
			}
		case <-time.After(time.Second):
			t.Fatal("failed exec left delivery blocked")
		}
	})
}

func TestActivityCancellationReleasesAdmissionWithoutCuttingOffCurrentDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newWakeActivity()
		ctx := t.Context()
		if err := a.Lock(ctx); err != nil {
			t.Fatal(err)
		}
		replacement, cancelReplacement := context.WithCancel(ctx)
		defer cancelReplacement()
		replaced := make(chan error, 1)
		go func() { replaced <- a.Lock(replacement) }()
		synctest.Wait() // replacement owns admission, but drain is in hand
		next, cancelNext := context.WithCancel(ctx)
		defer cancelNext()
		admitted := make(chan error, 1)
		go func() { admitted <- a.Lock(next) }()
		synctest.Wait() // next drain waits behind the reservation
		cancelNext()
		if err := <-admitted; err != context.Canceled {
			t.Fatalf("canceled drain did not leave admission wait: %v", err)
		}
		cancelReplacement()
		if err := <-replaced; err != context.Canceled {
			t.Fatalf("canceled replacement did not leave activity wait: %v", err)
		}
		if a.TryLock() {
			a.Unlock()
			t.Fatal("cancellation released the current drain's activity")
		}
		a.Unlock()
		if !a.TryLock() {
			t.Fatal("canceled replacement left its reservation behind")
		}
		a.Unlock()
	})
}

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
