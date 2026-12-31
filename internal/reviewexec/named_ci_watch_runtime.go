package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const namedCIWatchInterval = core.NamedCIWatchSweepInterval
const namedCIWatchEnrollmentPath = "POST /api/v1/projects/{project_id}/reviews/ci/named-watch"

type namedCIWatchProvider interface {
	QualifyNamedWatchRegistration(context.Context, reviewprovider.CITarget, reviewprovider.CIMainJobSelector, int64) (cimodel.NamedWatchIdentity, reviewprovider.NamedWaitRegistration, error)
	QualifyNamedWatchSuccess(context.Context, cimodel.NamedWatchIdentity, int64) (reviewprovider.NamedWaitSuccess, bool, error)
}
type namedCIWatchReader struct {
	provider    namedCIWatchProvider
	fingerprint string
	account     int64
}
type namedCIWatchRuntime struct {
	readers      map[string]namedCIWatchReader
	flight       chan struct{}
	permitMu     sync.Mutex
	sweepPending bool // guarded by permitMu
	start        sync.Once
	cursor       core.NamedCIWatchCursor // only the one sweep goroutine advances it
	cooldown     time.Time               // guarded by flight, shared across named reads only
	now          func() time.Time        // optional deterministic clock, set before use
}

// SetNamedCIWatchReader is boot-only. Only the explicitly enabled existing
// capability may be used, with the exact server-configured reader account.
func (e *Engine) SetNamedCIWatchReader(capability string, account int64, provider *reviewprovider.GitHub) {
	if provider != nil {
		e.setNamedCIWatchReader(capability, account, provider)
	}
}

func (e *Engine) setNamedCIWatchReader(capability string, account int64, provider namedCIWatchProvider) {
	if provider == nil || account < 1 {
		return
	}
	existing, ok := e.capabilities[capability]
	if !ok || !hash.MatchString(existing.Fingerprint) {
		return
	}
	if e.namedCIWatches == nil {
		e.namedCIWatches = &namedCIWatchRuntime{readers: make(map[string]namedCIWatchReader), flight: make(chan struct{}, 1)}
	}
	e.namedCIWatches.readers[capability] = namedCIWatchReader{provider, existing.Fingerprint, account}
}

// NamedCIWatchEnabled reports whether any operator-selected reader was installed.
func (e *Engine) NamedCIWatchEnabled() bool { return e.namedCIWatches != nil }

func unavailableNamedCIWatch() error {
	return core.Fail("named_ci_watch_unavailable", "Durable named CI watches are not enabled for this reader.", 409)
}
func (n *namedCIWatchRuntime) acquire() bool {
	n.permitMu.Lock()
	defer n.permitMu.Unlock()
	if n.sweepPending {
		return false
	}
	select {
	case n.flight <- struct{}{}:
		return true
	default:
		return false
	}
}

// The sole sweep owner reserves the next permit without changing enrollment's
// nonblocking response or issuing any additional provider observations.
func (n *namedCIWatchRuntime) acquireSweep(ctx context.Context) bool {
	n.permitMu.Lock()
	if n.sweepPending {
		n.permitMu.Unlock()
		return false
	}
	n.sweepPending = true
	n.permitMu.Unlock()
	defer func() {
		n.permitMu.Lock()
		n.sweepPending = false
		n.permitMu.Unlock()
	}()

	select {
	case <-ctx.Done():
		return false
	case n.flight <- struct{}{}:
		if ctx.Err() != nil {
			<-n.flight
			return false
		}
		return true
	}
}
func (n *namedCIWatchRuntime) clock() time.Time {
	if n.now != nil {
		return n.now()
	}
	return time.Now()
}
func (n *namedCIWatchRuntime) backoff(err error) bool {
	var refusal *reviewprovider.Error
	if !errors.As(err, &refusal) || refusal.Code != "provider_rate_limited" {
		return false
	}
	now := n.clock()
	next := now.Add(time.Minute)
	if refusal.RetryTiming.State == "proven" && refusal.RetryTiming.NotBefore.After(next) {
		next = refusal.RetryTiming.NotBefore
	} else if refusal.RetryAfterSeconds > 60 {
		next = now.Add(time.Duration(min(refusal.RetryAfterSeconds, 86400)) * time.Second)
	}
	if next.After(n.cooldown) {
		n.cooldown = next
	}
	return true
}
func (e *Engine) registerNamedCIWatchHTTP(mux apiroutes.Registrar) {
	if e.namedCIWatches != nil {
		apiroutes.Client(mux).HandleFunc(namedCIWatchEnrollmentPath, e.enrollNamedCIWatchHTTP)
	}
}

func (e *Engine) enrollNamedCIWatchHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cleanup := e.resultWaitContext(r.Context())
	defer cleanup()
	ctx, cancel := context.WithTimeout(ctx, core.NamedCIWatchPermitWaitBudget)
	defer cancel()
	if err := operationResponseDeadlineAt(w, time.Now().Add(reviewprovider.CIObservationTimeout+8*time.Second)); err != nil {
		core.WriteError(w, err)
		return
	}
	r = r.WithContext(ctx)
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	key, err := core.IdempotencyKey(r, "validation_failed")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var input struct {
		Enable     bool   `json:"notify_on_success"`
		PullNumber int64  `json:"pull_number"`
		HeadSHA    string `json:"head_sha"`
		BaseSHA    string `json:"base_sha"`
		WorkflowID int64  `json:"workflow_id"`
		JobName    string `json:"job_name"`
		TTLSeconds int64  `json:"ttl_seconds"`
	}
	if err = readCIWatchBody(w, r, &input); err != nil {
		core.WriteError(w, err)
		return
	}
	selector := reviewprovider.CIMainJobSelector{WorkflowID: input.WorkflowID, Name: input.JobName}
	if !input.Enable || input.PullNumber < 1 || input.PullNumber > 2147483647 || !sha.MatchString(input.HeadSHA) || !sha.MatchString(input.BaseSHA) ||
		input.TTLSeconds < 300 || input.TTLSeconds > int64(core.NamedCIWatchMaxTTL/time.Second) || !selector.Valid() ||
		strings.TrimSpace(input.JobName) != input.JobName {
		core.WriteError(w, invalid())
		return
	}

	var pin core.NamedCIWatchReaderPin
	err = e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		config, revision, err := readConfiguration(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		capability, ok := e.capabilities[config.CapabilityID]
		reader, exists := e.namedCIWatches.readers[config.CapabilityID]
		if config.Paused || !ok || !exists || reader.fingerprint != capability.Fingerprint {
			return unavailableNamedCIWatch()
		}
		pin = core.NamedCIWatchReaderPin{Capability: config.CapabilityID, Fingerprint: reader.fingerprint, Revision: revision, Account: reader.account}
		return nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	reader := e.namedCIWatches.readers[pin.Capability]
	owner, err := e.store.PreflightNamedCIWatchEnrollment(ctx, scope, pin)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	intent := core.NamedCIWatchIntent{PullNumber: input.PullNumber, WorkflowID: input.WorkflowID, HeadSHA: input.HeadSHA,
		BaseSHA: input.BaseSHA, JobName: input.JobName, TTL: time.Duration(input.TTLSeconds) * time.Second}
	replay := func() bool {
		prior, ok, err := e.store.ReplayNamedCIWatchEnrollment(ctx, scope, key, owner, intent)
		if err != nil {
			core.WriteError(w, err)
		} else if ok {
			core.WriteJSON(w, http.StatusAccepted, prior)
		}
		return ok || err != nil
	}
	if replay() {
		return
	}
	if !core.ValidMessageReplayID(scope.WorkerID) {
		core.WriteError(w, unavailableNamedCIWatch())
		return
	}
	if !e.namedCIWatches.acquire() {
		core.WriteError(w, core.Fail("overloaded", "The named CI reader is busy; retry the same enrollment.", 429))
		return
	}
	defer func() { <-e.namedCIWatches.flight }()
	// A competing enrollment may have committed after our first read.
	if replay() {
		return
	}
	if e.namedCIWatches.clock().Before(e.namedCIWatches.cooldown) {
		core.WriteError(w, core.Fail("overloaded", "The named CI reader is cooling down; retry the same enrollment later.", 429))
		return
	}
	identity, proof, err := reader.provider.QualifyNamedWatchRegistration(ctx, reviewprovider.CITarget{Repository: owner.Repository,
		RepositoryID: owner.RepositoryID, PullNumber: input.PullNumber, HeadSHA: input.HeadSHA, BaseSHA: input.BaseSHA}, selector, reader.account)
	if err != nil || !identity.Valid() {
		if e.namedCIWatches.backoff(err) {
			core.WriteError(w, core.Fail("provider_rate_limited", "The named CI reader was rate limited; retry the same enrollment later.", http.StatusTooManyRequests))
			return
		}
		var refusal *reviewprovider.Error
		if errors.As(err, &refusal) && (refusal.RetryableSourceRead() ||
			!refusal.OutcomeUnknown && refusal.Code == "provider_unavailable" && refusal.Status == http.StatusServiceUnavailable) {
			e.namedCIWatches.retainUnavailableFloor(refusal)
			// Classification is separate from immediate retry eligibility. Relay
			// only a validated provider floor, rounded up rather than shortened.
			if timing := refusal.RetryTiming; timing.State == "proven" {
				delay := timing.NotBefore.Sub(timing.ObservedAt)
				seconds := time.Duration(0)
				if delay > 0 {
					seconds = (delay-1)/time.Second + 1
				}
				w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
			}
			core.WriteError(w, core.Fail("provider_unavailable", "The named CI provider is temporarily unavailable; retry the same enrollment.", http.StatusServiceUnavailable))
			return
		}
		core.WriteError(w, core.Fail("named_ci_watch_unproven", "No exact current running named CI attempt was proven.", 409))
		return
	}
	receipt, err := e.store.EnrollNamedCIWatch(ctx, scope, key, owner, identity, proof, intent)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusAccepted, receipt)
}

// StartNamedCIWatchSweep starts exactly one no-fanout owner under the daemon
// review lifetime; no config means no goroutine and no provider observations.
func (e *Engine) StartNamedCIWatchSweep(ctx context.Context, report func(error)) <-chan struct{} {
	done := make(chan struct{})
	if e.namedCIWatches == nil {
		return nil
	}
	started := false
	e.namedCIWatches.start.Do(func() {
		started = true
		go func() {
			defer close(done)
			timer := time.NewTimer(namedCIWatchInterval)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
				if ctx.Err() != nil {
					return
				}
				if err := e.sweepNamedCIWatchOnce(ctx); err != nil && ctx.Err() == nil && report != nil {
					report(err)
				}
				timer.Reset(namedCIWatchInterval)
			}
		}()
	})
	if !started {
		close(done)
	}
	return done
}

func (e *Engine) sweepNamedCIWatchOnce(ctx context.Context) error {
	n := e.namedCIWatches
	if n == nil || ctx.Err() != nil {
		return nil
	}
	waitCtx, stopWait := context.WithTimeout(ctx, core.NamedCIWatchPermitWaitBudget)
	acquired := n.acquireSweep(waitCtx)
	stopWait()
	if !acquired {
		return nil
	}
	defer func() { <-n.flight }()
	if ctx.Err() != nil {
		return nil
	}
	if n.clock().Before(n.cooldown) {
		return nil
	}
	candidate, next, err := e.store.NextNamedCIWatch(ctx, n.cursor)
	n.cursor = next
	if err != nil {
		return namedCIWatchSweepError(err)
	}
	if !candidate.Present() {
		return nil
	}
	reader, ok := n.readers[candidate.ReaderPin.Capability]
	if !ok || reader.fingerprint != candidate.ReaderPin.Fingerprint || reader.account != candidate.ReaderPin.Account {
		return nil
	}
	readCtx, cancel := context.WithTimeout(ctx, reviewprovider.CIObservationTimeout)
	defer cancel()
	proof, ok, err := reader.provider.QualifyNamedWatchSuccess(readCtx, candidate.Identity, reader.account)
	if err != nil {
		return n.namedCIWatchObservationError(ctx, err)
	}
	if !ok {
		return nil
	} // provider does its own budget/backoff; never retry inline
	_, err = e.store.SettleNamedCIWatchCandidate(ctx, candidate, proof, publishNamedCIWatchCompletion)
	return namedCIWatchSweepError(err)
}

// A removed provider object or canceled sweep proves no result. Report other
// unexpected failures through the daemon diagnostic sink without leaking raw
// request or transport details, and do not settle or retry inside this sweep.
func (n *namedCIWatchRuntime) namedCIWatchObservationError(ctx context.Context, err error) error {
	if n.backoff(err) || ctx.Err() != nil {
		return nil
	}
	var refusal *reviewprovider.Error
	if errors.As(err, &refusal) {
		if refusal.Code == "provider_not_found" && refusal.Status == http.StatusNotFound {
			return nil
		}
		n.retainUnavailableFloor(refusal)
	}
	return core.Fail("named_ci_watch_observation_failed", "The named CI reader could not verify the current provider observation.", http.StatusBadGateway)
}

// retainUnavailableFloor runs while the shared observation permit is held.
func (n *namedCIWatchRuntime) retainUnavailableFloor(refusal *reviewprovider.Error) {
	if refusal.Code == "provider_unavailable" && refusal.Status == http.StatusServiceUnavailable &&
		!refusal.OutcomeUnknown && refusal.RetryTiming.State == "proven" &&
		refusal.RetryTiming.NotBefore.After(n.clock()) && refusal.RetryTiming.NotBefore.After(n.cooldown) {
		// This is a proven provider floor, not the throttle fallback.
		n.cooldown = refusal.RetryTiming.NotBefore
	}
}

func namedCIWatchSweepError(err error) error {
	var denied *core.Error
	if errors.As(err, &denied) && (denied.Status == 404 || denied.Status == 409 || denied.Status == 403 || denied.Status == 401) {
		return nil
	}
	return err
}
