//go:build !windows

package clientupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var fixtureHelperKey = strings.Repeat("a", 64)

// Every existing fixture models one project helper starting the currently
// installed binary. New identity-specific tests use the actual start result.
func beginFixtureHelper(ctx context.Context, i Installation, revision, key string) (bool, string, error) {
	running, _ := os.Stat(i.helper())
	return i.StartHelper(ctx, revision, key, running)
}

func startFixtureHelper(ctx context.Context, i Installation, revision string) (bool, error) {
	restored, _, err := beginFixtureHelper(ctx, i, revision, fixtureHelperKey)
	return restored, err
}

func startFixtureHelperWithRename(ctx context.Context, i Installation, revision string, rename func(string, string) error) (bool, error) {
	running, _ := os.Stat(i.helper())
	restored, _, err := i.startHelper(ctx, revision, fixtureHelperKey, running, rename)
	return restored, err
}

func installTrialHelper(t *testing.T, i Installation, revision string) {
	t.Helper()
	release := filepath.Join(i.Root, revision)
	if err := writeFile(filepath.Join(release, "bin", "fc-wake"), []byte(newRelease(revision).programs["fc-wake"]), 0o755); err != nil {
		t.Fatal(err)
	}
	if installed, err := i.installHelper(release, revision, false); err != nil || !installed {
		t.Fatal(installed, err)
	}
}

func settledTrialFixture(t *testing.T, revision string) Installation {
	t.Helper()
	i := Installation{Root: t.TempDir()}
	if err := writeFile(i.helper(), []byte(newRelease(revision).programs["fc-wake"]), 0o755); err != nil {
		t.Fatal(err)
	}
	return i
}

func TestHelperTrialCountsSeparateStableProjectStarts(t *testing.T) {
	i := settledTrialFixture(t, revisionA)
	installTrialHelper(t, i, revisionB)
	var trialID string
	for _, key := range []string{fixtureHelperKey, strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)} {
		restored, id, err := beginFixtureHelper(t.Context(), i, revisionB, key)
		if restored || err != nil || id == "" || trialID != "" && trialID != id {
			t.Fatal("healthy independent project exhausted the trial", restored, id, err)
		}
		trialID = id
	}
	trial, found, err := i.readHelperTrial()
	if err != nil || !found || trial.Starts != 1 || len(trial.StartsByHelper) != 4 {
		t.Fatal("independent start counts were not retained", trial, err)
	}
	for start := 2; start <= helperStarts+1; start++ {
		restored, id, err := beginFixtureHelper(t.Context(), i, revisionB, fixtureHelperKey)
		if err != nil || restored != (start > helperStarts) || (id == trialID) != !restored {
			t.Fatal("repeated starts lost rollback budget", start, restored, id, err)
		}
	}
	if i.HelperRevision() != revisionA || i.HelperOnTrial() || !i.readState().exhausted(revisionB) {
		t.Fatal("repeated failing project did not restore the settled helper")
	}
}

func TestSameRevisionStaleHelperCannotCountOrConfirmFreshTrial(t *testing.T) {
	i := settledTrialFixture(t, revisionC)
	installTrialHelper(t, i, revisionA)
	// Keep the old running executable open across both replacements, as
	// the running process does, so even inode reuse cannot fool this test.
	old, err := os.Open(i.helper())
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	oldInfo, err := old.Stat()
	if err != nil {
		t.Fatal(err)
	}
	restored, oldID, err := i.StartHelper(t.Context(), revisionA, fixtureHelperKey, oldInfo)
	if restored || err != nil || oldID == "" {
		t.Fatal(restored, oldID, err)
	}
	installTrialHelper(t, i, revisionB)
	installTrialHelper(t, i, revisionA)
	if restored, id, err := i.StartHelper(t.Context(), revisionA, fixtureHelperKey, oldInfo); restored || err != nil || id != "" {
		t.Fatal("stale image counted against replacement", restored, id, err)
	}
	if err := i.ConfirmHelper(t.Context(), revisionA, oldID); err != nil || !i.HelperOnTrial() {
		t.Fatal("same-revision stale process confirmed a new trial", err)
	}
	restored, freshID, err := beginFixtureHelper(t.Context(), i, revisionA, fixtureHelperKey)
	if restored || err != nil || freshID == "" || freshID == oldID {
		t.Fatal("fresh image did not receive new trial identity", restored, freshID, err)
	}
	if err := i.ConfirmHelper(t.Context(), revisionA, ""); err != nil || !i.HelperOnTrial() {
		t.Fatal("unregistered process settled trial", err)
	}
	if err := i.ConfirmHelper(t.Context(), revisionA, freshID); err != nil || i.HelperOnTrial() {
		t.Fatal("fresh process could not settle its trial", err)
	}
	if binaryRevision(i.previousHelper()) != revisionC {
		t.Fatal("unproven replacement displaced the settled rollback")
	}
}

func TestDifferentHelperCannotErasePreparedRollback(t *testing.T) {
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
	failedRename := errors.New("fixture rename refused")
	if restored, err := startFixtureHelperWithRename(t.Context(), i, revisionB, func(string, string) error { return failedRename }); restored || !errors.Is(err, failedRename) {
		t.Fatal(restored, err)
	}
	if err := i.ConfirmHelper(t.Context(), revisionB, trialID); err != nil || !i.HelperOnTrial() {
		t.Fatal("prepared rollback was erased by late confirmation", err)
	}
	if restored, id, err := beginFixtureHelper(t.Context(), i, revisionB, strings.Repeat("b", 64)); !restored || err != nil || id != "" {
		t.Fatal("different project failed to complete pending rollback", restored, id, err)
	}
	if i.HelperRevision() != revisionA || i.HelperOnTrial() || i.readState().Rollbacks != 1 {
		t.Fatal("rollback not retained exactly once")
	}
}

func TestHelperCountsSurviveInterruptedReplacement(t *testing.T) {
	i := settledTrialFixture(t, revisionA)
	installTrialHelper(t, i, revisionB)
	for _, key := range []string{fixtureHelperKey, fixtureHelperKey, strings.Repeat("b", 64)} {
		if restored, id, err := beginFixtureHelper(t.Context(), i, revisionB, key); restored || id == "" || err != nil {
			t.Fatal(restored, id, err)
		}
	}
	installTrialHelper(t, i, revisionC)
	journal, found, err := i.readHelperTrial()
	if err != nil || !found || journal.BeforeStarts != 2 || journal.BeforeStartsByHelper[fixtureHelperKey] != 2 ||
		journal.BeforeStartsByHelper[strings.Repeat("b", 64)] != 1 || journal.Starts != 0 {
		t.Fatal("replacement journal lost prior per-helper counts", journal, err)
	}
	// Model the exact journal written just before the C rename: B is still
	// the installed image while the prepared journal records both trials.
	if err := copyProgram(filepath.Join(i.Root, revisionB, "bin", "fc-wake"), i.helper()); err != nil {
		t.Fatal(err)
	}
	if restored, id, err := beginFixtureHelper(t.Context(), i, revisionB, fixtureHelperKey); restored || id != journal.BeforeID || err != nil {
		t.Fatal(restored, id, err)
	}
	if restored, id, err := beginFixtureHelper(t.Context(), i, revisionB, fixtureHelperKey); !restored || id != "" || err != nil {
		t.Fatal("interrupted replacement reset prior retry budget", restored, id, err)
	}
}
