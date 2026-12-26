//go:build !windows

package clientupdate

import (
	"bytes"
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
	trial, found, err := i.readHelperTrial()
	if err != nil || !found || !trial.Rollback || trial.Revision != revisionB || trial.ID == "" {
		t.Fatalf("rollback evidence lost: %+v %v %v", trial, found, err)
	}
	if err := i.ConfirmHelper(revisionA); err == nil {
		t.Fatal("confirmed while rollback state unavailable")
	}
	if err := os.Remove(i.statePath()); err != nil {
		t.Fatal(err)
	}
	// A client update can recover the exact rollback even if the restarted
	// helper never reaches its confirmation callback.
	state, err := i.readStateForUpdate()
	if err != nil || !state.exhausted(revisionB) || state.LastRollbackTrial != trial.ID || state.Rollbacks != 1 {
		t.Fatalf("rollback not recovered: %+v %v", state, err)
	}
	if installed, err := i.installHelper(t.TempDir(), revisionB, true); err != nil || installed {
		t.Fatalf("failed revision reinstalled: %v %v", installed, err)
	}
	if _, err := i.StartHelper(revisionA); err != nil {
		t.Fatal(err)
	}
	if got := i.readState(); got.Rollbacks != 1 {
		t.Fatalf("rollback recorded twice: %+v", got)
	}
	if _, err := os.Stat(i.helperTrialPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal not retired after durable recovery: %v", err)
	}
}

func TestUnreadableStatePreservesPendingReportAndRecoversRollback(t *testing.T) {
	i := failedHelperTrial(t)
	target := &reportTarget{Binding: Binding{ProfilesFile: "original", Profile: "original"}, Identity: "report", Reference: "reference", ResolutionKey: "resolution"}
	state := State{Failure: &Failure{Reported: true, ReportTarget: target}}
	if err := i.writeState(state); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(i.statePath())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(i.statePath(), 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(i.statePath(), 0o600)
	if _, err := os.ReadFile(i.statePath()); err == nil {
		t.Skip("test requires file mode enforcement")
	}
	// The parent directory remains writable: a permissive fallback could
	// overwrite this inaccessible file successfully with empty state.
	if err := i.writeState(State{CheckedAt: time.Now()}); err == nil {
		t.Fatal("cached writer accepted unreadable state")
	}
	if restored, err := i.StartHelper(revisionB); !restored || err == nil {
		t.Fatalf("rollback should restore binary and retain error: %v %v", restored, err)
	}
	if err := os.Chmod(i.statePath(), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(i.statePath()); err != nil || !bytes.Equal(original, got) {
		t.Fatalf("unreadable state overwritten: %v", err)
	}
	if restored, err := i.StartHelper(revisionA); restored || err != nil {
		t.Fatalf("recovery startup: %v %v", restored, err)
	}
	got := i.readState()
	if !got.exhausted(revisionB) || got.Rollbacks != 1 || !got.Failure.Reported ||
		got.Failure.ReportTarget == nil || *got.Failure.ReportTarget != *target {
		t.Fatalf("recovery lost prior destination or rollback: %+v %+v", got, got.Failure)
	}
}
