package clientupdate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
)

// helperStarts is how often a newly installed wake helper may start without
// settling before the previous one is put back.
const (
	helperStarts       = 3
	maxHelperTrialKeys = 1024
)

// helperTrial marks a new wake helper that has not proved itself yet.
type helperTrial struct {
	ID                   string         `json:"id,omitempty"`
	BeforeID             string         `json:"before_id,omitempty"`
	Revision             string         `json:"revision"`
	Starts               int            `json:"starts"`
	StartsByHelper       map[string]int `json:"starts_by_helper,omitempty"`
	BeforeRevision       string         `json:"before_revision,omitempty"`
	BeforeStarts         int            `json:"before_starts,omitempty"`
	BeforeStartsByHelper map[string]int `json:"before_starts_by_helper,omitempty"`
	BeforeRollback       bool           `json:"before_rollback,omitempty"`
	Rollback             bool           `json:"rollback,omitempty"`
}

// A trial identity distinguishes retries of one failed rename from a later
// installation, even when both trials involve the same source revision.
func validHelperTrialID(id string) bool {
	if id == "" { // legacy journal
		return true
	}
	if len(id) < 26 || len(id) > 128 {
		return false
	}
	for _, ch := range id {
		if !(ch >= 'A' && ch <= 'Z' || ch >= '2' && ch <= '7') {
			return false
		}
	}
	return true
}

// Helper keys are private hashes of the stable project/host consumer identity.
func validHelperKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	decoded, err := hex.DecodeString(key)
	return err == nil && hex.EncodeToString(decoded) == key
}

func validHelperCounts(starts int, counts map[string]int) bool {
	if len(counts) == 0 {
		return true // Legacy global count retained until an identified start.
	}
	if len(counts) > maxHelperTrialKeys {
		return false
	}
	maximum := 0
	for key, count := range counts {
		if !validHelperKey(key) || count < 1 || count > helperStarts {
			return false
		}
		maximum = max(maximum, count)
	}
	// Keep the legacy field as the highest individual count, not the sum.
	return starts == maximum
}

func (i Installation) helperTrialPath() string { return i.helper() + ".trial" }
func (i Installation) previousHelper() string  { return i.helper() + ".previous" }

// lockHelper serializes only the short helper-file transition. The client
// updater already holds the installation update lock, which a starting helper
// must not wait behind while that updater talks to the service.
func (i Installation) lockHelper() (func(), error) {
	return i.lockHelperContext(context.Background())
}

func (i Installation) lockHelperContext(ctx context.Context) (func(), error) {
	deadline := time.Now().Add(lockWait)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, held, err := i.lockFile(".helper.lock")
		if err != nil || held {
			return release, err
		}
		if time.Now().After(deadline) {
			return nil, errors.New("another wake helper transition is still running")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

var errInvalidHelperTrial = errors.New("invalid wake helper trial journal")
var errUnknownHelperRevision = errors.New("installed wake helper revision is unknown")

// readHelperTrial validates the complete prepared transition journal.
func (i Installation) readHelperTrial() (helperTrial, bool, error) {
	var trial helperTrial
	data, err := os.ReadFile(i.helperTrialPath())
	if errors.Is(err, os.ErrNotExist) {
		return helperTrial{}, false, nil
	}
	if err != nil {
		return helperTrial{}, false, err
	}
	if err := json.Unmarshal(data, &trial); err != nil {
		return helperTrial{}, false, fmt.Errorf("%w: %v", errInvalidHelperTrial, err)
	}
	if !clientbundlemodel.ValidRevision(trial.Revision) || trial.Starts < 0 || trial.Starts > helperStarts ||
		trial.BeforeRevision != "" && (!clientbundlemodel.ValidRevision(trial.BeforeRevision) || trial.BeforeStarts < 0 || trial.BeforeStarts > helperStarts) ||
		trial.BeforeRevision == "" && (trial.BeforeStarts != 0 || trial.BeforeID != "" || len(trial.BeforeStartsByHelper) != 0 || trial.BeforeRollback) ||
		trial.BeforeRollback && trial.BeforeStarts != helperStarts ||
		!validHelperCounts(trial.Starts, trial.StartsByHelper) || !validHelperCounts(trial.BeforeStarts, trial.BeforeStartsByHelper) ||
		len(trial.StartsByHelper) != 0 && trial.ID == "" || len(trial.BeforeStartsByHelper) != 0 && trial.BeforeID == "" ||
		!validHelperTrialID(trial.ID) || !validHelperTrialID(trial.BeforeID) || trial.ID != "" && trial.ID == trial.BeforeID ||
		trial.Rollback && (trial.Starts != helperStarts || trial.BeforeRevision != "") {
		return helperTrial{}, false, errInvalidHelperTrial
	}
	return trial, true, nil
}

// activeHelperTrial resolves a prepared transition by the binary actually
// installed. If the update stopped before the rename, the earlier trial is
// still in force (including its start count and settled rollback file).
func (i Installation) activeHelperTrial() (helperTrial, bool, error) {
	trial, found, err := i.readHelperTrial()
	if err != nil || !found {
		return helperTrial{}, false, err
	}
	installed := i.HelperRevision()
	if installed == "" || installed == "unknown" {
		return helperTrial{}, false, errUnknownHelperRevision
	}
	if trial.Revision != "" && trial.Revision == installed {
		return helperTrial{Revision: trial.Revision, Starts: trial.Starts, StartsByHelper: trial.StartsByHelper, ID: trial.ID, Rollback: trial.Rollback}, true, nil
	}
	if trial.BeforeRevision != "" && trial.BeforeRevision == installed {
		return helperTrial{Revision: trial.BeforeRevision, Starts: trial.BeforeStarts, StartsByHelper: trial.BeforeStartsByHelper, ID: trial.BeforeID, Rollback: trial.BeforeRollback}, true, nil
	}
	return helperTrial{}, false, nil
}

// installHelper puts the release's fc-wake where the running helper started
// from. The running one keeps its own open file, sees the change and moves over
// when it has no wake or launch in hand.
func (i Installation) installHelperForUpdate(ctx context.Context, release, revision string, automatic bool, working *State) (bool, error) {
	return i.installHelperTransition(ctx, release, revision, automatic, false, working)
}

// Only a release that has passed the full updater verification and trial may
// repair an uncertain helper journal, and only by retaining a usable settled
// rollback. A direct transition must still refuse uncertain trial evidence.
func (i Installation) installHelperTransition(ctx context.Context, release, revision string, automatic, verifiedRepair bool, working *State) (bool, error) {
	return i.installHelperTransitionWithRename(ctx, release, revision, automatic, verifiedRepair, working, os.Rename)
}

func (i Installation) installHelperTransitionWithRename(ctx context.Context, release, revision string, automatic, verifiedRepair bool, working *State, rename func(string, string) error) (bool, error) {
	unlock, err := i.lockHelperContext(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()
	// A rollback may have happened during the download or trial.
	state, err := i.readStateLocked()
	if err != nil {
		return false, err
	}
	// Re-read both the installed helper and trial under their transition lock.
	// A rejected helper still at the requested revision is not an unchanged
	// success: its durable rollback must finish before that revision can retry.
	installed := i.HelperRevision()
	open, unproven, err := i.activeHelperTrial()
	if err == nil && installed == revision && unproven && open.Rollback {
		return false, errPendingHelperRollback
	}
	if automatic && state.exhausted(revision) {
		return false, nil // No remedy: the final writer must preserve this rollback.
	}
	if err != nil {
		if !i.usablePreviousHelper() {
			return false, fmt.Errorf("%w. No usable previous fc-wake. See helper recovery in docs/client-updates.md", err)
		}
		// A verified manual update may repair a damaged trial, but never
		// overwrite the confirmed rollback or a known pending rollback.
		if automatic || !verifiedRepair || !i.repairableHelperDamage(err) {
			return false, fmt.Errorf("%w. Run fctl clients update on this machine to start a fresh trial", err)
		}
		unproven = true
		if clientbundlemodel.ValidRevision(installed) && installed != revision {
			open.Revision = installed
		}
	} else if installed == "" || installed == revision {
		working.mergeRollback(state)
		return false, nil
	}
	if !unproven {
		// Only a helper that settled is worth going back to.
		if err := copyProgram(i.helper(), i.previousHelper()); err != nil {
			return false, err
		}
	}
	next := i.helper() + ".new"
	if err := copyProgram(filepath.Join(release, "bin", "fc-wake"), next); err != nil {
		return false, err
	}
	// Publish both possible active trials before replacing the binary.
	// A crash on either side of the rename leaves recoverable bookkeeping.
	trial := helperTrial{Revision: revision, ID: rand.Text()}
	if unproven {
		trial.BeforeRevision, trial.BeforeStarts, trial.BeforeID = open.Revision, open.Starts, open.ID
		trial.BeforeStartsByHelper, trial.BeforeRollback = open.StartsByHelper, open.Rollback
	}
	if err := writeJSON(i.helperTrialPath(), trial); err != nil {
		return false, err
	}
	err = rename(next, i.helper())
	if err == nil {
		// All earlier rollbacks are superseded by this successful selection.
		// A rollback after unlocking must remain a distinct generation.
		working.mergeRollback(state)
	}
	return err == nil, err
}

// The name must still be the actual previous executable, not a symlink.
func (i Installation) usablePreviousHelper() bool {
	info, err := os.Lstat(i.previousHelper())
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 &&
		clientbundlemodel.ValidRevision(binaryRevision(i.previousHelper()))
}

func (i Installation) repairableHelperDamage(err error) bool {
	if !i.usablePreviousHelper() {
		return false
	}
	if errors.Is(err, errInvalidHelperTrial) {
		return true
	}
	if !errors.Is(err, errUnknownHelperRevision) {
		return false
	}
	// A readable journal with rollback evidence must be recovered, never
	// replaced as if it were merely a damaged trial.
	trial, found, readErr := i.readHelperTrial()
	return readErr == nil && found && !trial.Rollback && trial.Starts < helperStarts &&
		trial.BeforeStarts < helperStarts
}

func copyProgram(from, to string) error {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	temporary, err := os.CreateTemp(filepath.Dir(to), "."+filepath.Base(to)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = io.Copy(temporary, source)
	if err == nil {
		err = temporary.Chmod(0o755)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(temporary.Name(), to)
}

// StartHelper is called once by a starting wake helper with its own revision,
// running file identity and stable project/host key. Only a successfully
// recorded start returns a trial ID that this process may later confirm.
// restored means the caller must run the previous helper instead.
func (i Installation) StartHelper(ctx context.Context, revision, key string, running os.FileInfo) (restored bool, trialID string, err error) {
	return i.startHelper(ctx, revision, key, running, os.Rename)
}

func (i Installation) startHelper(ctx context.Context, revision, key string, running os.FileInfo, rename func(string, string) error) (bool, string, error) {
	unlock, err := i.lockHelperContext(ctx)
	if err != nil {
		return false, "", err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	recoverErr := i.recoverHelperRollback()
	trial, found, err := i.activeHelperTrial()
	if err != nil {
		// Let wakes continue, but retain uncertain bookkeeping: an update must
		// not mistake this possibly unproven helper for the settled rollback.
		log.Printf("client update: %v; the trial is retained", err)
		return false, "", err
	}
	if !found || trial.Revision != revision {
		return false, "", recoverErr
	}
	// A stale process can still have the same revision after A→B→A. Its
	// original running image, not the newly installed pathname, must match.
	installed, err := os.Stat(i.helper())
	if err != nil {
		return false, "", err
	}
	if running == nil || !os.SameFile(installed, running) {
		return false, "", recoverErr
	}
	if !validHelperKey(key) {
		return false, "", errors.Join(recoverErr, errors.New("wake helper trial requires a stable helper key"))
	}
	if recoverErr != nil {
		// Recovery can fail to read or persist the separate bookkeeping
		// state. Do not award a new start or allow confirmation in that
		// case. An identified process which has exhausted its own budget
		// (or a trial already marked rejected) must still be able to put
		// back the intact settled helper despite that bookkeeping failure.
		count := trial.StartsByHelper[key]
		if len(trial.StartsByHelper) == 0 {
			count = trial.Starts
		}
		if !trial.Rollback && count != helperStarts {
			return false, "", recoverErr
		}
		if _, err := os.Lstat(i.previousHelper()); err != nil {
			return false, "", errors.Join(recoverErr, err)
		}
	}
	// Once rollback has been durably prepared, a different project's start
	// must not replace that evidence with a fresh count or settle the trial.
	if trial.Rollback {
		restored, err := i.rollbackHelper(trial, rename, nil)
		return restored, "", err
	}
	if trial.ID == "" {
		trial.ID = rand.Text()
	}
	if len(trial.StartsByHelper) == 0 {
		// Existing journals did not identify which helper started. Preserve
		// their already consumed budget once, on the first identified start.
		trial.StartsByHelper = map[string]int{key: trial.Starts}
	}
	count := trial.StartsByHelper[key]
	if count < helperStarts {
		if count == 0 && len(trial.StartsByHelper) >= maxHelperTrialKeys {
			return false, "", errors.New("wake helper trial identity limit reached")
		}
		trial.StartsByHelper[key] = count + 1
		trial.Starts = max(trial.Starts, count+1)
		if err := writeJSON(i.helperTrialPath(), trial); err != nil {
			return false, "", err
		}
		return false, trial.ID, nil
	}
	// Persist the exact failed trial before restoring the old binary. A
	// separate state write may fail or a process may die after the rename.
	trial.Starts, trial.Rollback = helperStarts, true
	trialErr := writeJSON(i.helperTrialPath(), trial)
	restored, err := i.rollbackHelper(trial, rename, trialErr)
	return restored, "", err
}

func (i Installation) recordRollback(trial helperTrial) error {
	state, err := i.loadState()
	if err != nil {
		return err
	}
	reason := fmt.Sprintf("the new fc-wake stopped %d times without settling", helperStarts)
	if trial.ID != "" && state.LastRollbackTrial == trial.ID {
		return nil
	}
	if trial.ID == "" && state.Failure != nil && state.Failure.Revision == trial.Revision &&
		state.Failure.Attempts == maxAttempts && state.Failure.Reason == reason {
		return nil // Legacy exhausted journal without a durable ID.
	}
	state.Rollbacks++
	state.LastRollbackTrial = trial.ID
	failure := state.failureFor(trial.Revision)
	failure.Attempts, failure.Reason = maxAttempts, reason
	state.Failure = failure
	return writeJSON(i.statePath(), state)
}

func (i Installation) rollbackHelper(trial helperTrial, rename func(string, string) error, trialErr error) (bool, error) {
	// Record the failure before the old helper takes over where possible.
	// If the journal write failed, use the retained legacy identity so a
	// failed rename and retry cannot create a new generation every time.
	if trialErr != nil {
		if persisted, found, err := i.activeHelperTrial(); err == nil && found {
			trial.ID = persisted.ID
		}
	}
	recordErr := i.recordRollback(trial)
	// A bookkeeping error must not strand the broken helper.
	if err := rename(i.previousHelper(), i.helper()); err != nil {
		return false, errors.Join(trialErr, recordErr, fmt.Errorf("the previous fc-wake could not be put back: %w", err))
	}
	if recordErr != nil {
		return true, errors.Join(trialErr, recordErr) // Retain evidence for reconciliation.
	}
	return true, errors.Join(trialErr, os.Remove(i.helperTrialPath()))
}

var errPendingHelperRollback = errors.New("the wake helper rollback is still pending; retry after the previous helper is restored")

// recoverHelperRollback runs under .helper.lock before state may be consumed
// or changed. The previous pathname being absent distinguishes a completed
// rollback rename from a prepared transition. An exhausted legacy journal
// also carries enough evidence if persisting the explicit marker failed.
func (i Installation) recoverHelperRollback() error {
	trial, found, err := i.readHelperTrial()
	if err != nil || !found {
		return err
	}
	// The state and journal live in different directories. A rollback can
	// be recorded durably while the journal marker and rename both fail.
	// Reconcile only the exact exhausted trial identity; three starts alone
	// are not a rejection and may still be confirmed by a healthy helper.
	if !trial.Rollback && trial.Starts == helperStarts && trial.ID != "" ||
		!trial.BeforeRollback && trial.BeforeStarts == helperStarts && trial.BeforeID != "" {
		state, err := i.loadState()
		if err != nil {
			return err
		}
		switch {
		case !trial.Rollback && trial.Starts == helperStarts && trial.ID != "" && state.LastRollbackTrial == trial.ID:
			// A rejection of the new trial proves it started, so its
			// earlier transition snapshot is no longer authoritative.
			trial = helperTrial{Revision: trial.Revision, ID: trial.ID, Starts: trial.Starts, StartsByHelper: trial.StartsByHelper, Rollback: true}
			if err := writeJSON(i.helperTrialPath(), trial); err != nil {
				return err
			}
		case !trial.BeforeRollback && trial.BeforeStarts == helperStarts && trial.BeforeID != "" && state.LastRollbackTrial == trial.BeforeID:
			trial.BeforeRollback = true
			if err := writeJSON(i.helperTrialPath(), trial); err != nil {
				return err
			}
		}
	}
	if !trial.Rollback && trial.Starts != helperStarts {
		if trial.BeforeStarts != helperStarts {
			return nil
		}
		if i.HelperRevision() == trial.Revision {
			// A replacement may have the same revision as the settled
			// rollback binary. Only the absent previous pathname proves
			// the earlier rollback rename happened instead of selection.
			if _, err := os.Lstat(i.previousHelper()); !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		trial = helperTrial{Revision: trial.BeforeRevision, ID: trial.BeforeID, Starts: trial.BeforeStarts, StartsByHelper: trial.BeforeStartsByHelper, Rollback: trial.BeforeRollback}
	}
	installed := i.HelperRevision()
	if installed == "" || installed == "unknown" {
		return errUnknownHelperRevision
	}
	// At this point the selected trial is explicitly rejected or exhausted.
	// An intact previous pathname still permits confirmation of an unmarked
	// healthy trial. If it is gone, the rollback rename happened even when
	// the restored binary has the same revision and writing the marker failed.
	if _, err := os.Lstat(i.previousHelper()); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := i.recordRollback(trial); err != nil {
		return err
	}
	return os.Remove(i.helperTrialPath())
}

// ConfirmHelper ends the trial of a helper that runs and reaches the service.
func (i Installation) ConfirmHelper(ctx context.Context, revision, trialID string) error {
	unlock, err := i.lockHelperContext(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := i.recoverHelperRollback(); err != nil {
		return err
	}
	trial, found, err := i.activeHelperTrial()
	if err != nil || !found || trial.Revision != revision || trialID == "" || trial.ID != trialID || trial.Rollback {
		return err
	}
	return os.Remove(i.helperTrialPath())
}

// helperStatus reads the installed identity and its trial under the same
// transition lock as install, startup rollback and confirmation. Do not call
// this while holding that lock; mutators use activeHelperTrial directly.
func (i Installation) helperStatus(ctx context.Context) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if !supported {
		// This platform cannot perform managed updates.
		_, found, err := i.activeHelperTrial()
		return i.HelperRevision(), err == nil && found, nil
	}
	unlock, err := i.lockHelperContext(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil // No installation directory yet.
	}
	if err != nil {
		return "", false, err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	return i.helperStatusLocked()
}

// helperStatusLocked resolves the installed helper while the caller owns
// .helper.lock. Status also owns .update.lock for its complete snapshot.
func (i Installation) helperStatusLocked() (string, bool, error) {
	revision := i.HelperRevision()
	// A completed rollback consumes the previous pathname. Reconcile its
	// retained journal before matching revisions: the restored helper can
	// have the same revision as the rejected trial. Leave an intact fallback
	// and pending trial alone, even when its update state is unavailable.
	if _, err := os.Lstat(i.previousHelper()); errors.Is(err, os.ErrNotExist) {
		if err := i.recoverHelperRollback(); err != nil {
			return revision, false, err
		}
	} else if err != nil {
		return revision, false, err
	}
	_, found, err := i.activeHelperTrial()
	return revision, found, err
}

// HelperOnTrial reports whether the installed helper still has to settle.
func (i Installation) HelperOnTrial() bool {
	_, found, err := i.helperStatus(context.Background())
	return err == nil && found
}
