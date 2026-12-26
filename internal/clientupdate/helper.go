package clientupdate

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
)

// helperStarts is how often a newly installed wake helper may start without
// settling before the previous one is put back.
const helperStarts = 3

// helperTrial marks a new wake helper that has not proved itself yet.
type helperTrial struct {
	Revision string `json:"revision"`
	Starts   int    `json:"starts"`
}

func (i Installation) helperTrialPath() string { return i.helper() + ".trial" }
func (i Installation) previousHelper() string  { return i.helper() + ".previous" }

// installHelper puts the release's fc-wake where the running helper started
// from. The running one keeps its own open file, sees the change and moves over
// when it has no wake or launch in hand.
func (i Installation) installHelper(release, revision string) error {
	var open helperTrial
	unproven, _ := readJSON(i.helperTrialPath(), &open)
	if !unproven || open.Revision != i.HelperRevision() {
		// Only a helper that settled is worth going back to.
		if err := copyProgram(i.helper(), i.previousHelper()); err != nil {
			return err
		}
	}
	next := i.helper() + ".new"
	if err := copyProgram(filepath.Join(release, "bin", "fc-wake"), next); err != nil {
		return err
	}
	if err := writeJSON(i.helperTrialPath(), helperTrial{Revision: revision}); err != nil {
		return err
	}
	return os.Rename(next, i.helper())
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
	var trial helperTrial
	found, err := readJSON(i.helperTrialPath(), &trial)
	if err != nil {
		// Unreadable bookkeeping must not keep wakes from working.
		log.Printf("client update: %v; the trial is dropped", err)
		return false, os.Remove(i.helperTrialPath())
	}
	if !found || trial.Revision != revision {
		return false, nil
	}
	trial.Starts++
	if trial.Starts <= helperStarts {
		return false, writeJSON(i.helperTrialPath(), trial)
	}
	if err := os.Rename(i.previousHelper(), i.helper()); err != nil {
		return false, fmt.Errorf("the previous fc-wake could not be put back: %w", err)
	}
	state := i.readState()
	state.Failure = &Failure{Revision: revision, Attempts: maxAttempts, Reason: fmt.Sprintf("the new fc-wake stopped %d times without settling; the previous one is back", helperStarts)}
	return true, errors.Join(i.writeState(state), os.Remove(i.helperTrialPath()))
}

// ConfirmHelper ends the trial of a helper that runs and reaches the service.
func (i Installation) ConfirmHelper(revision string) error {
	var trial helperTrial
	if found, err := readJSON(i.helperTrialPath(), &trial); err != nil || !found || trial.Revision != revision {
		return err
	}
	return os.Remove(i.helperTrialPath())
}

// HelperOnTrial reports whether the installed helper still has to settle.
func (i Installation) HelperOnTrial() bool {
	_, err := os.Stat(i.helperTrialPath())
	return err == nil
}
