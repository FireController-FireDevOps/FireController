//go:build !windows

package clientupdate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The same files exist immediately before or after installHelper's final
// rename. Simulate interruption at that exact boundary without a timing race.
func interruptedHelperTransition(t *testing.T) (Installation, string) {
	t.Helper()
	i := Installation{Root: t.TempDir()}
	for path, revision := range map[string]string{
		i.helper(): revisionB, i.previousHelper(): revisionA, i.helper() + ".new": revisionC,
	} {
		if err := writeFile(path, []byte(newRelease(revision).programs["fc-wake"]), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeJSON(i.helperTrialPath(), helperTrial{
		Revision: revisionC, BeforeRevision: revisionB, BeforeStarts: helperStarts - 1,
	}); err != nil {
		t.Fatal(err)
	}
	return i, i.helper() + ".new"
}

func TestInterruptedHelperTransitionRetainsInstalledTrialAndSettledRollback(t *testing.T) {
	for _, renamed := range []bool{false, true} {
		name, revision, priorStarts := "before_rename", revisionB, helperStarts-1
		if renamed {
			name, revision, priorStarts = "after_rename", revisionC, 0
		}
		t.Run(name, func(t *testing.T) {
			i, next := interruptedHelperTransition(t)
			if renamed {
				if err := os.Rename(next, i.helper()); err != nil {
					t.Fatal(err)
				}
			}
			if !i.HelperOnTrial() {
				t.Fatal("the installed helper lost its trial")
			}
			// A running process of the other revision may neither count nor
			// confirm the installed trial.
			other := revisionC
			if renamed {
				other = revisionB
			}
			if restored, err := startFixtureHelper(t.Context(), i, other); restored || err != nil {
				t.Fatal(restored, err)
			}
			if err := i.ConfirmHelper(t.Context(), other, ""); err != nil || !i.HelperOnTrial() {
				t.Fatal("wrong revision confirmed the trial", err)
			}
			for start := priorStarts + 1; start <= helperStarts+1; start++ {
				restored, err := startFixtureHelper(t.Context(), i, revision)
				if err != nil || restored != (start > helperStarts) {
					t.Fatal(start, restored, err)
				}
			}
			if i.HelperRevision() != revisionA || i.HelperOnTrial() {
				t.Fatal("settled rollback lost", i.HelperRevision())
			}
		})
	}
}

func TestHelperRetryAfterInterruptedTransitionKeepsSettledRollback(t *testing.T) {
	i, _ := interruptedHelperTransition(t)
	release := filepath.Join(i.Root, revisionC)
	if err := writeFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(revisionC).programs["fc-wake"]), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := i.installHelper(release, revisionC, false); err != nil {
		t.Fatal(err)
	}
	if i.HelperRevision() != revisionC || binaryRevision(i.previousHelper()) != revisionA {
		t.Fatal("retry overwrote settled rollback with interrupted trial")
	}
	var journal helperTrial
	if ok, err := readJSON(i.helperTrialPath(), &journal); err != nil || !ok ||
		journal.Revision != revisionC || journal.Starts != 0 ||
		journal.BeforeRevision != revisionB || journal.BeforeStarts != helperStarts-1 {
		t.Fatal("replacement did not retain the interrupted trial in its journal", journal, err)
	}
	for start := 1; start <= helperStarts+1; start++ {
		restored, err := startFixtureHelper(t.Context(), i, revisionC)
		if err != nil || restored != (start > helperStarts) {
			t.Fatal(start, restored, err)
		}
	}
	if i.HelperRevision() != revisionA || i.HelperOnTrial() {
		t.Fatal("settled rollback lost", i.HelperRevision())
	}
}

func TestHelperConfirmationAfterInterruptedTransitionSettlesInstalledRevision(t *testing.T) {
	i, _ := interruptedHelperTransition(t)
	restored, trialID, err := beginFixtureHelper(t.Context(), i, revisionB, fixtureHelperKey)
	if restored || err != nil || trialID == "" {
		t.Fatal("installed helper did not get a trial", restored, err)
	}
	if err := i.ConfirmHelper(t.Context(), revisionB, trialID); err != nil || i.HelperOnTrial() {
		t.Fatal("installed helper did not settle", err)
	}
	release := filepath.Join(i.Root, revisionC)
	if err := writeFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(revisionC).programs["fc-wake"]), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := i.installHelper(release, revisionC, false); err != nil {
		t.Fatal(err)
	}
	if binaryRevision(i.previousHelper()) != revisionB {
		t.Fatal("confirmed helper should be the next rollback")
	}
}

func TestHelperTransitionLockDoesNotWaitForClientUpdateLock(t *testing.T) {
	i, _ := interruptedHelperTransition(t)
	unlock, held, err := i.lock()
	if err != nil || !held {
		t.Fatal("could not hold client update lock", err)
	}
	defer unlock()
	done := make(chan error, 1)
	go func() {
		_, trialID, err := beginFixtureHelper(t.Context(), i, revisionB, fixtureHelperKey)
		if err == nil {
			err = i.ConfirmHelper(t.Context(), revisionB, trialID)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil || i.HelperOnTrial() {
			t.Fatal("helper transition did not settle", err)
		}
	case <-time.After(time.Second):
		t.Fatal("helper transition waited for the independent client update lock")
	}
}
