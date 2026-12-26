//go:build !windows

package clientupdate

import (
	"errors"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"
)

func failedHelperTrial(t *testing.T) Installation {
	t.Helper()
	i, _ := interruptedHelperTransition(t)
	if restored, err := i.StartHelper(revisionB); err != nil || restored {
		t.Fatalf("start at limit: %v, %v", restored, err)
	}
	return i
}

func TestHelperRollbackSurvivesCachedWriter(t *testing.T) {
	i := failedHelperTrial(t)
	release, held, err := i.lock()
	if err != nil || !held {
		t.Fatal("update lock", err)
	}
	defer release()
	cached := i.readState()
	// An unchanged move is about to save its result under the update lock.
	if ok, err := i.StartHelper(revisionB); !ok || err != nil {
		t.Fatal(ok, err)
	}
	cached.CheckedAt = time.Now()
	cached.clearFailure()
	if err := i.writeState(cached); err != nil {
		t.Fatal(err)
	}
	got := i.readState()
	if !got.CheckedAt.Equal(cached.CheckedAt) || got.Failure == nil || got.Failure.Revision != revisionB || got.Failure.Attempts != maxAttempts || got.Failure.Reported {
		t.Fatal("writer lost rollback", got, got.Failure)
	}
}

func TestHelperRollbackDuringServiceRequest(t *testing.T) {
	f := setup(t)
	f.publish(newRelease(revisionB))
	if _, err := f.checkNow(); err != nil {
		t.Fatal(err)
	}
	for range helperStarts {
		if restored, err := f.StartHelper(revisionB); err != nil || restored {
			t.Fatal(restored, err)
		}
	}
	// The follower has cached its state and holds the update lock.
	prior := f.handler.Load()
	mux := http.NewServeMux()
	var once sync.Once
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() {
			if restored, err := f.StartHelper(revisionB); err != nil || !restored {
				t.Errorf("rollback: %v, %v", restored, err)
			}
		})
		prior.ServeHTTP(w, r)
	})
	f.handler.Store(mux)
	if result, err := f.checkNow(); err != nil || result.State != "unchanged" || f.HelperRevision() != revisionA || f.issues("open") != 1 {
		t.Fatal(result, err, f.HelperRevision(), f.readState().Failure)
	}
	// Also guard the final replacement if rollback came after the manifest.
	if installed, err := f.installHelper(t.TempDir(), revisionB, true); err != nil || installed || f.HelperRevision() != revisionA {
		t.Fatal(installed, err, f.HelperRevision())
	}
}

func TestHelperRollbackInterruptedAfterRename(t *testing.T) {
	i := failedHelperTrial(t)
	interrupted := errors.New("interrupted after rename")
	_, err := i.startHelper(revisionB, func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			return err
		}
		// No later code can repair the on-disk state if this process dies here.
		if failed := i.readState().Failure; failed == nil || failed.Revision != revisionB {
			t.Fatalf("no failure at rollback: %+v", failed)
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) || i.HelperRevision() != revisionA || i.HelperOnTrial() {
		t.Fatal(err, i.HelperRevision())
	}
	if _, err := i.StartHelper(revisionA); err != nil {
		t.Fatal(err)
	}
	failure := i.readState().Failure
	if failure == nil || failure.Revision != revisionB || failure.Attempts != maxAttempts || failure.Reported {
		t.Fatalf("previous helper lost failure: %+v", failure)
	}
}

func TestHelperRollbackSurvivesUnwritableState(t *testing.T) {
	i := failedHelperTrial(t)
	if err := os.Mkdir(i.statePath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if restored, err := i.StartHelper(revisionB); !restored || err == nil || i.HelperRevision() != revisionA {
		t.Fatal("expected the previous helper and a bookkeeping error", restored, err, i.HelperRevision())
	}
}
