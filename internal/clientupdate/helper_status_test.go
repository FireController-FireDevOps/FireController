//go:build !windows

package clientupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestHelperStatusWaitsForCoherentTransition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		i, next := interruptedHelperTransition(t)
		if err := writeJSON(i.helperTrialPath(), helperTrial{Revision: revisionB}); err != nil {
			t.Fatal(err)
		}
		unlock, err := i.lockHelper()
		if err != nil {
			t.Fatal(err)
		}
		locked := true
		defer func() {
			if locked {
				unlock()
			}
		}()

		type result struct {
			status Status
			err    error
		}
		status := make(chan result, 1)
		trial := make(chan bool, 1)
		go func() {
			s, err := i.Status()
			status <- result{s, err}
		}()
		go func() {
			trial <- i.HelperOnTrial()
		}()
		// Both readers either finished or reached the contended lock retry sleep.
		// A reader that bypasses the lock can never satisfy this checkpoint silently.
		synctest.Wait()
		select {
		case got := <-status:
			t.Fatalf("status bypassed the helper transition: %+v", got)
		case got := <-trial:
			t.Fatalf("trial status bypassed the helper transition: %v", got)
		default:
		}

		// Finish the same journal-before-rename transition installHelper uses.
		if err := writeJSON(i.helperTrialPath(), helperTrial{Revision: revisionC, BeforeRevision: revisionB}); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, i.helper()); err != nil {
			t.Fatal(err)
		}
		unlock()
		locked = false
		select {
		case got := <-status:
			if got.err != nil || got.status.HelperRevision != revisionC || !got.status.HelperOnTrial {
				t.Fatal("status did not observe one coherent transition", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("status remained blocked after the transition")
		}
		select {
		case got := <-trial:
			if !got {
				t.Fatal("new helper reported settled")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("trial status remained blocked after the transition")
		}
	})
}

func TestHelperStatusWithoutInstallationDoesNotCreateIt(t *testing.T) {
	i := Installation{Root: filepath.Join(t.TempDir(), "absent")}
	s, err := i.Status()
	if err != nil || s.HelperRevision != "" || s.HelperOnTrial {
		t.Fatal(s, err)
	}
	if _, err := os.Stat(i.Root); !os.IsNotExist(err) {
		t.Fatal("status created the installation directory", err)
	}
}

func TestHelperStatusContextCancelsWhileTransitionHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		i, _ := interruptedHelperTransition(t)
		unlock, err := i.lockHelper()
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := i.StatusContext(ctx); done <- err }()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatal("status bypassed held transition", err)
		default:
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		default:
			t.Fatal("status ignored cancellation while transition remained held")
		}
	})
}

func TestStatusWaitsForCompleteUpdateWithoutBlockingHelper(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		i := settledTrialFixture(t, revisionA)
		if err := i.selectRelease(revisionA); err != nil {
			t.Fatal(err)
		}
		unlock, held, err := i.lock()
		if err != nil || !held {
			t.Fatal("could not hold update lock", held, err)
		}
		locked := true
		defer func() {
			if locked {
				unlock()
			}
		}()

		type result struct {
			status Status
			err    error
		}
		done := make(chan result, 1)
		go func() {
			status, err := i.Status()
			done <- result{status, err}
		}()
		synctest.Wait()
		select {
		case got := <-done:
			t.Fatalf("status bypassed the active update: %+v", got)
		default:
		}

		// Model the selection, helper replacement and final state write
		// under one update lock, just as Install and follow do.
		if err := i.selectRelease(revisionB); err != nil {
			t.Fatal(err)
		}
		installTrialHelper(t, i, revisionB)
		// The waiting status must not acquire the helper transition lock
		// ahead of the update lock: wake startup still proceeds independently.
		restored, trialID, err := beginFixtureHelper(t.Context(), i, revisionB, fixtureHelperKey)
		if restored || trialID == "" || err != nil {
			t.Fatal("waiting status blocked wake startup", restored, trialID, err)
		}
		updated := time.Now().UTC().Truncate(time.Second)
		if err := i.writeState(State{UpdatedAt: updated}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case got := <-done:
			t.Fatalf("status returned before update completion: %+v", got)
		default:
		}
		unlock()
		locked = false
		select {
		case got := <-done:
			if got.err != nil || got.status.SourceRevision != revisionB ||
				got.status.HelperRevision != revisionB || !got.status.HelperOnTrial ||
				got.status.UpdatedAt != updated.Format(time.RFC3339) {
				t.Fatal("status mixed installation generations", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("status did not finish after the update")
		}
	})
}

func TestStatusContextCancelsWhileUpdateHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		i := settledTrialFixture(t, revisionA)
		unlock, held, err := i.lock()
		if err != nil || !held {
			t.Fatal("could not hold update lock", held, err)
		}
		defer unlock()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := i.StatusContext(ctx); done <- err }()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatal("status bypassed held update", err)
		default:
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		default:
			t.Fatal("status ignored cancellation while update remained held")
		}
	})
}

// The deploy script delegates both selection and cleanup to these Go
// commands. Neither may race a manual or automatic installation.
func TestDeployUpdateAndPruneUseInstallationLock(t *testing.T) {
	f := setup(t)
	bundle := f.local(newRelease(revisionB))
	bundle.DeferPrune = true
	for _, prune := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			unlock, held, err := f.lock()
			if err != nil || !held {
				t.Fatal(held, err)
			}
			defer unlock()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				var err error
				if prune {
					_, err = f.Prune(ctx, revisionA)
				} else {
					_, err = f.Install(ctx, bundle, false)
				}
				done <- err
			}()
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("prune=%t bypassed held update: %v", prune, err)
			default:
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if f.Current() != revisionA {
				t.Fatal("changed selected release under an independent lock")
			}
		})
	}
	if _, err := f.Install(t.Context(), bundle, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Prune(t.Context(), revisionB); err != nil {
		t.Fatal(err)
	}
}
