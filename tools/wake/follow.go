package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type wakeService interface {
	HostWakeHead(context.Context, string) (string, error)
	StreamHostWake(context.Context, string, string, func(client.HostWakeAttentionPage) error) error
	RevalidateHostWake(context.Context, string, string, int64, int64) (client.HostWakeClaim, error)
}

// The service supplies metadata only. The process can never enqueue worker,
// provider, job or inbox text: this local prompt is fixed in the binary.
const wakePrompt = "[FireController wake] Check your bound worker's inbox and assigned jobs."

var errManagedCodexSocketAbsent = errors.New("verified Codex daemon socket is temporarily absent")

var errWakeQueueNotStarted = errors.New("Codex wake enqueue did not start")

const (
	wakeQueueTimeout   = 10 * time.Second
	wakeResumeTimeout  = 4 * time.Second
	wakeResumeAttempts = 2
)

func codexQueueWake(ctx context.Context, target string) error {
	return enqueueThenResumeWake(ctx, target, codexControlSocket(), enqueueCodexWake, loadCodexThread)
}

func enqueueThenResumeWake(
	ctx context.Context, target, socket string,
	enqueue func(context.Context, string) error,
	resume func(context.Context, string, string) (bool, error),
) error {
	queueCtx, cancel := context.WithTimeout(ctx, wakeQueueTimeout)
	err := enqueue(queueCtx, target)
	cancel()
	if err != nil {
		return err
	}
	if socket == "" {
		return nil
	}

	// The queue already accepted this wake. Resume is a separate bounded
	// operation on the same chat and never restores or re-enqueues the wake.
	for attempt := 0; attempt < wakeResumeAttempts; attempt++ {
		if err = ctx.Err(); err != nil {
			break
		}
		resumeCtx, cancel := context.WithTimeout(ctx, wakeResumeTimeout)
		var loaded bool
		loaded, err = resume(resumeCtx, socket, target)
		cancel()
		if err == nil {
			return nil
		}
		if loaded || !temporaryWakeResumeFailure(err) {
			break // A confirmed resume or permanent local error needs no second resume.
		}
	}
	return fmt.Errorf("wake queued; the existing Codex chat could not be resumed: %w", err)
}

func temporaryWakeResumeFailure(err error) bool {
	return errors.Is(err, errManagedCodexSocketAbsent) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ETIMEDOUT) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func enqueueCodexWake(ctx context.Context, target string) error {
	cmd := exec.CommandContext(ctx, "codex", "queue", "--thread", target, "--message", wakePrompt)
	if err := cmd.Start(); err != nil {
		return classifyWakeQueueStartFailure(cmd, err)
	}
	// A started process may have enqueued before exiting. A Wait failure
	// must never carry the no-start proof.
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("the authorized Codex chat could not take its wake: %w", err)
	}
	return nil
}

// Only call this for the result of Start, before Wait or resume. A fresh
// command with no Process after a failed Start never ran the queue command.
func classifyWakeQueueStartFailure(cmd *exec.Cmd, startErr error) error {
	if cmd.Process == nil {
		return fmt.Errorf("%w: %w", errWakeQueueNotStarted, startErr)
	}
	return fmt.Errorf("the authorized Codex chat could not take its wake: %w", startErr)
}

func temporaryWakeQueueStartFailure(err error) bool {
	// Only retry typed scheduling, memory, or descriptor pressure and
	// cancellation of this attempt. Missing binaries, denied execution, and
	// other configuration errors leave the restored journal for an operator.
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENOMEM) ||
		errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE)
}

func validTarget(target string) bool {
	if target == "" || len(target) > 200 || strings.HasPrefix(target, "-") {
		return false
	}
	for _, r := range target {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-:", r)) {
			return false
		}
	}
	return true
}

func sameWakeBinding(a, b client.HostWakeAttentionItem) bool {
	return a.HostWakeClaim == b.HostWakeClaim
}

func acceptPage(path string, state *wakeState, page client.HostWakeAttentionPage) error {
	next := wakeState{Cursor: page.NextCursor, Pending: maps.Clone(state.Pending), Alternatives: maps.Clone(state.Alternatives)}
	if next.Alternatives == nil {
		next.Alternatives = make(map[string][]client.HostWakeAttentionItem)
	}
	for _, item := range page.Items {
		worker := item.WorkerID
		old, exists := next.Pending[worker]
		if !exists || item.Sequence > old.Sequence && !sameWakeBinding(old, item) {
			next.Pending[worker] = item
			delete(next.Alternatives, worker)
			continue
		}
		if !sameWakeBinding(old, item) || old.Sequence == item.Sequence {
			continue
		}
		if item.Sequence > old.Sequence {
			next.Pending[worker], item = item, old
		}
		older := next.Alternatives[worker]
		if !slices.ContainsFunc(older, func(v client.HostWakeAttentionItem) bool { return v.Sequence == item.Sequence }) {
			older = append(slices.Clone(older), item)
			slices.SortFunc(older, func(a, b client.HostWakeAttentionItem) int {
				switch {
				case a.Sequence > b.Sequence:
					return -1
				case a.Sequence < b.Sequence:
					return 1
				default:
					return 0
				}
			})
			next.Alternatives[worker] = older
		}
	}
	if !validWakeCandidates(next) {
		return errors.New("local wake journal limit or candidate binding invalid")
	}
	if err := writeState(path, next); err != nil {
		return err
	}
	*state = next
	return nil
}

type retryableWakeFollowFailure struct{ cause error }

func (e *retryableWakeFollowFailure) Error() string { return e.cause.Error() }
func (e *retryableWakeFollowFailure) Unwrap() error { return e.cause }

func classifyWakeFollowRead(err error) error {
	var failure *client.Error
	if errors.As(err, &failure) {
		switch failure.Status {
		case 401, 403, 404:
			return err
		case 429, 502, 503, 504:
			return &retryableWakeFollowFailure{err}
		}
		if failure.Code == "connection_failed" || failure.Code == "deadline_exceeded" {
			return &retryableWakeFollowFailure{err}
		}
	} else if errors.Is(err, context.DeadlineExceeded) {
		return &retryableWakeFollowFailure{err}
	}
	return err
}

// Retry only the exact durable write for work known not to have started.
// Keep this synchronous even during shutdown: neither reconnect nor a new
// enqueue can proceed while rollback durability is unresolved.
func restoreUnstartedWake(path string, prior wakeState, write func(string, wakeState) error) error {
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 50 * time.Millisecond)
		}
		if err = write(path, prior); err == nil {
			return nil
		}
	}
	return fmt.Errorf("restore pending wake journal before confirmed enqueue: %w", err)
}

func drain(ctx context.Context, fc wakeService, host, path string, state *wakeState, queue func(context.Context, string) error) error {
	return drainWithStateWriter(ctx, fc, host, path, state, queue, writeState)
}

func drainWithStateWriter(ctx context.Context, fc wakeService, host, path string, state *wakeState, queue func(context.Context, string) error, write func(string, wakeState) error) error {
	// Preserve consumption, enqueue and any synchronous restoration as one
	// activity relative to the helper's in-place replacement.
	if err := activity.Lock(ctx); err != nil {
		return err
	}
	defer activity.Unlock()
	for worker := range state.Pending {
		for {
			item, pending := state.Pending[worker]
			if !pending {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if item.WorkerID != worker || !validTarget(item.Target) || item.ClaimGeneration < 1 || item.Sequence <= item.ClaimGeneration {
				return errors.New("invalid persisted wake item")
			}
			check, cancel := context.WithTimeout(ctx, 10*time.Second)
			current, err := fc.RevalidateHostWake(check, host, worker, item.ClaimGeneration, item.Sequence)
			cancel()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if err != nil {
				var failure *client.Error
				if !errors.As(err, &failure) || failure.Code != "wake_claim_unavailable" {
					return classifyWakeFollowRead(err)
				}
			}
			if err == nil && (current.WorkerID != worker || current.ClaimGeneration != item.ClaimGeneration || current.Kind != "codex" || current.Target != item.Target || !validTarget(current.Target)) {
				return errors.New("host response does not match the exact claim")
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			prior := *state
			next := wakeState{Cursor: state.Cursor, Pending: maps.Clone(state.Pending), Alternatives: maps.Clone(state.Alternatives)}
			older := next.Alternatives[worker]
			delete(next.Pending, worker)
			delete(next.Alternatives, worker)
			if err != nil && len(older) != 0 {
				next.Pending[worker] = older[0]
				if len(older) > 1 {
					next.Alternatives[worker] = older[1:]
				}
			}
			// The Codex queue does not expose an idempotency receipt. Persist
			// consumption before enqueue to avoid duplicate turns after a crash
			// at the queue boundary. The original inbox/job is never acknowledged.
			if errState := write(path, next); errState != nil {
				if errors.Is(errState, errWakeJournalCommitUncertain) {
					// The rename may be visible, but queue has not been called.
					// Restore the original pending work before releasing the lock.
					if restoreErr := restoreUnstartedWake(path, prior, write); restoreErr != nil {
						return errors.Join(errState, restoreErr)
					}
				}
				return errState
			}
			*state = next
			if err != nil {
				continue
			}
			if notStarted := ctx.Err(); notStarted != nil {
				err = fmt.Errorf("%w: %w", errWakeQueueNotStarted, notStarted)
			} else {
				err = queue(ctx, current.Target)
			}
			if errors.Is(err, errWakeQueueNotStarted) {
				// Persist even after cancellation: this is the original item and
				// cursor, not a retry of an unknown delivery.
				if restoreErr := restoreUnstartedWake(path, prior, write); restoreErr != nil {
					return restoreErr // Hard stop: do not reconnect with an unresolved journal.
				}
				*state = prior
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				if temporaryWakeQueueStartFailure(err) {
					return &retryableWakeFollowFailure{err}
				}
				return err
			}
			if err != nil {
				log.Printf("Codex wake delivery: %v", err)
			}
			break
		}
	}
	return nil
}

type wakeReconnectTimer func() (<-chan time.Time, func())

func newWakeReconnectTimer() (<-chan time.Time, func()) {
	timer := time.NewTimer(time.Second)
	return timer.C, func() { timer.Stop() }
}

func pauseWakeReconnect(ctx context.Context, newTimer wakeReconnectTimer) error {
	ready, stop := newTimer()
	defer stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ready:
		return nil
	}
}

func follow(ctx context.Context, fc wakeService, host, path string, state *wakeState, queue func(context.Context, string) error) error {
	return followWithReconnectTimer(ctx, fc, host, path, state, queue, newWakeReconnectTimer)
}

func followWithReconnectTimer(ctx context.Context, fc wakeService, host, path string, state *wakeState, queue func(context.Context, string) error, newTimer wakeReconnectTimer) error {
	return followWithConnection(ctx, fc, host, path, state, queue, newTimer, nil)
}

type observedWakeService interface {
	StreamHostWakeObserved(context.Context, string, string, func(client.HostWakeAttentionPage) error, func()) error
}

func followWithConnection(ctx context.Context, fc wakeService, host, path string, state *wakeState, queue func(context.Context, string) error, newTimer wakeReconnectTimer, connection *wakeConnection) error {
	defer connection.disconnected(false)
	for ctx.Err() == nil {
		if state.Cursor == "" {
			read, cancel := context.WithTimeout(ctx, 10*time.Second)
			cursor, err := fc.HostWakeHead(read, host)
			cancel()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if err != nil {
				connection.disconnected(false)
				var retry *retryableWakeFollowFailure
				if !errors.As(classifyWakeFollowRead(err), &retry) {
					return err
				}
				if err := pauseWakeReconnect(ctx, newTimer); err != nil {
					return err
				}
				continue
			}
			if err = acceptPage(path, state, client.HostWakeAttentionPage{NextCursor: cursor}); err != nil {
				return err
			}
		}
		if err := drain(ctx, fc, host, path, state, queue); err != nil {
			connection.disconnected(false)
			var retry *retryableWakeFollowFailure
			if !errors.As(err, &retry) {
				return err
			}
			if err := pauseWakeReconnect(ctx, newTimer); err != nil {
				return err
			}
			continue
		}
		var callbackErr error
		streamCtx, stopStream := context.WithCancel(ctx)
		deliver := func(page client.HostWakeAttentionPage) error {
			// Bound the replay batch even when pages for one binding retain
			// multiple fallback candidates. Drain only the durable batch;
			// do not advance past this page until that drain succeeds.
			count := len(state.Pending)
			for _, older := range state.Alternatives {
				count += len(older)
			}
			if count > 0 && count+len(page.Items) > maxPending {
				if callbackErr = drain(ctx, fc, host, path, state, queue); callbackErr != nil {
					return callbackErr
				}
			}
			if callbackErr = acceptPage(path, state, page); callbackErr != nil {
				return callbackErr
			}
			if page.HasMore {
				return nil
			} // coalesce within the bounded replay batch
			callbackErr = drain(ctx, fc, host, path, state, queue)
			return callbackErr
		}
		var err error
		observed := false
		if watcher, ok := fc.(observedWakeService); ok && connection != nil {
			err = watcher.StreamHostWakeObserved(streamCtx, host, state.Cursor, deliver, func() {
				observed = true
				connection.observe(streamCtx, time.Now())
			})
		} else {
			err = fc.StreamHostWake(streamCtx, host, state.Cursor, deliver)
		}
		stopStream()
		// The client returns its own stream deadline as ctx.Err(). A
		// typed deadline_exceeded describes an HTTP refusal or service
		// failure, not a planned rotation of an authenticated stream.
		var rotation *client.Error
		normalRotation := observed && callbackErr == nil && ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.As(err, &rotation) && rotation.Code == "host_wake_stream_budget_spent")
		connection.disconnected(normalRotation)
		if callbackErr != nil {
			var retry *retryableWakeFollowFailure
			if !errors.As(callbackErr, &retry) {
				return callbackErr
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var failure *client.Error
		if errors.As(err, &failure) {
			if failure.Status == 401 || failure.Status == 403 || failure.Status == 404 {
				return err
			}
			if failure.Code == "invalid_response" {
				switch failure.Status {
				case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable,
					http.StatusGatewayTimeout:
					// An intermediary may send a transient response without an error envelope.
				default:
					return err
				}
			}
			if failure.Code == "wake_cursor_unavailable" || failure.Code == "resync_required" {
				if err = acceptPage(path, state, client.HostWakeAttentionPage{}); err != nil {
					return err
				}
				continue
			}
		}
		if err := pauseWakeReconnect(ctx, newTimer); err != nil {
			return err
		}
	}
	return ctx.Err()
}
