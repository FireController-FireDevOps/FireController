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
