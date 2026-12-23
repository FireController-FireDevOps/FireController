package main

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const routineWakeRecheck = 30 * time.Second

type wakeBatch struct {
	messages, jobs int
	reminder       bool
	cursor         string
	hostSequence   int64
	hostJobs       map[string]int64
}

func (b wakeBatch) empty() bool { return b.messages+b.jobs == 0 && !b.reminder }

func (b *wakeBatch) add(other wakeBatch) {
	b.messages += other.messages
	b.jobs += other.jobs
	b.reminder = b.reminder || other.reminder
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
	hostLookup  func(context.Context) (client.WakeLocation, error)
	inboxLookup func(context.Context) (client.WakeInboxDigest, error)
	hostReady   func(context.Context, []string) (bool, error)
	hostDone    func(wakeBatch)
	// setting reads an operator setting; nil skips the quiet time check.
	setting func(context.Context, string) (settingsmodel.Detail, error)

	config *Config
	worker *Worker
	state  *cursorStore
	now    func() time.Time
	send   func(context.Context, *Config, client.WakeLocation, string) error
	kick   chan struct{}

	mu             sync.Mutex
	pending        wakeBatch
	cursor         string
	inFlight       bool
	inFlightEvents bool
	first, last    time.Time
	lastWake       time.Time
	lastReminder   time.Time
	stuckTimer     *time.Timer

	// Only the notifier goroutine reads and writes routine timing.
	lastRoutineAttempt time.Time
	loggedHoldUntil    time.Time
	quietHeld          bool // a wake waited for quiet time to end
	lastHostProbe      string
	missingReported    string // claimed chat already reported as missing
}

func newNotifier(config *Config, w *Worker, state *cursorStore) *notifier {
	n := &notifier{config: config, worker: w, state: state, now: time.Now, send: deliver, kick: make(chan struct{}, 1)}
	if state != nil {
		n.lastRoutineAttempt, _ = time.Parse(time.RFC3339Nano, state.get(routineWakeKey(w.key)))
		n.lastReminder, _ = time.Parse(time.RFC3339Nano, state.get(inboxReminderKey(w.key)))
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
	return n.inFlightEvents || n.pending.messages+n.pending.jobs > 0
}

func (n *notifier) take() wakeBatch {
	n.mu.Lock()
	defer n.mu.Unlock()
	batch := n.pending
	batch.cursor = n.cursor
	n.pending = wakeBatch{}
	n.inFlight = true
	n.inFlightEvents = batch.messages+batch.jobs > 0
	return batch
}

func (n *notifier) finish(batch wakeBatch, retry bool) {
	if !retry && n.hostDone != nil && batch.hostSequence > 0 {
		n.hostDone(batch)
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

func (n *notifier) run(ctx context.Context) {
	for ctx.Err() == nil {
		wait, ok := n.due(n.hostLookup != nil)
		kick := n.kick
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-kick:
				continue
			}
		}
		if wait == 0 {
			activity.RLock()
			wait = n.fire(ctx)
			activity.RUnlock()
			if wait == 0 {
				continue
			}
			// Signals still accumulate. They cannot shorten this hold; after
			// it ends the settle time and live interval are checked again.
			kick = nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-kick:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// quietSpread spaces the held wakes out when quiet time ends, so a machine
// doesn't start every one of its agents at the same moment.
const quietSpread = 2 * time.Minute

// quietWait holds the wake, events and cursor untouched, while the instance's
// quiet time runs. It looks again each minute in case someone ends it early.
func (n *notifier) quietWait(ctx context.Context) time.Duration {
	if n.setting == nil {
		return 0
	}
	readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	detail, err := n.setting(readCtx, settingsmodel.QuietUntil)
	if err != nil {
		log.Printf("worker %s: quiet time unreadable, wake held: %v", n.worker.name(), describe(err))
		return routineWakeRecheck
	}
	end, _ := time.Parse(time.RFC3339, detail.Value) // the typed client validates the value
	now := n.now()
	if now.Before(end) && !n.quietHeld {
		n.quietHeld = true
		log.Printf("worker %s: wake held, quiet until %s", n.worker.name(), detail.Value)
	}
	if n.quietHeld {
		hash := fnv.New32a()
		_, _ = hash.Write([]byte(n.worker.key))
		if wait := end.Add(time.Duration(hash.Sum32()%uint32(quietSpread/time.Second)) * time.Second).Sub(now); wait > 0 {
			return min(wait, time.Minute)
		}
		n.quietHeld = false
	}
	return 0
}

func (n *notifier) fire(ctx context.Context) time.Duration {
	if wait := n.quietWait(ctx); wait > 0 {
		return wait
	}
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
		if pauseErr == nil && pause.Paused {
			log.Printf("worker %s: paused, wake skipped", w.name())
			n.finish(n.take(), false)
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
				n.finish(n.take(), false)
				return 0
			}
		}
		if location.Kind == "routine" {
			if pauseErr != nil {
				log.Printf("worker %s: pause state unreadable, routine wake held: %v", w.name(), describe(pauseErr))
				return routineWakeRecheck
			}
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
			n.finish(messageBatch, false)
			if !held.empty() {
				n.observe(held)
				return routineWakeRecheck
			}
			return 0
		}
		message, reminder, err = n.prepareWake(ctx, messageBatch)
		if err != nil {
			n.finish(batch, true)
			return routineWakeRecheck
		}
		if message == "" {
			n.finish(messageBatch, false)
			if !held.empty() {
				n.observe(held)
				return routineWakeRecheck
			}
			openProblems.wakeIdle(n.worker)
			return 0
		}
		if n.hostLookup != nil {
			readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			location, err = n.hostLookup(readCtx)
			cancel()
			if err != nil {
				// The claim changed or could not be read: no wake was tried.
				n.finish(batch, !errors.Is(err, errUnclaimed))
				log.Printf("worker %s: wake held, claim not confirmed: %v", n.worker.name(), describe(err))
				return routineWakeRecheck
			}
		}
		n.lastWake = n.now()
		callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		location, err = n.sendWake(callCtx, location, message)
		cancel()
		if err == nil || permanent(err) || errors.Is(err, errNoChat) || errors.Is(err, errUnclaimed) || errors.Is(err, errElsewhere) || errors.Is(err, errBusy) {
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
	if reminder && (err == nil || permanent(err)) {
		n.recordReminder()
	}
	retain := err != nil && !permanent(err) && !errors.Is(err, errUnclaimed) && !errors.Is(err, errElsewhere)
	if retain {
		n.finish(batch, true)
	} else {
		n.finish(deliveredBatch, false)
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
		n.finish(batch, false)
		return 0
	}
	n.lastWake = n.now()
	// Persist before dispatch so even a restart during an ambiguous provider
	// response cannot immediately fire a second routine. Keep the saved
	// event cursor behind the batch until the provider accepts it.
	n.recordRoutineAttempt()
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	err = n.send(callCtx, n.config, location, message)
	cancel()
	n.recordRoutineAttempt()
	if reminder && err == nil {
		n.recordReminder()
	}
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

func (n *notifier) recordRoutineAttempt() {
	n.lastRoutineAttempt = n.now()
	if n.state != nil {
		n.state.set(routineWakeKey(n.worker.key), n.lastRoutineAttempt.Format(time.RFC3339Nano))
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
		openProblems.wakeDelivered(w)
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
		return
	}
	var check func()
	check = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		waiting, err := codexWakeWaiting(ctx, thread)
		cancel()
		n.mu.Lock()
		defer n.mu.Unlock()
		if err == nil && waiting {
			openProblems.raise(n.worker, "wake_stuck", fmt.Sprintf("a wake has waited over %d minutes in Codex chat %s: the chat was stopped or is closed", n.config.StuckMinutes, thread))
			n.stuckTimer = time.AfterFunc(stuckAfter, check)
			return
		}
		if err == nil {
			openProblems.resolve(n.worker, "wake_stuck")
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
