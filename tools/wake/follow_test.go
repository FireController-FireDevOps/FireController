package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type fakeHostWake struct {
	reject bool
	calls  int
}

func (s *fakeHostWake) HostWakeHead(context.Context, string) (string, error) { return "head", nil }
func (s *fakeHostWake) StreamHostWake(context.Context, string, string, func(client.HostWakeAttentionPage) error) error {
	return nil
}
func (s *fakeHostWake) RevalidateHostWake(_ context.Context, host, worker string, generation, sequence int64) (client.HostWakeClaim, error) {
	s.calls++
	if s.reject {
		return client.HostWakeClaim{}, &client.Error{Code: "wake_claim_unavailable"}
	}
	if host != "local-host" || worker != "worker" || generation != 3 || sequence != 9 {
		return client.HostWakeClaim{}, errors.New("wrong revalidation tuple")
	}
	return client.HostWakeClaim{WorkerID: worker, Kind: "codex", Target: "thread", ClaimGeneration: generation}, nil
}
func TestJournalCoalescesAndCommitsBeforeQueue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	state, err := readState(path)
	if err != nil {
		t.Fatal(err)
	}
	claim := client.HostWakeClaim{WorkerID: "worker", Kind: "codex", Target: "thread", ClaimGeneration: 3}
	for _, seq := range []int64{6, 9, 7} {
		page := client.HostWakeAttentionPage{NextCursor: "next", Items: []client.HostWakeAttentionItem{{HostWakeClaim: claim, Sequence: seq}}}
		if err := acceptPage(path, &state, page); err != nil {
			t.Fatal(err)
		}
	}
	svc := &fakeHostWake{}
	calls := 0
	queue := func(_ context.Context, target string) error {
		calls++
		got, e := readState(path)
		if e != nil || target != "thread" || got.Cursor != "next" || len(got.Pending) != 0 {
			t.Fatalf("delivery before commit: %+v %v", got, e)
		}
		return errors.New("indeterminate local result")
	}
	if err = drain(t.Context(), svc, "local-host", path, &state, queue); err != nil {
		t.Fatal(err)
	}
	state, err = readState(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = drain(t.Context(), svc, "local-host", path, &state, queue); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || svc.calls != 1 {
		t.Fatalf("restarted delivery: %d/%d", calls, svc.calls)
	}
	if err = acceptPage(path, &state, client.HostWakeAttentionPage{NextCursor: "moved", Items: []client.HostWakeAttentionItem{{HostWakeClaim: claim, Sequence: 9}}}); err != nil {
		t.Fatal(err)
	}
	svc.reject = true
	if err = drain(t.Context(), svc, "local-host", path, &state, queue); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(state.Pending) != 0 {
		t.Fatal("revoked claim was delivered or persisted")
	}
}

type scriptedHostWake struct {
	fakeHostWake
	revalidate func() error
	stream     func(func(client.HostWakeAttentionPage) error) error
}

func (s *scriptedHostWake) RevalidateHostWake(ctx context.Context, host, worker string, generation, sequence int64) (client.HostWakeClaim, error) {
	if s.revalidate != nil {
		if err := s.revalidate(); err != nil {
			return client.HostWakeClaim{}, err
		}
	}
	return s.fakeHostWake.RevalidateHostWake(ctx, host, worker, generation, sequence)
}

func (s *scriptedHostWake) StreamHostWake(_ context.Context, _, _ string, receive func(client.HostWakeAttentionPage) error) error {
	return s.stream(receive)
}

func persistedTestWake(t *testing.T) (string, wakeState, client.HostWakeAttentionPage) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	state, err := readState(path)
	if err != nil {
		t.Fatal(err)
	}
	claim := client.HostWakeClaim{WorkerID: "worker", Kind: "codex", Target: "thread", ClaimGeneration: 3}
	page := client.HostWakeAttentionPage{NextCursor: "next", Items: []client.HostWakeAttentionItem{{HostWakeClaim: claim, Sequence: 9}}}
	if err := acceptPage(path, &state, page); err != nil {
		t.Fatal(err)
	}
	return path, state, page
}

func TestCanceledWakePreservedOnlyWhenEnqueueDidNotStart(t *testing.T) {
	for _, mode := range []string{"before consume", "proven not started", "ambiguous delivery"} {
		t.Run(mode, func(t *testing.T) {
			path, state, page := persistedTestWake(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			svc := &scriptedHostWake{revalidate: func() error {
				if mode == "before consume" {
					cancel()
				}
				return nil
			}}
			calls := 0
			queue := func(_ context.Context, _ string) error {
				calls++
				got, err := readState(path)
				if err != nil || len(got.Pending) != 0 {
					t.Fatalf("wake was not consumed before enqueue: %+v %v", got, err)
				}
				cancel()
				if mode == "proven not started" {
					return fmt.Errorf("%w: %w", errWakeQueueNotStarted, context.Canceled)
				}
				return context.Canceled // no proof whether the process queued a turn
			}
			err := drain(ctx, svc, "local-host", path, &state, queue)
			got, readErr := readState(path)
			if readErr != nil || got.Cursor != page.NextCursor {
				t.Fatal(got, readErr)
			}
			if mode == "ambiguous delivery" {
				if err != nil || calls != 1 || len(got.Pending) != 0 {
					t.Fatalf("uncertain wake replayable: %d %+v %v", calls, got, err)
				}
				return
			}
			if !errors.Is(err, context.Canceled) || got.Pending["worker"] != page.Items[0] || state.Pending["worker"] != page.Items[0] {
				t.Fatalf("unstarted wake not preserved: %+v %v", got, err)
			}
			if (mode == "before consume") != (calls == 0) {
				t.Fatalf("unexpected enqueue attempts: %d", calls)
			}
		})
	}
}

func TestFollowRetriesTransientPreStreamClaimAndCancelsBackoff(t *testing.T) {
	for _, cancelBeforeRetry := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelBeforeRetry), func(t *testing.T) {
			path, state, _ := persistedTestWake(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checks, deliveries, streams := 0, 0, 0
			svc := &scriptedHostWake{
				revalidate: func() error {
					checks++
					if checks == 1 {
						return &client.Error{Code: "service_unavailable", Status: 503}
					}
					return nil
				},
				stream: func(_ func(client.HostWakeAttentionPage) error) error {
					streams++
					cancel()
					return context.Canceled
				},
			}
			started, stopped := make(chan struct{}), make(chan struct{})
			tick := make(chan time.Time)
			defer close(tick) // Also release a broken wait when the test fails.
			timer := func() (<-chan time.Time, func()) {
				close(started)
				return tick, func() { close(stopped) }
			}
			done := make(chan error, 1)
			go func() {
				done <- followWithReconnectTimer(ctx, svc, "local-host", path, &state, func(context.Context, string) error {
					deliveries++
					return nil
				}, timer)
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("follow did not create an inert reconnect timer")
			}
			wantChecks, wantDeliveries := 2, 1
			if cancelBeforeRetry {
				cancel() // The mock timer cannot fire.
				wantChecks, wantDeliveries = 1, 0
			} else {
				select {
				case tick <- time.Now():
				case <-time.After(3 * time.Second):
					t.Fatal("follow did not wait for reconnect timer")
				}
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) || checks != wantChecks || deliveries != wantDeliveries || streams != wantDeliveries {
					t.Fatalf("checks=%d deliveries=%d streams=%d err=%v", checks, deliveries, streams, err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("follow did not stop while the reconnect timer was held")
			}
			select {
			case <-stopped:
			default:
				t.Fatal("reconnect timer not released")
			}
		})
	}
}

func TestFollowDistinguishesProtocolFailureFromTransientGatewayResponse(t *testing.T) {
	for _, status := range []int{200, 429, 502, 503, 504} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			path, state, _ := persistedTestWake(t)
			state.Pending = map[string]client.HostWakeAttentionItem{}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			failure := &client.Error{Code: "invalid_response", Status: status}
			streams := 0
			svc := &scriptedHostWake{
				stream: func(func(client.HostWakeAttentionPage) error) error {
					streams++
					if streams == 2 {
						cancel()
						return context.Canceled
					}
					return failure
				},
			}
			err := follow(ctx, svc, "local-host", path, &state, func(context.Context, string) error {
				t.Fatal("unexpected wake delivery")
				return nil
			})
			if status == 200 {
				if !errors.Is(err, failure) || streams != 1 {
					t.Fatalf("protocol failure not returned: streams=%d err=%v", streams, err)
				}
			} else if !errors.Is(err, context.Canceled) || streams != 2 {
				t.Fatalf("expected transient reconnect: streams=%d err=%v", streams, err)
			}
		})
	}
}

func TestFollowDoesNotReconnectTerminalDrainErrors(t *testing.T) {
	for _, stage := range []string{"pre-stream", "callback"} {
		t.Run(stage, func(t *testing.T) {
			path, state, page := persistedTestWake(t)
			if stage == "callback" {
				state.Pending = map[string]client.HostWakeAttentionItem{}
			}
			refused := &client.Error{Code: "forbidden", Status: 403}
			streams := 0
			svc := &scriptedHostWake{
				revalidate: func() error { return refused },
				stream: func(receive func(client.HostWakeAttentionPage) error) error {
					streams++
					return receive(page)
				},
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := follow(ctx, svc, "local-host", path, &state, func(context.Context, string) error {
				t.Fatal("terminal error reached enqueue")
				return nil
			})
			wantStreams := 0
			if stage == "callback" {
				wantStreams = 1
			}
			if !errors.Is(err, refused) || streams != wantStreams || len(state.Pending) != 1 {
				t.Fatalf("terminal claim not preserved: %+v streams=%d err=%v", state, streams, err)
			}
		})
	}
}

func TestFollowInvalidPersistedWakeStopsBeforeOpeningStream(t *testing.T) {
	path, state, page := persistedTestWake(t)
	item := page.Items[0]
	item.Sequence = item.ClaimGeneration
	state.Pending["worker"] = item
	svc := &scriptedHostWake{
		revalidate: func() error { t.Fatal("invalid persisted item reached claim read"); return nil },
		stream: func(func(client.HostWakeAttentionPage) error) error {
			t.Fatal("invalid persisted item opened stream")
			return nil
		},
	}
	err := follow(t.Context(), svc, "local-host", path, &state, func(context.Context, string) error {
		t.Fatal("invalid persisted item reached enqueue")
		return nil
	})
	if err == nil || err.Error() != "invalid persisted wake item" {
		t.Fatalf("invalid journal not reported: %v", err)
	}
}

func TestWakeStartFailureRestoresJournalAndClassifiesRetry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		retry bool
	}{
		{"process limit", syscall.EAGAIN, true},
		{"memory pressure", syscall.ENOMEM, true},
		{"missing program", exec.ErrNotFound, false},
		{"denied executable", syscall.EACCES, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, state, page := persistedTestWake(t)
			startErr := &os.PathError{Op: "fork/exec", Path: "synthetic-codex", Err: tc.cause}
			cmd := &exec.Cmd{} // Injection: simulate Start's Process field without launching a process.
			queue := func(context.Context, string) error {
				got, err := readState(path)
				if err != nil || len(got.Pending) != 0 {
					t.Fatalf("expected durable consumption before attempted enqueue: %+v %v", got, err)
				}
				return classifyWakeQueueStartFailure(cmd, startErr)
			}
			err := drain(t.Context(), &fakeHostWake{}, "local-host", path, &state, queue)
			var retry *retryableWakeFollowFailure
			if !errors.Is(err, errWakeQueueNotStarted) || !errors.Is(err, tc.cause) || errors.As(err, &retry) != tc.retry {
				t.Fatalf("wrong no-start or retry classification: %v", err)
			}
			got, err := readState(path)
			if err != nil || got.Cursor != page.NextCursor || got.Pending["worker"] != page.Items[0] || state.Pending["worker"] != page.Items[0] {
				t.Fatalf("proven no-start was lost: %+v %v", got, err)
			}
		})
	}
	if err := classifyWakeQueueStartFailure(&exec.Cmd{Process: &os.Process{Pid: 42}}, syscall.EAGAIN); errors.Is(err, errWakeQueueNotStarted) {
		t.Fatalf("existing process accepted as proof of no start: %v", err)
	}
}

type headRetryHostWake struct {
	fakeHostWake
	headFailure error
	headReads   int
	cursors     []string
	cancel      context.CancelFunc
}

func (s *headRetryHostWake) HostWakeHead(context.Context, string) (string, error) {
	s.headReads++
	if s.headReads == 1 {
		return "", s.headFailure
	}
	return "fresh", nil
}

func (s *headRetryHostWake) StreamHostWake(_ context.Context, _, cursor string, _ func(client.HostWakeAttentionPage) error) error {
	s.cursors = append(s.cursors, cursor)
	if len(s.cursors) == 1 {
		return &client.Error{Code: "wake_cursor_unavailable"}
	}
	s.cancel()
	return context.Canceled
}

func TestFollowRetriesTransientHeadAfterCursorResync(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unavailable", &client.Error{Status: 503}},
		{"timeout", context.DeadlineExceeded},
		{"forbidden", &client.Error{Status: 403, Code: "connection_failed"}},
		{"trust", errors.New("untrusted host response")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			path := filepath.Join(t.TempDir(), "state.json")
			state := wakeState{Cursor: "expired", Pending: map[string]client.HostWakeAttentionItem{}}
			svc := &headRetryHostWake{headFailure: tc.err, cancel: cancel}
			err := follow(ctx, svc, "local-host", path, &state, func(context.Context, string) error {
				t.Fatal("unexpected wake delivery")
				return nil
			})
			if tc.name == "unavailable" || tc.name == "timeout" {
				if !errors.Is(err, context.Canceled) || svc.headReads != 2 ||
					len(svc.cursors) != 2 || svc.cursors[0] != "expired" || svc.cursors[1] != "fresh" || state.Cursor != "fresh" {
					t.Fatalf("unexpected resync result: %v, heads=%d, streams=%v, cursor=%q", err, svc.headReads, svc.cursors, state.Cursor)
				}
			} else if !errors.Is(err, tc.err) || svc.headReads != 1 || len(svc.cursors) != 1 || state.Cursor != "" {
				t.Fatalf("terminal head error was not preserved: %v, heads=%d, streams=%v, cursor=%q", err, svc.headReads, svc.cursors, state.Cursor)
			}
		})
	}
}

type sameBindingCandidateFixture struct {
	fakeHostWake
	seen      []int64
	transient bool
}

func (s *sameBindingCandidateFixture) RevalidateHostWake(_ context.Context, host, worker string, generation, sequence int64) (client.HostWakeClaim, error) {
	s.seen = append(s.seen, sequence)
	if host != "local-host" || worker != "worker" || generation != 3 {
		return client.HostWakeClaim{}, errors.New("wrong retained binding")
	}
	if s.transient {
		return client.HostWakeClaim{}, &client.Error{Status: 503, Code: "provider_unavailable"}
	}
	if sequence == 9 {
		return client.HostWakeClaim{}, &client.Error{Status: 404, Code: "wake_claim_unavailable"}
	}
	if sequence != 7 {
		return client.HostWakeClaim{}, errors.New("unexpected retained candidate")
	}
	return client.HostWakeClaim{WorkerID: worker, Kind: "codex", Target: "thread", ClaimGeneration: generation}, nil
}

func TestJournalRevalidatesOlderSameBindingOnlyAfterDefinitiveRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	state, err := readState(path)
	if err != nil {
		t.Fatal(err)
	}
	claim := client.HostWakeClaim{WorkerID: "worker", Kind: "codex", Target: "thread", ClaimGeneration: 3}
	for _, seq := range []int64{7, 9, 7} {
		if err := acceptPage(path, &state, client.HostWakeAttentionPage{
			NextCursor: "retained", Items: []client.HostWakeAttentionItem{{HostWakeClaim: claim, Sequence: seq}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	serialized, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The previous reader pre-initialized Pending and required it to be
	// non-nil after unmarshaling. Omitting the field leaves that map intact.
	legacy := struct {
		Pending map[string]client.HostWakeAttentionItem `json:"pending"`
	}{Pending: map[string]client.HostWakeAttentionItem{}}
	if err := json.Unmarshal(serialized, &legacy); err != nil || legacy.Pending != nil {
		t.Fatalf("v2 journal must make the old reader reject it: %v", err)
	}

	state, err = readState(path)
	if err != nil || len(state.Alternatives["worker"]) != 1 {
		t.Fatalf("reopened journal: %+v, %v", state, err)
	}
	svc := &sameBindingCandidateFixture{transient: true}
	calls := 0
	queue := func(_ context.Context, target string) error {
		calls++
		got, err := readState(path)
		if err != nil || target != "thread" || got.Cursor != "retained" || len(got.Pending) != 0 || len(got.Alternatives) != 0 {
			t.Fatalf("queue preceded durable consumption: %+v, %v", got, err)
		}
		return errors.New("fixture enqueue outcome unknown")
	}
	var retry *retryableWakeFollowFailure
	if err := drain(t.Context(), svc, "local-host", path, &state, queue); !errors.As(err, &retry) || calls != 0 || len(svc.seen) != 1 || svc.seen[0] != 9 {
		t.Fatalf("transient refusal advanced candidates: %v %v", svc.seen, err)
	}
	svc.transient = false
	if err := drain(t.Context(), svc, "local-host", path, &state, queue); err != nil || calls != 1 || len(svc.seen) != 3 || svc.seen[1] != 9 || svc.seen[2] != 7 {
		t.Fatalf("definitive refusal did not reach older candidate: %v, %v", svc.seen, err)
	}
	state, err = readState(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := drain(t.Context(), svc, "local-host", path, &state, queue); err != nil || calls != 1 {
		t.Fatal("uncertain enqueue replayed", err)
	}
}

func TestUncertainConsumeRestoresPendingBeforeEnqueue(t *testing.T) {
	path, state, page := persistedTestWake(t)
	syncErr := errors.New("synthetic one-time journal sync failure")
	writes := 0
	write := func(path string, next wakeState) error {
		writes++
		if writes == 1 {
			return writeStateWithDirectory(path, next, func(string) (wakeJournalDirectory, error) {
				return wakeTestDirectory{sync: func() error {
					onDisk, err := readState(path)
					if err != nil || len(onDisk.Pending) != 0 {
						t.Fatalf("expected visible consumed journal after rename: %+v %v", onDisk, err)
					}
					return syncErr
				}}, nil
			})
		}
		return writeState(path, next)
	}
	queue := func(context.Context, string) error {
		t.Fatal("queue started without confirmed journal consumption")
		return nil
	}
	err := drainWithStateWriter(t.Context(), &scriptedHostWake{}, "local-host", path, &state, queue, write)
	got, readErr := readState(path)
	if !errors.Is(err, errWakeJournalCommitUncertain) || !errors.Is(err, syncErr) || writes != 2 ||
		readErr != nil || got.Cursor != page.NextCursor || got.Pending["worker"] != page.Items[0] ||
		state.Pending["worker"] != page.Items[0] {
		t.Fatalf("pending journal not restored after uncertain consume: writes=%d disk=%+v diskErr=%v drainErr=%v", writes, got, readErr, err)
	}
}
