package clientupdate

import (
	"crypto/rand"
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
const helperStarts = 3

// helperTrial marks a new wake helper that has not proved itself yet.
type helperTrial struct {
	ID             string `json:"id,omitempty"`
	BeforeID       string `json:"before_id,omitempty"`
	Revision       string `json:"revision"`
	Starts         int    `json:"starts"`
	BeforeRevision string `json:"before_revision,omitempty"`
	BeforeStarts   int    `json:"before_starts,omitempty"`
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

func (i Installation) helperTrialPath() string { return i.helper() + ".trial" }
func (i Installation) previousHelper() string  { return i.helper() + ".previous" }

// lockHelper serializes only the short helper-file transition. The client
// updater already holds the installation update lock, which a starting helper
// must not wait behind while that updater talks to the service.
func (i Installation) lockHelper() (func(), error) {
	deadline := time.Now().Add(lockWait)
	for {
		release, held, err := i.lockFile(".helper.lock")
		if err != nil || held {
			return release, err
		}
		if time.Now().After(deadline) {
			return nil, errors.New("another wake helper transition is still running")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// activeHelperTrial resolves a prepared transition by the binary actually
// installed. If the update stopped before the rename, the earlier trial is
// still in force (including its start count and settled rollback file).
func (i Installation) activeHelperTrial() (helperTrial, bool, error) {
	var trial helperTrial
	data, err := os.ReadFile(i.helperTrialPath())
	if errors.Is(err, os.ErrNotExist) {
		return helperTrial{}, false, nil
	}
	if err != nil {
		return helperTrial{}, false, err
	}
	if err := json.Unmarshal(data, &trial); err != nil {
		return helperTrial{}, false, fmt.Errorf("invalid wake helper trial journal: %w", err)
	}
	if !clientbundlemodel.ValidRevision(trial.Revision) || trial.Starts < 0 || trial.Starts > helperStarts ||
		trial.BeforeRevision != "" && (!clientbundlemodel.ValidRevision(trial.BeforeRevision) || trial.BeforeStarts < 0 || trial.BeforeStarts > helperStarts) ||
		trial.BeforeRevision == "" && (trial.BeforeStarts != 0 || trial.BeforeID != "") ||
		!validHelperTrialID(trial.ID) || !validHelperTrialID(trial.BeforeID) || trial.ID != "" && trial.ID == trial.BeforeID {
		return helperTrial{}, false, errors.New("invalid wake helper trial journal")
	}
	installed := i.HelperRevision()
	if installed == "" || installed == "unknown" {
		return helperTrial{}, false, errors.New("installed wake helper revision is unknown")
	}
	if trial.Revision != "" && trial.Revision == installed {
		return helperTrial{Revision: trial.Revision, Starts: trial.Starts, ID: trial.ID}, true, nil
	}
	if trial.BeforeRevision != "" && trial.BeforeRevision == installed {
		return helperTrial{Revision: trial.BeforeRevision, Starts: trial.BeforeStarts, ID: trial.BeforeID}, true, nil
	}
	return helperTrial{}, false, nil
}

// installHelper puts the release's fc-wake where the running helper started
// from. The running one keeps its own open file, sees the change and moves over
// when it has no wake or launch in hand.
func (i Installation) installHelper(release, revision string, automatic bool) (bool, error) {
	unlock, err := i.lockHelper()
	if err != nil {
		return false, err
	}
	defer unlock()
	// A rollback may have happened during the download or trial.
	if automatic && i.readState().exhausted(revision) {
		return false, nil
	}
	open, unproven, err := i.activeHelperTrial()
	if err != nil {
		return false, err // Unknown trial status cannot authorize replacing the settled rollback.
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
	}
	if err := writeJSON(i.helperTrialPath(), trial); err != nil {
		return false, err
	}
	err = os.Rename(next, i.helper())
	return err == nil, err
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

// StartHelper is called once by a starting wake helper with its own revision.
// It returns true after putting the previous helper back because this one kept
// stopping; the caller then runs the installed file instead.
func (i Installation) StartHelper(revision string) (restored bool, err error) {
	return i.startHelper(revision, os.Rename)
}

func (i Installation) startHelper(revision string, rename func(string, string) error) (bool, error) {
	unlock, err := i.lockHelper()
	if err != nil {
		return false, err
	}
	defer unlock()
	trial, found, err := i.activeHelperTrial()
	if err != nil {
		// Let wakes continue, but retain uncertain bookkeeping: an update must
		// not mistake this possibly unproven helper for the settled rollback.
		log.Printf("client update: %v; the trial is retained", err)
		return false, err
	}
	if !found || trial.Revision != revision {
		return false, nil
	}
	trial.Starts++
	if trial.Starts <= helperStarts {
		if trial.ID == "" {
			trial.ID = rand.Text()
		}
		return false, writeJSON(i.helperTrialPath(), trial)
	}
	// Upgrade an already exhausted legacy journal before recording any
	// failure generation. The ID must survive failed rename or interruption.
	if trial.ID == "" {
		trial.ID = rand.Text()
		trial.Starts = helperStarts
		if err := writeJSON(i.helperTrialPath(), trial); err != nil {
			// Do not strand the broken helper if the journal is unwritable.
			return i.rollbackHelper(trial, rename, err)
		}
	}
	return i.rollbackHelper(trial, rename, nil)
}

func (i Installation) rollbackHelper(trial helperTrial, rename func(string, string) error, trialErr error) (bool, error) {
	// Record the failed starts before the old helper takes over. It cannot
	// infer the failure from a trial for another revision. We already hold
	// .helper.lock and never wait for an updater's service requests.
	state := i.readState()
	recordErr := trialErr
	reason := fmt.Sprintf("the new fc-wake stopped %d times without settling", helperStarts)
	alreadyRecorded := state.LastRollbackTrial == trial.ID
	if trialErr != nil {
		// Legacy ID could not be saved. Preserve a known matching failure
		// rather than creating a fresh generation on every failed rename.
		alreadyRecorded = state.Failure != nil && state.Failure.Revision == trial.Revision &&
			state.Failure.Attempts == maxAttempts && state.Failure.Reason == reason
	}
	if !alreadyRecorded {
		state.Rollbacks++
		state.LastRollbackTrial = trial.ID
		failure := state.failureFor(trial.Revision)
		failure.Attempts, failure.Reason = maxAttempts, reason
		state.Failure = failure
		recordErr = errors.Join(recordErr, writeJSON(i.statePath(), state))
	}
	// A bookkeeping error must not strand the broken helper.
	if err := rename(i.previousHelper(), i.helper()); err != nil {
		return false, errors.Join(recordErr, fmt.Errorf("the previous fc-wake could not be put back: %w", err))
	}
	return true, errors.Join(recordErr, os.Remove(i.helperTrialPath()))
}

// ConfirmHelper ends the trial of a helper that runs and reaches the service.
func (i Installation) ConfirmHelper(revision string) error {
	unlock, err := i.lockHelper()
	if err != nil {
		return err
	}
	defer unlock()
	trial, found, err := i.activeHelperTrial()
	if err != nil || !found || trial.Revision != revision {
		return err
	}
	return os.Remove(i.helperTrialPath())
}

// helperStatus reads the installed identity and its trial under the same
// transition lock as install, startup rollback and confirmation. Do not call
// this while holding that lock; mutators use activeHelperTrial directly.
func (i Installation) helperStatus() (string, bool, error) {
	if !supported {
		// This platform cannot perform managed updates.
		_, found, err := i.activeHelperTrial()
		return i.HelperRevision(), err == nil && found, nil
	}
	unlock, err := i.lockHelper()
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil // No installation directory yet.
	}
	if err != nil {
		return "", false, err
	}
	defer unlock()
	revision := i.HelperRevision()
	_, found, err := i.activeHelperTrial()
	return revision, found, err
}

// HelperOnTrial reports whether the installed helper still has to settle.
func (i Installation) HelperOnTrial() bool {
	_, found, err := i.helperStatus()
	return err == nil && found
}
