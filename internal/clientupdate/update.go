package clientupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

const (
	// checkEvery is how often one machine asks, however many programs run.
	checkEvery = 15 * time.Minute
	// maxAttempts is how often automatic updates try one revision before they
	// report it and wait for the next.
	maxAttempts = 3
	lockWait    = 2 * time.Minute
)

var (
	ErrUnsupported  = errors.New("client updates need Linux or macOS")
	ErrNotInstalled = errors.New("this machine has no managed client installation")
)

// Binding is the profile whose service this installation follows. Its file
// also marks automatic updates as switched on.
type Binding struct {
	ProfilesFile string `json:"profiles_file"`
	Profile      string `json:"profile"`
}

func (b Binding) arguments() []string {
	return []string{"--profiles-file", b.ProfilesFile, "--profile", b.Profile}
}

// Failure is the revision this machine could not move to.
type Failure struct {
	Revision     string        `json:"revision"`
	Attempts     int           `json:"attempts"`
	Reason       string        `json:"reason"`
	Reported     bool          `json:"reported"`
	ReportTarget *reportTarget `json:"report_target,omitempty"`
}

// reportTarget retains only the local profile reference and exact service
// report identity. It never retains a credential or bearer.
type reportTarget struct {
	Binding       Binding `json:"binding"`
	InstanceID    string  `json:"instance_id"`
	WorkerID      string  `json:"worker_id"`
	Identity      string  `json:"identity"`
	Reference     string  `json:"reference,omitempty"`
	ResolutionKey string  `json:"resolution_key,omitempty"`
	OpenKey       string  `json:"open_key,omitempty"`
	OpenDetail    string  `json:"open_detail,omitempty"`
}

// State is kept between checks by whichever program made the last one.
type State struct {
	CheckedAt         time.Time `json:"checked_at"`
	UpdatedAt         time.Time `json:"updated_at,omitzero"`
	Failure           *Failure  `json:"failure,omitempty"`
	Rollbacks         uint64    `json:"helper_rollbacks,omitempty"`
	LastRollbackTrial string    `json:"last_rollback_trial,omitempty"`
}

func (i Installation) bindingPath() string { return filepath.Join(i.Root, "auto-update.json") }
func (i Installation) statePath() string   { return filepath.Join(i.Root, "update-state.json") }

// loadState treats only a missing file as empty. An inaccessible or malformed
// file may hold an unresolved report and must never authorize overwriting it.
func (i Installation) loadState() (State, error) {
	var state State
	data, err := os.ReadFile(i.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return State{}, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return State{}, fmt.Errorf("invalid update state: %w", err)
	}
	return state, nil
}

func (i Installation) readStateLocked() (State, error) {
	if err := i.recoverHelperRollback(); err != nil {
		// A damaged journal with an intact previous binary still permits
		// recording update failures. The journal itself remains untouched
		// until a verified manual repair; unknown rollback failures do not.
		if !i.repairableHelperDamage(err) {
			return State{}, fmt.Errorf("%w. See helper recovery in docs/client-updates.md", err)
		}
	}
	return i.loadState()
}

func (i Installation) readStateForUpdateContext(ctx context.Context) (State, error) {
	unlock, err := i.lockHelperContext(ctx)
	if err != nil {
		return State{}, err
	}
	defer unlock()
	return i.readStateLocked()
}

// Only the updater writes the check and update times. While it holds
// .update.lock across service calls, a starting helper may still roll back.
// Merge that newer failure under the short helper lock, even if it is a
// repeat of the same revision and reason.
func (i Installation) writeStateContext(ctx context.Context, state State) error {
	unlock, err := i.lockHelperContext(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	current, err := i.readStateLocked()
	if err != nil {
		return err
	}
	state.mergeRollback(current)
	return writeJSON(i.statePath(), state)
}

func (s *State) mergeRollback(current State) {
	if current.Rollbacks != s.Rollbacks {
		s.Rollbacks, s.LastRollbackTrial, s.Failure = current.Rollbacks, current.LastRollbackTrial, current.Failure
	}
}

func (s State) exhausted(revision string) bool {
	return s.Failure != nil && s.Failure.Revision == revision && s.Failure.Attempts >= maxAttempts
}

// AutoUpdate returns the followed profile, or nil when updates are off.
func (i Installation) AutoUpdate() (*Binding, error) {
	var binding Binding
	found, err := readJSON(i.bindingPath(), &binding)
	if err != nil || !found {
		return nil, err
	}
	return &binding, nil
}

// SetAutoUpdate switches automatic updates on for binding, or off with nil.
func (i Installation) SetAutoUpdate(binding *Binding) error {
	if !supported {
		return ErrUnsupported
	}
	if i.Current() == "" {
		return ErrNotInstalled
	}
	if binding == nil {
		if err := os.Remove(i.bindingPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeJSON(i.bindingPath(), binding)
}

// Status describes the installation, reconciling completed rollback bookkeeping.
type Status struct {
	Root                   string   `json:"root"`
	SourceRevision         string   `json:"source_revision"`
	HelperRevision         string   `json:"wake_helper_revision,omitempty"`
	HelperOnTrial          bool     `json:"wake_helper_on_trial,omitempty"`
	HelperTrialUnavailable string   `json:"wake_helper_trial_unavailable,omitempty"`
	AutoUpdate             bool     `json:"auto_update"`
	FollowedProfile        string   `json:"followed_profile,omitempty"`
	CheckedAt              string   `json:"checked_at,omitempty"`
	UpdatedAt              string   `json:"updated_at,omitempty"`
	Failure                *Failure `json:"failure,omitempty"`
}

func (i Installation) Status() (Status, error) {
	return i.StatusContext(context.Background())
}

// StatusContext observes the same coherent installation state, but lets callers
// cancel while waiting for a helper transition.
func (i Installation) StatusContext(ctx context.Context) (Status, error) {
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	if supported {
		// Match the updater's lock order. In particular, never hold the
		// helper lock while waiting for a service-contacting updater.
		unlockUpdate, err := i.lockUpdateContext(ctx)
		if errors.Is(err, os.ErrNotExist) {
			return Status{Root: i.Root}, nil // No installation directory yet.
		}
		if err != nil {
			return Status{}, err
		}
		defer unlockUpdate()
		unlockHelper, err := i.lockHelperContext(ctx)
		if err != nil {
			return Status{}, err
		}
		defer unlockHelper()
	}
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	binding, err := i.AutoUpdate()
	if err != nil {
		return Status{}, err
	}
	var helperRevision string
	var helperTrial bool
	if supported {
		helperRevision, helperTrial, err = i.helperStatusLocked()
	} else {
		helperRevision, helperTrial, err = i.helperStatus(ctx)
	}
	if err != nil {
		return Status{}, err
	}
	state, err := i.loadState()
	if err != nil {
		return Status{}, err
	}
	status := Status{Root: i.Root, SourceRevision: i.Current(), HelperRevision: helperRevision, HelperOnTrial: helperTrial, AutoUpdate: binding != nil, Failure: state.Failure}
	if supported && helperRevision != "" {
		if _, identityErr := RunningHelperIdentity(); identityErr != nil {
			status.HelperTrialUnavailable = identityErr.Error()
		}
	}
	if binding != nil {
		status.FollowedProfile = binding.Profile
	}
	if !state.CheckedAt.IsZero() {
		status.CheckedAt = state.CheckedAt.UTC().Format(time.RFC3339)
	}
	if !state.UpdatedAt.IsZero() {
		status.UpdatedAt = state.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return status, nil
}

// Result is what one update did.
type Result struct {
	// State is updated, unchanged or none_offered.
	State            string `json:"state"`
	SourceRevision   string `json:"source_revision"`
	PreviousRevision string `json:"previous_revision,omitempty"`
	// WakeHelper is restarting when a running fc-wake still has to move over.
	WakeHelper string `json:"wake_helper,omitempty"`
}

// LocalBundle installs an archive already on this machine.
type LocalBundle struct {
	Archive, SHA256, SourceRevision string
	DeferPrune                      bool
}

// Install selects a local bundle. create makes a new installation.
func (i Installation) Install(ctx context.Context, bundle LocalBundle, create bool) (Result, error) {
	if bundle.DeferPrune && create {
		return Result{}, errors.New("deferred pruning needs an existing client installation")
	}
	if !clientbundlemodel.ValidRevision(bundle.SourceRevision) || !clientbundlemodel.ValidDigest(bundle.SHA256) {
		return Result{}, errors.New("a local bundle needs its full source revision and SHA-256")
	}
	return i.exclusive(ctx, create, func() (Result, error) {
		binding, err := i.AutoUpdate()
		if err != nil {
			return Result{}, err
		}
		state, err := i.readStateForUpdateContext(ctx)
		if err != nil {
			return Result{}, err
		}
		result, err := i.move(ctx, bundle.SourceRevision, binding, bundle.DeferPrune, false, &state, func(ctx context.Context, path string) error {
			return stageLocalArchive(ctx, bundle.Archive, path, bundle.SHA256)
		})
		if err == nil {
			state.UpdatedAt = time.Now()
			// A manual install remedies failure of this revision, not a
			// different revision the service may still offer.
			if state.Failure != nil && state.Failure.Revision == bundle.SourceRevision {
				state.clearFailure()
			}
			err = i.writeStateContext(ctx, state)
		}
		return result, err
	})
}

// Prune removes normally eligible old releases after a local bundle's skills
// have been installed. Check the exact selected release while holding the same
// lock as updates; an interrupted or failed skill install must not call this.
func (i Installation) Prune(ctx context.Context, revision string) (Result, error) {
	if !clientbundlemodel.ValidRevision(revision) {
		return Result{}, errors.New("pruning needs the full selected source revision")
	}
	return i.exclusive(ctx, false, func() (Result, error) {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		target, err := os.Readlink(i.current())
		if err != nil || target != revision {
			return Result{}, errors.New("the selected client release changed before pruning")
		}
		if err := verifyRelease(filepath.Join(i.Root, revision), revision); err != nil {
			return Result{}, err
		}
		_, err = i.prune(ctx)
		return Result{State: "unchanged", SourceRevision: revision}, err
	})
}

// Update moves to the release the bound service offers, whatever happened
// before. create makes a new installation.
func (i Installation) Update(ctx context.Context, binding Binding, create bool) (Result, error) {
	return i.exclusive(ctx, create, func() (Result, error) {
		return i.follow(ctx, binding, false)
	})
}

func (i Installation) exclusive(ctx context.Context, create bool, act func() (Result, error)) (Result, error) {
	if !supported {
		return Result{}, ErrUnsupported
	}
	if create {
		if err := os.MkdirAll(i.Root, 0o700); err != nil {
			return Result{}, err
		}
	} else if i.Current() == "" {
		return Result{}, ErrNotInstalled
	}
	release, err := i.lockUpdateContext(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()
	i.removeStaged()
	return act()
}

// lockUpdateContext waits without holding .helper.lock. It does not create an
// installation directory, and callers may nest the short helper transition
// lock only after this update lock has been acquired.
func (i Installation) lockUpdateContext(ctx context.Context) (func(), error) {
	deadline := time.Now().Add(lockWait)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, held, err := i.lock()
		if err != nil {
			return nil, err
		}
		if held {
			return release, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("another client update is still running")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// follow asks the service which release it offers and moves to it. The caller
// holds the lock.
func (i Installation) follow(ctx context.Context, binding Binding, automatic bool) (Result, error) {
	// Even if the newly followed profile cannot be loaded or connected,
	// settle an existing report through its own retained destination.
	// Keep the current service alive for creating new reports only.
	var service *client.Client
	defer func() {
		i.report(ctx, service, binding)
		if service != nil {
			service.Close()
		}
	}()
	bound, profileErr := profile.LoadBinding(binding.ProfilesFile, binding.Profile)
	if profileErr != nil {
		return Result{}, profileErr
	}
	// Recorded first, so an unreachable service is asked no more often.
	state, err := i.readStateForUpdateContext(ctx)
	if err != nil {
		return Result{}, err
	}
	state.CheckedAt = time.Now()
	if err := i.writeStateContext(ctx, state); err != nil {
		return Result{}, err
	}
	service, err = client.New(ctx, bound)
	if err != nil {
		return Result{}, err
	}
	manifest, err := service.ClientBundles(ctx)
	if err != nil {
		return Result{}, err
	}
	if manifest.SourceRevision == "" {
		return Result{State: "none_offered", SourceRevision: i.Current()}, nil
	}
	offered, ok := manifest.For(Platform())
	if !ok {
		return Result{State: "none_offered", SourceRevision: i.Current()}, nil
	}
	latest, err := i.readStateForUpdateContext(ctx)
	if err != nil {
		return Result{}, err
	}
	if automatic && latest.exhausted(manifest.SourceRevision) {
		return Result{State: "unchanged", SourceRevision: i.Current()}, nil
	}
	result, err := i.move(ctx, manifest.SourceRevision, &binding, false, automatic, &state, func(ctx context.Context, path string) error {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		err = service.DownloadClientBundle(ctx, offered, file)
		return errors.Join(err, file.Close())
	})
	if err != nil {
		// The trial talks to the service too, so check that it still answers.
		if _, unreachable := service.ClientBundles(ctx); outage(ctx, err) || unreachable != nil {
			return result, err
		}
		if state.Failure == nil || state.Failure.Revision != manifest.SourceRevision {
			state.Failure = state.failureFor(manifest.SourceRevision)
		}
		state.Failure.Attempts++
		state.Failure.Reason = err.Error()
		return result, errors.Join(err, i.writeStateContext(ctx, state))
	}
	if result.State == "updated" {
		state.UpdatedAt = time.Now()
	}
	state.clearFailure()
	return result, i.writeStateContext(ctx, state)
}

func (state *State) failureFor(revision string) *Failure {
	failure := &Failure{Revision: revision}
	if state.Failure != nil {
		failure.Reported, failure.ReportTarget = state.Failure.Reported, state.Failure.ReportTarget
	}
	return failure
}

func (state *State) clearFailure() {
	if state.Failure != nil && (state.Failure.Reported || state.Failure.ReportTarget != nil) {
		// Keep it until the open report is closed.
		state.Failure.Revision, state.Failure.Attempts, state.Failure.Reason = "", 0, ""
	} else {
		state.Failure = nil
	}
}

// outage tells an unreachable service or a stopping program from a bad release.
func outage(ctx context.Context, err error) bool {
	var failure *client.Error
	return ctx.Err() != nil || errors.As(err, &failure) && failure.Code != "client_bundle_mismatch"
}

// move makes revision the selected release. fetch writes its archive.
func (i Installation) move(ctx context.Context, revision string, binding *Binding, deferPrune, automatic bool, working *State, fetch func(context.Context, string) error) (Result, error) {
	previous := i.Current()
	release := filepath.Join(i.Root, revision)
	valid := verifyRelease(release, revision) == nil
	if previous == revision && valid {
		// The unchanged path needs the same observation boundary as actual
		// installation, otherwise an earlier rollback can resurrect its failure.
		unlock, err := i.lockHelperContext(ctx)
		if err != nil {
			return Result{}, err
		}
		current, err := i.readStateLocked()
		helper := i.HelperRevision()
		unchanged := helper == "" || helper == revision
		if err == nil && unchanged {
			trial, found, trialErr := i.activeHelperTrial()
			if trialErr != nil {
				// The verified manual repair path must still perform its
				// full trial on a damaged journal, not shortcut as unchanged.
				unchanged = false
			} else if found && trial.Rollback {
				err = errPendingHelperRollback
			}
		}
		if err == nil && unchanged && !(automatic && current.exhausted(revision)) {
			working.mergeRollback(current)
		}
		unlock()
		if err != nil {
			return Result{}, err
		}
		if unchanged {
			return Result{State: "unchanged", SourceRevision: revision}, nil
		}
	}
	source := release
	if !valid {
		staged, err := os.MkdirTemp(i.Root, stagedPrefix)
		if err != nil {
			return Result{}, err
		}
		defer os.RemoveAll(staged)
		archive := filepath.Join(staged, "bundle.tar.gz")
		if err := fetch(ctx, archive); err != nil {
			return Result{}, err
		}
		source = filepath.Join(staged, "release")
		if err := os.Mkdir(source, 0o700); err != nil {
			return Result{}, err
		}
		file, err := os.Open(archive)
		if err != nil {
			return Result{}, err
		}
		err = extract(ctx, file, source)
		_ = file.Close()
		if err != nil {
			return Result{}, err
		}
		if err := verifyRelease(source, revision); err != nil {
			return Result{}, err
		}
	}
	if err := i.tryRelease(ctx, source, revision, binding); err != nil {
		return Result{}, err
	}
	if source != release {
		if err := syncRelease(ctx, source); err != nil {
			return Result{}, err
		}
		if err := publishRelease(source, release); err != nil {
			return Result{}, err
		}
	}
	now := time.Now()
	_ = os.Chtimes(release, now, now) // pruning keeps the most recently selected
	if previous != revision {
		if err := i.selectRelease(revision); err != nil {
			return Result{}, err
		}
	}
	result := Result{State: "updated", SourceRevision: revision, PreviousRevision: previous}
	installed, err := i.installHelperTransition(ctx, release, revision, automatic, !automatic, working)
	if err != nil {
		return result, fmt.Errorf("fc and fcmcp moved, fc-wake did not: %w", err)
	}
	if installed {
		result.WakeHelper = "restarting"
	}
	if err := i.linkFctl(); err != nil {
		log.Printf("client update: fctl not linked: %v", err)
	}
	// Automatic checks have no authoritative census of launcher directories:
	// deployment configuration can name additional directories independently of
	// this update binding. Retain all releases rather than remove a custom
	// pinned launcher target. Explicit/manual pruning keeps its separate policy.
	if !deferPrune && !automatic {
		if _, err := i.prune(ctx); err != nil {
			log.Printf("client update: old releases not removed: %v", err)
		}
	}
	return result, nil
}

// Health reports accept no more than 2000 bytes. Bound the complete
// message, not the local failure reason, without cutting a UTF-8 rune.
func boundedHealthReportDetail(detail string) string {
	const limit = 2000
	const suffix = "…"
	detail = strings.ToValidUTF8(detail, "�")
	if len(detail) <= limit {
		return detail
	}
	end := limit - len(suffix)
	for !utf8.RuneStart(detail[end]) {
		end--
	}
	return detail[:end] + suffix
}

// report opens or closes this machine's one health issue about updates.
// A pending report always follows its original authenticated destination,
// not whichever service happens to offer the next client release.
func (i Installation) report(ctx context.Context, service *client.Client, binding Binding) {
	state, err := i.readStateForUpdateContext(ctx)
	if err != nil {
		log.Printf("client update: %v", err)
		return
	}
	failure := state.Failure
	if failure == nil {
		return
	}
	host, _ := os.Hostname()
	digest := sha256.Sum256([]byte(host + "\x00" + i.Root))
	machine := hex.EncodeToString(digest[:16])
	reference := "machine_" + machine
	const kind = "controller_fault"
	action := ""
	switch {
	case failure.ReportTarget != nil && failure.ReportTarget.ResolutionKey != "":
		// A prior resolution may have committed even though its reply was
		// lost. Reconcile that exact request before considering a new failure.
		action = "resolved"
	case failure.ReportTarget != nil && failure.ReportTarget.OpenKey != "" && !failure.Reported:
		// Reconcile an uncertain open before resolving even if the update
		// has since recovered; a delayed old open cannot follow resolution.
		action = "open"
	case failure.Attempts >= maxAttempts && !failure.Reported:
		action = "open"
	case failure.Attempts == 0 && (failure.Reported || failure.ReportTarget != nil):
		action = "resolved"
	default:
		return
	}
	target := failure.ReportTarget
	if target == nil {
		if failure.Reported {
			// Legacy bookkeeping has no proof of the original destination.
			log.Print("client update: retained health report has no verified destination; resolution remains pending")
			return
		}
		if service == nil {
			// A failed connection to the followed service cannot prove a
			// new report destination. Retained targets do not need it.
			return
		}
		identity, err := service.HealthReportIdentity(ctx, "", kind, reference)
		if err != nil {
			log.Printf("client update: health report identity unavailable: %v", err)
			return
		}
		path, err := filepath.Abs(binding.ProfilesFile)
		if err != nil {
			log.Print("client update: health report profile reference unavailable")
			return
		}
		binding.ProfilesFile = path
		context := service.Identity()
		target = &reportTarget{Binding: binding, InstanceID: context.InstanceID, WorkerID: context.WorkerID, Identity: identity, Reference: reference}
		// Persist before the first send: a lost reply cannot move this
		// possibly open report to a different profile on the next check.
		unlock, err := i.lockHelperContext(ctx)
		if err != nil {
			log.Printf("client update: %v", err)
			return
		}
		current, readErr := i.readStateLocked()
		if readErr != nil {
			unlock()
			log.Printf("client update: %v", readErr)
			return
		}
		if current.Rollbacks != state.Rollbacks || current.Failure == nil || current.Failure.ReportTarget != nil ||
			current.Failure.Reported || current.Failure.Attempts < maxAttempts {
			unlock()
			return
		}
		current.Failure.ReportTarget = target
		err = writeJSON(i.statePath(), current)
		unlock()
		if err != nil {
			log.Printf("client update: %v", err)
			return
		}
	}
	// Reopen the exact original profile, using its current credential
	// reference. A deleted or rebound profile leaves the report pending.
	bound, profileErr := profile.LoadBinding(target.Binding.ProfilesFile, target.Binding.Profile)
	if profileErr != nil || bound.Context.InstanceID != target.InstanceID || bound.Context.WorkerID != target.WorkerID {
		log.Print("client update: original health report profile unavailable or changed; report remains pending")
		return
	}
	reportService, err := client.New(ctx, bound)
	if err != nil {
		log.Printf("client update: original health report service unavailable: %v", err)
		return
	}
	defer reportService.Close()
	if target.Reference != "" {
		reference = target.Reference
	} else {
		// Older bookkeeping can only recover the reference if the current
		// candidate still proves the exact retained report identity.
		identity, err := reportService.HealthReportIdentity(ctx, "", kind, reference)
		if err != nil || identity != target.Identity {
			log.Print("client update: retained health report reference unavailable; report remains pending")
			return
		}
	}
	detail := ""
	key := fmt.Sprintf("client-update-%s-%s-%d", action, reference, time.Now().UnixNano())
	if action == "open" {
		// Retain the exact request before its first send. A lost reply or a
		// changed failure detail must not create another open occurrence.
		unlock, err := i.lockHelperContext(ctx)
		if err != nil {
			log.Printf("client update: %v", err)
			return
		}
		current, readErr := i.readStateLocked()
		if readErr != nil {
			unlock()
			log.Printf("client update: %v", readErr)
			return
		}
		if current.Failure == nil || current.Failure.ReportTarget == nil || *current.Failure.ReportTarget != *target ||
			current.Failure.Reported || (current.Failure.Attempts < maxAttempts && target.OpenKey == "") {
			unlock()
			return
		}
		if target.OpenKey != "" {
			key, detail = target.OpenKey, target.OpenDetail
		} else {
			detail = boundedHealthReportDetail(fmt.Sprintf("Client update to %s failed on %s, which stays on its current clients: %s", current.Failure.Revision, host, current.Failure.Reason))
			candidate := *target
			candidate.Reference, candidate.OpenKey, candidate.OpenDetail = reference, key, detail
			current.Failure.ReportTarget = &candidate
			err = writeJSON(i.statePath(), current)
			if err == nil {
				target = &candidate
			}
		}
		unlock()
		if err != nil {
			log.Printf("client update: %v", err)
			return
		}
	} else if action == "resolved" {
		// Store the exact reference and idempotency key before sending.
		// A later helper rollback cannot erase the uncertain resolution.
		unlock, err := i.lockHelperContext(ctx)
		if err != nil {
			log.Printf("client update: %v", err)
			return
		}
		current, readErr := i.readStateLocked()
		if readErr != nil {
			unlock()
			log.Printf("client update: %v", readErr)
			return
		}
		if current.Failure == nil || current.Failure.ReportTarget == nil || *current.Failure.ReportTarget != *target ||
			(current.Failure.Attempts != 0 && target.ResolutionKey == "") {
			unlock()
			return
		}
		if target.ResolutionKey != "" {
			key = target.ResolutionKey
		} else {
			candidate := *target
			candidate.Reference, candidate.ResolutionKey = reference, key
			current.Failure.ReportTarget = &candidate
			err = writeJSON(i.statePath(), current)
			if err == nil {
				target = &candidate
			}
		}
		unlock()
		if err != nil {
			log.Printf("client update: %v", err)
			return
		}
	}
	if _, err := reportService.ReportHealthIssueForIdentity(ctx, key, "", kind, action, detail, reference, target.Identity); err != nil {
		log.Printf("client update: health report not sent: %v", err)
		return
	}
	// Merge the acknowledged report under the short helper lock. A newly
	// failed helper retains its own failure even if an older report closed.
	unlock, err := i.lockHelperContext(ctx)
	if err != nil {
		log.Printf("client update: %v", err)
		return
	}
	current, readErr := i.readStateLocked()
	if readErr != nil {
		unlock()
		log.Printf("client update: %v", readErr)
		return
	}
	if current.Failure == nil || current.Failure.ReportTarget == nil || *current.Failure.ReportTarget != *target {
		unlock()
		return
	}
	reopen, settle := false, false
	if action == "open" {
		current.Failure.Reported = true
		candidate := *target
		candidate.OpenKey, candidate.OpenDetail = "", ""
		current.Failure.ReportTarget = &candidate
		settle = current.Failure.Attempts == 0
	} else if current.Failure.Attempts == 0 {
		current.Failure = nil
	} else {
		current.Failure.Reported = false
		current.Failure.ReportTarget = nil
		reopen = current.Failure.Attempts >= maxAttempts
	}
	err = writeJSON(i.statePath(), current)
	unlock()
	if err != nil {
		log.Printf("client update: %v", err)
		return
	}
	if reopen {
		// The old resolution is now settled. Report the newer exhausted
		// failure using the current service, not the old report binding.
		i.report(ctx, service, binding)
	} else if settle {
		// Recovery raced the uncertain open. Now that it is confirmed,
		// settle that one original report with the durable resolution key.
		i.report(ctx, service, binding)
	}
}

// Check runs one automatic check when updates are on and the last one, by any
// program on this machine, is old enough.
func (i Installation) Check(ctx context.Context) (Result, error) {
	idle := Result{State: "unchanged", SourceRevision: i.Current()}
	if !supported || idle.SourceRevision == "" {
		return idle, nil
	}
	binding, err := i.AutoUpdate()
	if err != nil || binding == nil {
		return idle, err
	}
	state, err := i.readStateForUpdateContext(ctx)
	if err != nil {
		return idle, err
	}
	if since := time.Since(state.CheckedAt); since >= 0 && since < checkEvery {
		return idle, nil
	}
	if err := ctx.Err(); err != nil {
		return idle, err
	}
	release, held, err := i.lock()
	if err != nil || !held {
		return idle, err
	}
	defer release()
	// Another program may have checked while this one looked.
	state, err = i.readStateForUpdateContext(ctx)
	if err != nil {
		return idle, err
	}
	if since := time.Since(state.CheckedAt); since >= 0 && since < checkEvery {
		return idle, nil
	}
	i.removeStaged()
	return i.follow(ctx, *binding, true)
}

// Watch checks for the life of a long-running client program. Programs that
// run from outside a managed installation never update it.
func Watch(ctx context.Context) {
	installation, managed, err := Locate()
	if err != nil || !managed || !supported {
		return
	}
	// Chats often start together; spread their first look.
	wait := time.Minute + rand.N(2*time.Minute)
	lastProblem := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		result, err := installation.Check(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			if problem := err.Error(); problem != lastProblem {
				log.Printf("client update: %s", problem)
				lastProblem = problem
			}
		case result.State == "updated":
			lastProblem = ""
			log.Printf("client update: %s selected (was %s)", result.SourceRevision, result.PreviousRevision)
		}
		wait = time.Minute + rand.N(time.Minute)
	}
}
