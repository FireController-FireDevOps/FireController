//go:build !windows

package clientupdate

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func failedHelperTrial(t *testing.T) Installation {
	t.Helper()
	i, _ := interruptedHelperTransition(t)
	if restored, err := startFixtureHelper(t.Context(), i, revisionB); err != nil || restored {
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
	if ok, err := startFixtureHelper(t.Context(), i, revisionB); !ok || err != nil {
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
		if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB); err != nil || restored {
			t.Fatal(restored, err)
		}
	}
	// The follower has cached its state and holds the update lock.
	prior := f.handler.Load()
	mux := http.NewServeMux()
	var once sync.Once
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() {
			if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB); err != nil || !restored {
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
	_, err := startFixtureHelperWithRename(t.Context(), i, revisionB, func(from, to string) error {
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
	if _, err := startFixtureHelper(t.Context(), i, revisionA); err != nil {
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
	if restored, err := startFixtureHelper(t.Context(), i, revisionB); !restored || err == nil || i.HelperRevision() != revisionA {
		t.Fatal("expected the previous helper and a bookkeeping error", restored, err, i.HelperRevision())
	}
	trial, found, err := i.readHelperTrial()
	if err != nil || !found || !trial.Rollback || trial.Revision != revisionB || trial.ID == "" {
		t.Fatalf("rollback evidence lost: %+v %v %v", trial, found, err)
	}
	if err := i.ConfirmHelper(t.Context(), revisionA, ""); err == nil {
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
	if _, err := startFixtureHelper(t.Context(), i, revisionA); err != nil {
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
	if restored, err := startFixtureHelper(t.Context(), i, revisionB); !restored || err == nil {
		t.Fatalf("rollback should restore binary and retain error: %v %v", restored, err)
	}
	if err := os.Chmod(i.statePath(), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(i.statePath()); err != nil || !bytes.Equal(original, got) {
		t.Fatalf("unreadable state overwritten: %v", err)
	}
	if restored, err := startFixtureHelper(t.Context(), i, revisionA); restored || err != nil {
		t.Fatalf("recovery startup: %v %v", restored, err)
	}
	got := i.readState()
	if !got.exhausted(revisionB) || got.Rollbacks != 1 || !got.Failure.Reported ||
		got.Failure.ReportTarget == nil || *got.Failure.ReportTarget != *target {
		t.Fatalf("recovery lost prior destination or rollback: %+v %+v", got, got.Failure)
	}
}

func TestSameRevisionRollbackInterruptedAfterRename(t *testing.T) {
	i, _ := interruptedHelperTransition(t)
	release := filepath.Join(i.Root, revisionA)
	if err := writeFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(revisionA).programs["fc-wake"]), 0o755); err != nil {
		t.Fatal(err)
	}
	if installed, err := i.installHelper(release, revisionA, false); err != nil || !installed {
		t.Fatal(installed, err)
	}
	// A is now on trial, and the settled rollback is also A.
	for range helperStarts {
		if restored, err := startFixtureHelper(t.Context(), i, revisionA); err != nil || restored {
			t.Fatal(restored, err)
		}
	}
	interrupted := errors.New("interrupted after rollback rename")
	_, err := startFixtureHelperWithRename(t.Context(), i, revisionA, func(from, to string) error {
		if err := os.Rename(from, to); err != nil {
			return err
		}
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	// No helper startup or updater read may reconcile this boundary before
	// asking status: the restored file is A, but the retained rejected trial
	// also names A.
	if i.HelperOnTrial() {
		t.Fatal("settled fallback still reported on trial")
	}
	if _, err := os.Stat(i.helperTrialPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("status did not retire completed rollback journal", err)
	}
	if restored, err := startFixtureHelper(t.Context(), i, revisionA); restored || err != nil || i.HelperOnTrial() {
		t.Fatal("completed same-revision rollback was retried", restored, err)
	}
	if got := i.readState(); got.Rollbacks != 1 || !got.exhausted(revisionA) {
		t.Fatal("failed same-revision trial not retained exactly once", got)
	}
	if _, err := os.Stat(i.helperTrialPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed trial not retired", err)
	}
}

func TestUpdaterHelperLockWaitCancellation(t *testing.T) {
	f := setup(t)
	synctest.Test(t, func(t *testing.T) {
		unlock, err := f.lockHelper()
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		for name, call := range map[string]func(context.Context) error{
			"check": func(ctx context.Context) error { _, err := f.Check(ctx); return err },
			"write": func(ctx context.Context) error { return f.writeStateContext(ctx, State{}) },
			"start": func(ctx context.Context) error {
				_, err := startFixtureHelper(ctx, f.Installation, revisionB)
				return err
			},
			"confirm": func(ctx context.Context) error { return f.ConfirmHelper(ctx, revisionB, "") },
			"install": func(ctx context.Context) error {
				var state State
				_, err := f.installHelperForUpdate(ctx, "", revisionB, false, &state)
				return err
			},
			"report": func(ctx context.Context) error {
				f.report(ctx, nil, f.binding)
				return ctx.Err()
			},
		} {
			func() {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- call(ctx) }()
				synctest.Wait()
				select {
				case err := <-done:
					t.Fatalf("%s did not wait for held lock: %v", name, err)
				default:
				}
				cancel()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Fatal(name, err)
					}
				case <-time.After(time.Second):
					t.Fatal(name, "helper lock did not promptly release its wait")
				}
			}()
		}
	})
}

func TestSuccessfulServiceUpdateSupersedesRollbackDuringRequest(t *testing.T) {
	f := setup(t)
	f.publish(newRelease(revisionB))
	if _, err := f.checkNow(); err != nil {
		t.Fatal(err)
	}
	for range helperStarts {
		if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB); err != nil || restored {
			t.Fatal(restored, err)
		}
	}
	f.publish(newRelease(revisionC))
	prior := f.handler.Load()
	mux := http.NewServeMux()
	var once sync.Once
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/client-bundles/") {
			once.Do(func() {
				if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB); err != nil || !restored {
					t.Errorf("rollback: %v, %v", restored, err)
				}
			})
		}
		prior.ServeHTTP(w, r)
	})
	f.handler.Store(mux)
	if result, err := f.checkNow(); err != nil || result.State != "updated" || f.HelperRevision() != revisionC {
		t.Fatal(result, err, f.HelperRevision())
	}
	if got := f.readState(); got.Rollbacks != 1 || got.Failure != nil || f.issues("open") != 0 {
		t.Fatal("successful C resurrected obsolete B failure", got, got.Failure)
	}
}

func TestManualHelperSelectionRemediesEarlierButNotLaterRollback(t *testing.T) {
	i := failedHelperTrial(t)
	working := i.readState()
	if restored, err := startFixtureHelper(t.Context(), i, revisionB); !restored || err != nil {
		t.Fatal(restored, err)
	}
	release := filepath.Join(i.Root, revisionB)
	if err := writeFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(revisionB).programs["fc-wake"]), 0o755); err != nil {
		t.Fatal(err)
	}
	if installed, err := i.installHelperForUpdate(t.Context(), release, revisionB, false, &working); !installed || err != nil {
		t.Fatal(installed, err)
	}
	if working.Rollbacks != 1 || !working.exhausted(revisionB) {
		t.Fatal("manual transition did not adopt earlier rollback", working)
	}
	working.clearFailure()
	if err := i.writeStateContext(t.Context(), working); err != nil || i.readState().Failure != nil {
		t.Fatal("manual retry failed to remedy earlier rollback", err, i.readState())
	}
	for range helperStarts + 1 {
		if _, err := startFixtureHelper(t.Context(), i, revisionB); err != nil {
			t.Fatal(err)
		}
	}
	if err := i.writeStateContext(t.Context(), working); err != nil {
		t.Fatal(err)
	}
	if got := i.readState(); got.Rollbacks != 2 || !got.exhausted(revisionB) {
		t.Fatal("newer rollback was erased by old success", got)
	}
}

func TestInterruptedHelperReplacementPreservesPriorRollbackIntent(t *testing.T) {
	for _, target := range []string{revisionC, revisionA} {
		t.Run(target, func(t *testing.T) {
			i := failedHelperTrial(t)
			prior, found, err := i.activeHelperTrial()
			if err != nil || !found || prior.ID == "" {
				t.Fatal(prior, found, err)
			}
			interrupted := errors.New("controlled interrupted rename")
			failRename := func(_, _ string) error { return interrupted }
			if restored, err := startFixtureHelperWithRename(t.Context(), i, revisionB, failRename); restored || !errors.Is(err, interrupted) {
				t.Fatal(restored, err)
			}
			release := filepath.Join(i.Root, target)
			if err := writeFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(target).programs["fc-wake"]), 0o755); err != nil {
				t.Fatal(err)
			}
			working := i.readState()
			if installed, err := i.installHelperTransitionWithRename(t.Context(), release, target, false, false, &working, failRename); installed || !errors.Is(err, interrupted) {
				t.Fatal(installed, err)
			}
			retained, found, err := i.activeHelperTrial()
			if err != nil || !found || retained.ID != prior.ID || !retained.Rollback {
				t.Fatal("interrupted replacement lost rejected prior trial", retained, found, err)
			}
			// An already running B must not confirm the rejected trial.
			if err := i.ConfirmHelper(t.Context(), revisionB, prior.ID); err != nil {
				t.Fatal(err)
			}
			if retained, found, err := i.activeHelperTrial(); err != nil || !found || !retained.Rollback {
				t.Fatal("rejected helper confirmed", retained, found, err)
			}
			if binaryRevision(i.previousHelper()) != revisionA {
				t.Fatal("settled fallback was overwritten")
			}
			// A stop after the actual rollback rename must also recover the
			// prior failure, including when A is the new prepared revision.
			if restored, err := startFixtureHelperWithRename(t.Context(), i, revisionB, func(from, to string) error {
				if err := os.Rename(from, to); err != nil {
					return err
				}
				return interrupted
			}); restored || !errors.Is(err, interrupted) {
				t.Fatal(restored, err)
			}
			// If A also names the replacement, recovery must still retire
			// the rejected prior journal, not create a new A trial.
			state, err := i.readStateForUpdate()
			if err != nil || !state.exhausted(revisionB) || state.LastRollbackTrial != prior.ID || state.Rollbacks != 1 ||
				i.HelperRevision() != revisionA || i.HelperOnTrial() {
				t.Fatal("rollback recovery lost failure or left stale trial", state, err)
			}
		})
	}
}

func TestPendingHelperRollbackCannotBeClearedBySameRevisionUpdate(t *testing.T) {
	f := setup(t)
	release := newRelease(revisionB)
	if _, err := f.Install(t.Context(), f.local(release), false); err != nil {
		t.Fatal(err)
	}
	for range helperStarts {
		if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB); restored || err != nil {
			t.Fatal(restored, err)
		}
	}
	interrupted := errors.New("controlled failed rollback rename")
	if restored, err := startFixtureHelperWithRename(t.Context(), f.Installation, revisionB, func(_, _ string) error { return interrupted }); restored || !errors.Is(err, interrupted) {
		t.Fatal(restored, err)
	}
	prior := f.readState()
	if !prior.exhausted(revisionB) {
		t.Fatal(prior)
	}
	if result, err := f.Install(t.Context(), f.local(release), false); !errors.Is(err, errPendingHelperRollback) {
		t.Fatal("same revision local install falsely succeeded", result, err)
	}
	working := f.readState()
	if installed, err := f.installHelperForUpdate(t.Context(), filepath.Join(f.Root, revisionB), revisionB, false, &working); installed || !errors.Is(err, errPendingHelperRollback) {
		t.Fatal("same revision helper install falsely succeeded", installed, err)
	}
	f.publish(release)
	if result, err := f.Update(t.Context(), f.binding, false); !errors.Is(err, errPendingHelperRollback) {
		t.Fatal("same revision service update falsely succeeded", result, err)
	}
	if got := f.readState(); !got.exhausted(revisionB) || got.LastRollbackTrial != prior.LastRollbackTrial || got.Rollbacks != prior.Rollbacks {
		t.Fatal("pending failure was cleared", got)
	}
	if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB); !restored || err != nil {
		t.Fatal(restored, err)
	}
	if got := f.readState(); !got.exhausted(revisionB) || got.LastRollbackTrial != prior.LastRollbackTrial || f.HelperRevision() != revisionA {
		t.Fatal("restoring settled fallback lost retained failure", got)
	}
}

func TestRecordedHelperRejectionSurvivesFailedMarkerAndRename(t *testing.T) {
	f := setup(t)
	b := newRelease(revisionB)
	if _, err := f.Install(t.Context(), f.local(b), false); err != nil {
		t.Fatal(err)
	}
	otherKey := strings.Repeat("b", 64)
	restored, id, err := beginFixtureHelper(t.Context(), f.Installation, revisionB, otherKey)
	if restored || err != nil || id == "" {
		t.Fatal(restored, id, err)
	}
	for range helperStarts {
		if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB); restored || err != nil {
			t.Fatal(restored, err)
		}
	}
	wake := filepath.Dir(f.helper())
	if err := os.Chmod(wake, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(wake, 0700)
	if probe, err := os.CreateTemp(wake, "permission-probe"); err == nil {
		_ = probe.Close()
		_ = os.Remove(probe.Name())
		t.Skip("test requires directory mode enforcement")
	}
	// The journal and previous helper cannot be changed, but the root
	// update state can durably record B's rejection.
	if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB); restored || err == nil {
		t.Fatal(restored, err)
	}
	original, found, err := f.readHelperTrial()
	if err != nil || !found || original.Rollback || original.ID != id || original.Starts != helperStarts {
		t.Fatal("fixture did not retain unmarked exhausted trial", original, found, err)
	}
	state := f.readState()
	if !state.exhausted(revisionB) || state.LastRollbackTrial != id || state.Rollbacks != 1 || f.HelperRevision() != revisionB {
		t.Fatal("fixture did not record exact rejection", state)
	}
	if err := os.Chmod(wake, 0700); err != nil {
		t.Fatal(err)
	}
	// Another already-running project cannot confirm the rejected B.
	if err := f.ConfirmHelper(t.Context(), revisionB, id); err != nil {
		t.Fatal(err)
	}
	retained, found, err := f.activeHelperTrial()
	if err != nil || !found || !retained.Rollback || retained.ID != id {
		t.Fatal("recorded rejection lost on confirmation", retained, found, err)
	}
	if result, err := f.Install(t.Context(), f.local(b), false); !errors.Is(err, errPendingHelperRollback) {
		t.Fatal("same revision accepted rejected helper", result, err)
	}
	if restored, id, err := beginFixtureHelper(t.Context(), f.Installation, revisionB, otherKey); !restored || id != "" || err != nil {
		t.Fatal("other helper did not finish rollback", restored, id, err)
	}
	if got := f.readState(); got.Rollbacks != 1 || got.LastRollbackTrial != state.LastRollbackTrial || !got.exhausted(revisionB) || f.HelperRevision() != revisionA || f.HelperOnTrial() {
		t.Fatal("settled fallback or exact failure lost", got)
	}
}

func TestExhaustedStartCountWithoutRejectionStillConfirms(t *testing.T) {
	i := failedHelperTrial(t)
	trial, found, err := i.activeHelperTrial()
	if err != nil || !found || trial.Starts != helperStarts || trial.Rollback || trial.ID == "" {
		t.Fatal(trial, found, err)
	}
	if state := i.readState(); state.LastRollbackTrial == trial.ID {
		t.Fatal("fixture already rejected", state)
	}
	if err := i.ConfirmHelper(t.Context(), revisionB, trial.ID); err != nil || i.HelperOnTrial() || i.HelperRevision() != revisionB {
		t.Fatal("three starts alone blocked healthy confirmation", err)
	}
}

// The rollback rename can succeed while both the explicit rollback-marker
// write and the separate state write fail. Retain exactly the files that
// survive that interruption, including the exhausted but unmarked trial.
func TestUnmarkedSameRevisionRollbackRecovery(t *testing.T) {
	for _, preparedReplacement := range []bool{false, true} {
		name := "same_revision"
		if preparedReplacement {
			name = "prepared_replacement"
		}
		t.Run(name, func(t *testing.T) {
			i := settledTrialFixture(t, revisionA)
			installTrialHelper(t, i, revisionB)
			failedRevision := revisionB
			if !preparedReplacement {
				// Install A again without replacing the settled fallback A.
				installTrialHelper(t, i, revisionA)
				failedRevision = revisionA
			}
			for range helperStarts {
				if restored, err := startFixtureHelper(t.Context(), i, failedRevision); restored || err != nil {
					t.Fatal(restored, err)
				}
			}
			failed, found, err := i.activeHelperTrial()
			if err != nil || !found || failed.Starts != helperStarts || failed.Rollback || failed.ID == "" {
				t.Fatal("expected exhausted but unmarked trial", failed, found, err)
			}
			if preparedReplacement {
				// Replacement A has been prepared but not renamed. The prior B
				// is still running and reaches rollback before A's install.
				release := filepath.Join(i.Root, revisionA)
				if err := writeFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(revisionA).programs["fc-wake"]), 0o755); err != nil {
					t.Fatal(err)
				}
				interrupted := errors.New("interrupted before replacement rename")
				working := i.readState()
				if installed, err := i.installHelperTransitionWithRename(t.Context(), release, revisionA, false, false, &working, func(_, _ string) error { return interrupted }); installed || !errors.Is(err, interrupted) {
					t.Fatal(installed, err)
				}
			}
			// Both journal marker and state writes failed, but .previous was
			// restored. Model the exact durable rename boundary directly.
			if err := os.Rename(i.previousHelper(), i.helper()); err != nil {
				t.Fatal(err)
			}
			if i.HelperRevision() != revisionA {
				t.Fatal("fixture did not restore A")
			}
			if _, err := os.Lstat(i.previousHelper()); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("fixture retained the previous pathname", err)
			}
			// Status must reconcile the retained trial before loading the
			// failure, including when the marker write itself failed.
			status, err := i.Status()
			if err != nil || status.HelperRevision != revisionA || status.HelperOnTrial ||
				status.Failure == nil || status.Failure.Revision != failedRevision || status.Failure.Attempts != maxAttempts {
				t.Fatalf("status did not reconcile the completed rollback: %+v %v", status, err)
			}
			state, err := i.loadState()
			if err != nil || !state.exhausted(failedRevision) || state.LastRollbackTrial != failed.ID || state.Rollbacks != 1 || i.HelperOnTrial() {
				t.Fatalf("unmarked completed rollback was not recovered: %+v %v", state, err)
			}
			if _, err := os.Stat(i.helperTrialPath()); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("completed journal was not retired", err)
			}
			// The next trial must preserve the restored settled helper so a
			// second failing update can roll back too.
			installTrialHelper(t, i, revisionC)
			if binaryRevision(i.previousHelper()) != revisionA {
				t.Fatal("next trial did not preserve the settled fallback")
			}
			for start := 1; start <= helperStarts+1; start++ {
				if restored, err := startFixtureHelper(t.Context(), i, revisionC); restored != (start > helperStarts) || err != nil {
					t.Fatal(start, restored, err)
				}
			}
			if state := i.readState(); state.Rollbacks != 2 || !state.exhausted(revisionC) || i.HelperRevision() != revisionA || i.HelperOnTrial() {
				t.Fatal("subsequent rollback failed or counted twice", state)
			}
		})
	}
}

func TestUnrecoverableStateDoesNotAuthorizeOtherHelperStartOrConfirmation(t *testing.T) {
	i := settledTrialFixture(t, revisionA)
	installTrialHelper(t, i, revisionB)
	var trialID string
	for range helperStarts {
		restored, id, err := beginFixtureHelper(t.Context(), i, revisionB, fixtureHelperKey)
		if restored || err != nil || id == "" {
			t.Fatal(restored, id, err)
		}
		trialID = id
	}
	if err := os.Mkdir(i.statePath(), 0o700); err != nil {
		t.Fatal(err)
	}
	otherKey := strings.Repeat("b", 64)
	if restored, id, err := beginFixtureHelper(t.Context(), i, revisionB, otherKey); restored || id != "" || err == nil {
		t.Fatal("unreconciled state authorized a new helper start", restored, id, err)
	}
	if err := i.ConfirmHelper(t.Context(), revisionB, trialID); err == nil || !i.HelperOnTrial() {
		t.Fatal("unreconciled state authorized confirmation", err)
	}
	if restored, _, err := beginFixtureHelper(t.Context(), i, revisionB, fixtureHelperKey); !restored || err == nil || i.HelperRevision() != revisionA {
		t.Fatal("the exhausted helper did not restore fallback", restored, err)
	}
	if err := os.Remove(i.statePath()); err != nil {
		t.Fatal(err)
	}
	if state, err := i.readStateForUpdate(); err != nil || !state.exhausted(revisionB) || state.Rollbacks != 1 || state.LastRollbackTrial != trialID {
		t.Fatal("the exact rejected trial was not recovered", state, err)
	}
}
