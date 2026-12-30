package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const routineWakeRecheck = 30 * time.Second

type wakeBatch struct {
	messages, jobs int
	retryJobs      int // direct job hints already saved for a pending retry
	reminder       bool
	retryInbox     bool // recheck pending messages without acknowledging a new arrival
	cursor         string
	hostSequence   int64
	hostJobs       map[string]int64
}

func (b wakeBatch) empty() bool { return b.messages+b.jobs == 0 && !b.reminder && !b.retryInbox }

func (b *wakeBatch) add(other wakeBatch) {
	b.messages += other.messages
	b.jobs += other.jobs
	b.retryJobs += other.retryJobs
	b.reminder = b.reminder || other.reminder
	b.retryInbox = b.retryInbox || other.retryInbox
	b.hostSequence = max(b.hostSequence, other.hostSequence)
	for id, seq := range other.hostJobs {
		if b.hostJobs == nil {
			b.hostJobs = make(map[string]int64)
		}
		b.hostJobs[id] = max(b.hostJobs[id], seq)
	}
}

// notifier coalesces one worker's attention signals into wakes.
type notifier struct {
	// hostLookup is used only by enrolled project host streams.
	// Inbox reads use the manager's existing project read permission.
	hostLookup    func(context.Context) (client.WakeLocation, error)
	inboxLookup   func(context.Context) (client.WakeInboxDigest, error)
	hostReady     func(context.Context, []string) (bool, error)
	hostDone      func(wakeBatch)
	hostRetryJobs func(wakeBatch) error

	config *Config
	worker *Worker
	state  *cursorStore
	now    func() time.Time
	send   func(context.Context, *Config, client.WakeLocation, string) error
	kick   chan struct{}
	// usage holds Codex wakes while Codex is out of usage; nil never holds.
	usage *usageGate

	mu             sync.Mutex
	pending        wakeBatch
	cursor         string
	inFlight       bool
	inFlightEvents bool
	first, last    time.Time
	lastWake       time.Time
	queuedAt       time.Time // set by the synchronous sender only for a queued Codex wake
	lastReminder   time.Time
	stuckTimer     *time.Timer
	stuckThread    string
	stuckQueuedAt  time.Time
	stuckVersion   uint64
	turnMu         sync.Mutex
	turnWatch      int
	stopTurn       context.CancelFunc
	stopStuck      context.CancelFunc
	watchThread    string
	watched        wakeBatch
	savedRetries   int // under turnMu, includes retries in the middle of a send
	watchSince     int64

	// Only the notifier goroutine schedules retries and routine wakes.
	reminderRetry      <-chan time.Time
	resolutionRetry    <-chan time.Time
	lastRoutineAttempt time.Time
	loggedHoldUntil    time.Time
	lastHostProbe      string
	missingReported    client.WakeLocation // claim already reported as missing
	missingRetry       <-chan time.Time
	missingOwed        client.WakeLocation // the report missingRetry repeats
	missingOwedLast    string
}

func newNotifier(config *Config, w *Worker, state *cursorStore) *notifier {
	n := &notifier{config: config, worker: w, state: state, now: time.Now, kick: make(chan struct{}, 1), usage: codexUsageGate}
	n.send = func(ctx context.Context, config *Config, location client.WakeLocation, text string) error {
		return deliverTracked(ctx, config, location, text, &n.queuedAt)
	}
	if state != nil {
		n.lastRoutineAttempt, _ = time.Parse(time.RFC3339Nano, state.get(routineWakeKey(w.key)))
		n.lastReminder, _ = time.Parse(time.RFC3339Nano, state.get(inboxReminderKey(w.key)))
		if jobs, _ := strconv.Atoi(state.get(usageRetryKey(w.key))); jobs > 0 {
			n.savedRetries = jobs
			n.observe(wakeBatch{jobs: jobs, retryJobs: jobs})
		}
	}
	return n
}

func routineWakeKey(workerKey string) string { return "routine-wake/" + workerKey }

func (n *notifier) signal(messages, jobs int) {
	n.observe(wakeBatch{messages: messages, jobs: jobs})
}

// observe advances the live stream position while keeping the saved position
// behind pending or in-flight attention until it is handled.
func (n *notifier) observe(batch wakeBatch) {
	n.mu.Lock()
	if batch.cursor != "" {
		n.cursor = batch.cursor
	}
	if batch.empty() {
		if n.pending.empty() && !n.inFlight {
			n.saveCursor(n.cursor)
		}
		n.mu.Unlock()
		return
	}
	now := n.now()
	if n.pending.empty() {
		n.first = now
	}
	n.last = now
	n.pending.add(batch)
	n.mu.Unlock()
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

func (n *notifier) saveCursor(cursor string) {
	if n.state != nil && cursor != "" {
		n.state.set(n.worker.key, cursor)
	}
}

// due reports the time left to settle the burst and wait out quiet hours.
// For host streams the local interval is already known. Per-worker streams
// read the current claim after settling because the interval depends on it.
func (n *notifier) due(host bool) (wait time.Duration, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.pending.empty() {
		return 0, false
	}
	now := n.now()
	settle := time.Duration(n.config.SettleSeconds) * time.Second
	at := minTime(n.last.Add(settle), n.first.Add(3*settle))
	if host {
		at = maxTime(at, n.lastWake.Add(n.localInterval()))
	}
	if quiet := n.config.quietUntil(maxTime(at, now)); !quiet.IsZero() {
		at = quiet
	}
	return max(at.Sub(now), 0), true
}

func (n *notifier) localInterval() time.Duration {
	return time.Duration(n.config.MinIntervalSeconds) * time.Second
}

// outstanding reports attention still pending or in the middle of a wake.
func (n *notifier) outstanding() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return !n.pending.empty() || n.inFlight
}

func (n *notifier) outstandingEvents() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.inFlightEvents || n.pending.messages+n.pending.jobs > 0 || n.pending.retryInbox
}

func (n *notifier) take() wakeBatch {
	n.mu.Lock()
	defer n.mu.Unlock()
	batch := n.pending
	batch.cursor = n.cursor
	n.pending = wakeBatch{}
	n.inFlight = true
	n.inFlightEvents = batch.messages+batch.jobs > 0 || batch.retryInbox
	return batch
}

func (n *notifier) finish(batch wakeBatch, retry bool) {
	if !retry && n.hostDone != nil && batch.hostSequence > 0 {
		n.hostDone(batch)
	}
	if !retry && batch.jobs > 0 && batch.retryJobs > 0 && n.hostDone == nil && n.state != nil {
		// A retry delivered outside the Codex watch (for example, after a
		// change of claim) retires only its own saved count.
		n.turnMu.Lock()
		n.savedRetries -= batch.retryJobs
		n.state.set(usageRetryKey(n.worker.key), jobCount(n.savedRetries+n.watched.jobs))
		n.turnMu.Unlock()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.inFlight = false
	n.inFlightEvents = false
	if retry {
		if n.pending.empty() {
			now := n.now()
			n.first, n.last = now, now
		}
		n.pending.add(batch)
		return
	}
	if n.pending.empty() {
		n.saveCursor(n.cursor)
	} else {
		n.saveCursor(batch.cursor)
	}
}

func (n *notifier) stopWatches() {
	n.turnMu.Lock()
	n.turnWatch++
	if n.stopTurn != nil {
		n.stopTurn()
	}
	n.turnMu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stuckVersion++
	if n.stuckTimer != nil {
		n.stuckTimer.Stop()
		n.stuckTimer = nil
	}
	if n.stopStuck != nil {
		n.stopStuck()
	}
}

func (n *notifier) run(ctx context.Context) {
	defer n.stopWatches()
	for ctx.Err() == nil {
		wait, ok := n.due(n.hostLookup != nil)
		kick := n.kick
		if ok && wait == 0 {
			if err := activity.RLock(ctx); err != nil {
				return
			}
			// A replacement can hold the slot past the start of quiet hours.
			if wait, ok = n.due(n.hostLookup != nil); !ok || wait > 0 {
				activity.RUnlock()
				continue
			}
			wait = n.fire(ctx)
			activity.RUnlock()
			if wait == 0 {
				continue
			}
			// Signals still accumulate. They cannot shorten this hold; after
			// it ends the settle time and live interval are checked again.
			kick = nil
		}
		var due <-chan time.Time
		if ok {
			due = time.After(wait)
		}
		// A health retry must neither shorten a delivery hold nor require
		// a new wake to arrive.
	waiting:
		for {
			select {
			case <-ctx.Done():
				return
			case <-kick:
				break waiting
			case <-due:
				break waiting
			case <-n.reminderRetry:
				if err := activity.RLock(ctx); err != nil {
					return
				}
				n.mu.Lock()
				n.saveReminderLocked()
				n.mu.Unlock()
				activity.RUnlock()
			case <-n.missingRetry:
				if err := activity.RLock(ctx); err != nil {
					return
				}
				n.reportMissingChat(ctx, n.missingOwed, n.missingOwedLast)
				activity.RUnlock()
			case <-n.resolutionRetry:
				if err := activity.RLock(ctx); err != nil {
					return
				}
				n.trackResolution(openProblems.resolveIssue(n.worker, "wake_failed", true))
				activity.RUnlock()
			}
		}
	}
}

// The schedule can change during a lookup or the retry delay.
func (n *notifier) quietWait() time.Duration {
	now := n.now()
	if until := n.config.quietUntil(now); !until.IsZero() {
		return until.Sub(now)
	}
	return 0
}

func (n *notifier) fire(ctx context.Context) time.Duration {
	var location client.WakeLocation
	if n.hostLookup == nil {
		w := n.worker
		c := w.client.Load()
		if c == nil {
			return routineWakeRecheck
		}
		readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		pause, pauseErr := c.WorkerPause(readCtx)
		if pauseErr != nil {
			log.Printf("worker %s: pause state unreadable, wake held: %v", w.name(), describe(pauseErr))
			return routineWakeRecheck
		}
		if pause.Paused {
			log.Printf("worker %s: paused, wake skipped", w.name())
			n.drop(n.take())
			return 0
		}
		locationResult, err := c.WakeLocation(readCtx)
		if err != nil {
			log.Printf("worker %s: wake location unreadable, wake held: %v", w.name(), describe(err))
			return routineWakeRecheck
		}
		location = locationResult
		if location.Kind == "codex" && len(n.config.hostWakeSources) != 0 {
			retirement, err := c.WorkerRetirement(readCtx, c.Identity().WorkerID)
			if err != nil {
				log.Printf("worker %s: retirement state unreadable, wake held: %v", w.name(), describe(err))
				return routineWakeRecheck
			}
			if retirement.Retired {
				n.drop(n.take())
				return 0
			}
		}
		if location.Kind == "routine" {
			setting, err := c.Setting(readCtx, settingsmodel.RoutineWakeIntervalPrefix+c.Identity().WorkerID)
			if err != nil {
				log.Printf("worker %s: routine wake interval unreadable, wake held: %v", w.name(), describe(err))
				return routineWakeRecheck
			}
			seconds, _ := strconv.Atoi(setting.Value) // the typed client validates the interval
			return n.fireRoutine(ctx, location, time.Duration(seconds)*time.Second)
		}
		if wait := n.lastWake.Add(n.localInterval()).Sub(n.now()); wait > 0 {
			return wait
		}
	}

	batch := n.take()
	var err error
	var reminder bool
	deliveredBatch := batch
	var heldBatch wakeBatch
	for attempt, delay := 1, 5*time.Second; attempt <= 3; attempt, delay = attempt+1, delay*4 {
		messageBatch := batch
		var held wakeBatch
		if n.hostReady != nil && len(batch.hostJobs) > 0 {
			messageBatch, held = n.recheckHostBatch(ctx, batch)
		}
		deliveredBatch, heldBatch = messageBatch, held
		var message string
		if n.hostReady != nil && messageBatch.empty() {
			// All checked jobs were stale or unresolved; only a real message or
			// reminder needs the independently authorized inbox read.
			if !held.empty() {
				n.finish(messageBatch, false)
				n.observe(held)
				return routineWakeRecheck
			}
			n.drop(messageBatch)
			return 0
		}
		message, reminder, err = n.prepareWake(ctx, messageBatch)
		if err != nil {
			n.finish(batch, true)
			return routineWakeRecheck
		}
		if message == "" {
			if !held.empty() {
				n.finish(messageBatch, false)
				n.observe(held)
				return routineWakeRecheck
			}
			n.drop(messageBatch)
			return 0
		}
		if n.hostLookup != nil {
			readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			location, err = n.hostLookup(readCtx)
			cancel()
			if err != nil {
				return n.claimChanged(batch, err)
			}
		}
		if n.usage != nil && location.Kind == "codex" && strings.EqualFold(location.Host, n.config.Host) {
			if wait := n.usage.admit(ctx, location.Target); wait > 0 {
				n.finish(batch, true)
				return wait
			}
		}
		// The checks above and the wait before a retry can outlast the claim.
		if err := n.confirmClaim(ctx, location); err != nil {
			return n.claimChanged(batch, err)
		}
		if wait := n.quietWait(); wait > 0 {
			n.finish(batch, true)
			return wait
		}
		n.lastWake = n.now()
		callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		location, err = n.sendWake(callCtx, location, message)
		cancel()
		if err == nil || permanent(err) || errors.Is(err, errNoChat) || errors.Is(err, errUnclaimed) ||
			errors.Is(err, errElsewhere) || unconfirmed(err) || errors.Is(err, errBusy) || errors.Is(err, errNotStarted) {
			break
		}
		if attempt == 3 {
			break
		}
		select {
		case <-ctx.Done():
			n.finish(batch, true)
			return 0
		case <-time.After(delay):
		}
	}
	if reminder && err == nil {
		n.recordReminder()
	}
	retain := err != nil && !permanent(err) && !errors.Is(err, errUnclaimed) && !errors.Is(err, errElsewhere)
	if retain {
		n.finish(batch, true)
	} else {
		checkpoint := deliveredBatch
		if err == nil && location.Kind == "codex" && n.usage != nil {
			// Save the direct count before advancing the cursor. The host
			// ledger already holds the exact IDs. Only acknowledge messages
			// until the watcher settles the jobs.
			if saveErr := n.watchTurn(ctx, location.Target, deliveredBatch); saveErr != nil {
				log.Printf("worker %s: turn checkpoint failed, retaining wake: %v", n.worker.name(), saveErr)
				n.finish(batch, true)
				return max(n.localInterval(), routineWakeRecheck)
			}
			if deliveredBatch.jobs > 0 {
				checkpoint.jobs, checkpoint.hostJobs = 0, nil
			}
		}
		n.finish(checkpoint, false)
		if !heldBatch.empty() {
			n.observe(heldBatch)
		}
	}
	n.reportDelivery(location, deliveredBatch, err, retain)
	if retain || !heldBatch.empty() {
		return max(n.localInterval(), routineWakeRecheck)
	}
	return 0
}

var errClaimChanged = errors.New("the claim changed before the wake was sent")

// confirmClaim rereads the claim just before a send, and for a direct worker
// its pause. The service checks a host claim's pause itself.
func (n *notifier) confirmClaim(ctx context.Context, location client.WakeLocation) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var current client.WakeLocation
	var err error
	if n.hostLookup != nil {
		current, err = n.hostLookup(ctx)
	} else {
		c := n.worker.client.Load()
		if c == nil {
			return errInboxDisconnected
		}
		pause, pauseErr := c.WorkerPause(ctx)
		if pauseErr != nil {
			return pauseErr
		}
		if pause.Paused {
			return errClaimChanged // the next check drops the wake
		}
		current, err = c.WakeLocation(ctx)
	}
	if err == nil && current != location {
		err = errClaimChanged
	}
	return err
}

// claimChanged holds the wake when its claim changed or could not be read.
// Nothing was sent. An unclaimed host wake has nowhere left to go.
func (n *notifier) claimChanged(batch wakeBatch, err error) time.Duration {
	log.Printf("worker %s: wake held, claim not confirmed: %v", n.worker.name(), describe(err))
	if errors.Is(err, errUnclaimed) {
		n.drop(batch)
	} else {
		n.finish(batch, true)
	}
	return routineWakeRecheck
}

// drop retires attention that needs no wake, and with it any run of failures:
// new work must not inherit the time spent with nothing to deliver.
func (n *notifier) drop(batch wakeBatch) {
	n.finish(batch, false)
	openProblems.wakeIdle(n.worker)
}

// Separate unverified jobs from independently deliverable messages. A failed
// readiness read never manufactures a job wake or erases the exact hint.
func (n *notifier) recheckHostBatch(ctx context.Context, batch wakeBatch) (wakeBatch, wakeBatch) {
	ready, held := batch, wakeBatch{hostSequence: batch.hostSequence}
	ready.jobs, ready.hostJobs = 0, make(map[string]int64)
	held.hostJobs = make(map[string]int64)
	ids := make([]string, 0, len(batch.hostJobs))
	for id := range batch.hostJobs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	start, found := slices.BinarySearch(ids, n.lastHostProbe)
	if found {
		start++
	}
	for i := range ids {
		id := ids[(start+i)%len(ids)]
		seq := batch.hostJobs[id]
		if i >= 64 || call.Err() != nil {
			held.hostJobs[id] = seq
			continue
		}
		n.lastHostProbe = id
		ok, err := n.hostReady(call, []string{id})
		if err != nil {
			held.hostJobs[id] = seq
			continue
		}
		ready.hostJobs[id] = seq
		if ok {
			ready.jobs++
		}
	}
	held.jobs = len(held.hostJobs)
	return ready, held
}

func (n *notifier) fireRoutine(ctx context.Context, location client.WakeLocation, interval time.Duration) time.Duration {
	due := n.lastRoutineAttempt.Add(interval)
	if wait := due.Sub(n.now()); wait > 0 {
		if !n.loggedHoldUntil.Equal(due) {
			log.Printf("worker %s: routine wake held until %s (minimum interval %s, %s)", n.worker.name(), due.Format(time.RFC3339), interval, n.worker.key)
			n.loggedHoldUntil = due
		}
		return min(wait, routineWakeRecheck)
	}

	batch := n.take()
	message, reminder, err := n.prepareWake(ctx, batch)
	if err != nil {
		n.finish(batch, true)
		return routineWakeRecheck
	}
	if message == "" {
		n.drop(batch)
		return 0
	}
	if wait := n.quietWait(); wait > 0 {
		n.finish(batch, true)
		return wait
	}
	n.lastWake = n.now()
	// Persist before dispatch so even a restart during an ambiguous provider
	// response cannot immediately fire a second routine. Keep the saved
	// event cursor behind the batch until the provider accepts it.
	if err := n.recordRoutineAttempt(); err != nil {
		log.Printf("worker %s: routine checkpoint failed, wake held: %v", n.worker.name(), err)
		n.finish(batch, true)
		return routineWakeRecheck
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	err = n.send(callCtx, n.config, location, message)
	cancel()
	if checkpointErr := n.recordRoutineAttempt(); checkpointErr != nil {
		log.Printf("worker %s: keeping routine start checkpoint: %v", n.worker.name(), checkpointErr)
	}
	if reminder && err == nil {
		n.recordReminder()
	}
	// Even a configuration failure retains the routine's events until
	// acceptance. Report it immediately so the owner can correct it.
	retry := err != nil && !errors.Is(err, errElsewhere)
	n.finish(batch, retry)
	if ctx.Err() == nil {
		n.reportDelivery(location, batch, err, retry && !permanent(err))
	}
	if retry {
		// At zero interval still back off on provider failures.
		return routineWakeRecheck
	}
	return 0
}

func (n *notifier) recordRoutineAttempt() error {
	now := n.now()
	if n.state != nil {
		if err := n.state.replace(routineWakeKey(n.worker.key), now.Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	n.lastRoutineAttempt = now
	return nil
}

func (n *notifier) trackResolution(resolved bool) {
	n.resolutionRetry = nil
	if !resolved {
		n.resolutionRetry = time.After(time.Minute)
	}
}

func (n *notifier) reportDelivery(location client.WakeLocation, batch wakeBatch, err error, retrying bool) {
	w := n.worker
	switch {
	case errors.Is(err, errBusy):
		log.Printf("worker %s: wake held: %v", w.name(), err)
		openProblems.wakeIdle(w)
		if location.Kind == "codex" && n.hostLookup == nil {
			n.watchCodex(location.Target)
		}
	case errors.Is(err, errElsewhere):
		log.Printf("worker %s: not woken here: %v", w.name(), err)
	case errors.Is(err, errUnclaimed):
		log.Printf("worker %s: %v", w.name(), err)
	case err != nil:
		log.Printf("worker %s: wake not delivered: %v", w.name(), err)
		openProblems.wakeFailed(w, n.now(), retrying, err.Error())
	default:
		if location.Kind == "routine" {
			log.Printf("worker %s: woke routine (%d messages, %d jobs, %s)", w.name(), batch.messages, batch.jobs, w.key)
		} else {
			log.Printf("worker %s: woke %s %s (%d messages, %d jobs)", w.name(), location.Kind, location.Target, batch.messages, batch.jobs)
		}
		n.saveLastChat(location)
		n.trackResolution(openProblems.wakeDelivered(w))
		if location.Kind == "codex" && n.hostLookup == nil {
			n.watchCodex(location.Target)
		}
	}
}

// watchCodex reports a queued Codex wake still waiting after StuckMinutes.
// Codex leaves queued messages waiting after Stop, even across
// reopening, until the next message typed into the chat, and a chat held by
// another Codex process runs them only when that process does. The helper never re-queues or steers: it reports once and
// clears the problem when the wake is taken.
func (n *notifier) watchCodex(thread string) {
	stuckAfter := time.Duration(n.config.StuckMinutes) * time.Minute
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stuckTimer != nil {
		// Only a successful new enqueue replaces the timer on the same
		// thread. Busy probes and direct steers clear queuedAt.
		if n.stuckThread == thread && (n.queuedAt.IsZero() || n.stuckQueuedAt.Equal(n.queuedAt)) {
			return
		}
		n.stuckTimer.Stop()
		openProblems.resolve(n.worker, "wake_stuck")
	}
	if n.stopStuck != nil {
		n.stopStuck()
	}
	lifetime, stop := context.WithCancel(context.Background())
	n.stopStuck = stop
	n.stuckThread = thread
	n.stuckQueuedAt = n.queuedAt
	n.stuckVersion++
	version := n.stuckVersion
	var check func()
	check = func() {
		if err := activity.RLock(lifetime); err != nil {
			return
		}
		defer activity.RUnlock()
		ctx, cancel := context.WithTimeout(lifetime, 10*time.Second)
		waiting, err := codexWakeWaiting(ctx, thread)
		cancel()
		n.mu.Lock()
		defer n.mu.Unlock()
		if version != n.stuckVersion {
			return
		}
		if err != nil {
			n.stuckTimer = time.AfterFunc(stuckAfter, check)
			return
		}
		if waiting {
			openProblems.raise(n.worker, "wake_stuck", fmt.Sprintf("a wake has waited over %d minutes in Codex chat %s: the chat was stopped or is closed", n.config.StuckMinutes, thread))
			n.stuckTimer = time.AfterFunc(stuckAfter, check)
			return
		}
		if !openProblems.resolve(n.worker, "wake_stuck") {
			n.stuckTimer = time.AfterFunc(stuckAfter, check)
			return
		}
		n.stuckTimer = nil
	}
	n.stuckTimer = time.AfterFunc(stuckAfter, check)
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
