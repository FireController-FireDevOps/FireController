package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestHostWakeLedgerRestoresFailedTurnJobsWithoutDisplacingNewerWork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursor.json")
	ledger, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	job := client.HostWakeAttentionItem{WorkerID: "one", Kind: "codex", Target: "chat-one", ClaimGeneration: 1, Sequence: 2, EventType: "job.ready", JobID: "job-one"}
	accept := func(cursor string) hostWakeWork {
		t.Helper()
		delta, err := ledger.accept(cursor, []client.HostWakeAttentionItem{job}, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		return delta["one"]
	}
	sent := accept("c2")
	if err := ledger.acknowledge(sent.Claim, sent.batch()); err != nil {
		t.Fatal(err)
	}
	job.JobID, job.Sequence = "job-two", 3
	accept("c3")
	if err := ledger.retryJobs(sent.Claim, sent.batch()); err != nil {
		t.Fatal(err)
	}
	ledger, err = openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	state := ledger.snapshot()
	if jobs := state.Claims["one"].Jobs; state.Cursor != "c3" || jobs["job-one"] != 2 || jobs["job-two"] != 3 {
		t.Fatalf("job lost after restart: %+v", state)
	}
	job.ClaimGeneration, job.Sequence = 2, 4
	accept("c4")
	if err := ledger.retryJobs(sent.Claim, sent.batch()); err != nil {
		t.Fatal(err)
	}
	if work := ledger.snapshot().Claims["one"]; work.Claim.ClaimGeneration != 2 || len(work.Jobs) != 1 || work.Jobs["job-two"] != 4 {
		t.Fatalf("old turn overwrote a new claim: %+v", work)
	}
}

func TestHostWakeLedgerKeepsOnlyUnacknowledgedClaimsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursor.json")
	stored := openCursorStore(path)
	stored.set("host", "c1") // migrate scalar checkpoint
	ledger, err := openHostWakeLedger(stored, "host")
	if err != nil {
		t.Fatal(err)
	}
	if ledger.snapshot().Cursor != "c1" {
		t.Fatal("legacy cursor lost")
	}
	job := client.HostWakeAttentionItem{WorkerID: "one", Kind: "codex", Target: "chat-one", ClaimGeneration: 1, Sequence: 2, EventType: "job.ready", JobID: "job-one"}
	message := client.HostWakeAttentionItem{WorkerID: "two", Kind: "codex", Target: "chat-two", ClaimGeneration: 1, Sequence: 3, EventType: "message.sent"}
	delta, err := ledger.accept("c3", []client.HostWakeAttentionItem{job, message}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	burst := delta["one"]
	job.Sequence = 4
	if _, err := ledger.accept("c4", []client.HostWakeAttentionItem{job}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := ledger.acknowledge(burst.Claim, burst.batch()); err != nil {
		t.Fatal(err)
	}
	resumed, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	state := resumed.snapshot()
	if state.Cursor != "c4" || state.Claims["two"].Messages != 1 || state.Claims["one"].Jobs["job-one"] != 4 {
		t.Fatalf("checkpoint lost a newer event or a busy sibling: %+v", state)
	}
	if err := resumed.acknowledge(state.Claims["one"].Claim, state.Claims["one"].batch()); err != nil {
		t.Fatal(err)
	}
	again, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	if state := again.snapshot(); state.Cursor != "c4" || len(state.Claims) != 1 || state.Claims["two"].Messages != 1 {
		t.Fatalf("handled job replayed: %+v", state)
	}
}

func TestHostWakeLedgerFailedPageWriteDoesNotAdvance(t *testing.T) {
	// A state path whose parent is a file makes persistence fail without
	// altering either its saved cursor or the in-memory publication.
	path := filepath.Join(t.TempDir(), "state")
	good := openCursorStore(path)
	if err := good.replace("host", "prior"); err != nil {
		t.Fatal(err)
	}
	ledger, err := openHostWakeLedger(good, "host")
	if err != nil {
		t.Fatal(err)
	}
	good.path = filepath.Join(path, "not-a-directory")
	item := client.HostWakeAttentionItem{WorkerID: "one", Kind: "codex", Target: "chat-one", ClaimGeneration: 1, Sequence: 1, EventType: "message.sent"}
	if _, err := ledger.accept("new", []client.HostWakeAttentionItem{item}, nil, ""); err == nil {
		t.Fatal("expected persistence failure")
	}
	if state := ledger.snapshot(); state.Cursor != "prior" || len(state.Claims) != 0 {
		t.Fatalf("partial commit: %+v", state)
	}
	if got := openCursorStore(path).get("host"); got != "prior" {
		t.Fatalf("reopened unexpected cursor %s", got)
	}
}

func TestHostWakeBatchSeparatesReadyStaleAndUncertainFromMessage(t *testing.T) {
	n := &notifier{hostReady: func(_ context.Context, ids []string) (bool, error) {
		switch ids[0] {
		case "ready":
			return true, nil
		case "stale":
			return false, nil
		default:
			return false, errors.New("not available")
		}
	}}
	handled, held := n.recheckHostBatch(t.Context(), wakeBatch{messages: 1, jobs: 3, hostSequence: 5, hostJobs: map[string]int64{"ready": 3, "stale": 4, "uncertain": 5}})
	if handled.messages != 1 || handled.jobs != 1 || len(handled.hostJobs) != 2 || handled.hostJobs["ready"] != 3 || handled.hostJobs["stale"] != 4 ||
		held.messages != 0 || held.jobs != 1 || len(held.hostJobs) != 1 || held.hostJobs["uncertain"] != 5 {
		t.Fatalf("message should proceed, only uncertain hint retained: handled %+v, held %+v", handled, held)
	}
}

func TestHostWakeBusyRecipientRetainsOnlyItsOwnPendingDelivery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursor.json")
	ledger, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	first := client.HostWakeAttentionItem{WorkerID: "busy", Kind: "codex", Target: "chat-busy", ClaimGeneration: 1, Sequence: 2, EventType: "message.sent"}
	next := client.HostWakeAttentionItem{WorkerID: "free", Kind: "codex", Target: "chat-free", ClaimGeneration: 1, Sequence: 3, EventType: "message.sent"}
	dispatch := func(work hostWakeWork, sendError error) bool {
		n := newNotifier(&Config{}, &Worker{Name: work.Claim.WorkerID}, nil)
		n.hostLookup = func(context.Context) (client.WakeLocation, error) {
			return client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: "codex", Target: work.Claim.Target}}, nil
		}
		n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) { return client.WakeInboxDigest{Pending: 1}, nil }
		n.hostDone = func(b wakeBatch) {
			if err := ledger.acknowledge(work.Claim, b); err != nil {
				t.Fatal(err)
			}
		}
		n.send = func(context.Context, *Config, client.WakeLocation, string) error { return sendError }
		n.observe(work.batch())
		n.fire(t.Context())
		return n.outstanding()
	}
	delta, err := ledger.accept("c2", []client.HostWakeAttentionItem{first}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !dispatch(delta["busy"], errBusy) {
		t.Fatal("busy delivery was consumed")
	}
	delta, err = ledger.accept("c3", []client.HostWakeAttentionItem{next}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if dispatch(delta["free"], nil) {
		t.Fatal("successful delivery remained pending")
	}
	restored, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	state := restored.snapshot()
	if state.Cursor != "c3" || len(state.Claims) != 1 || state.Claims["busy"].Messages != 1 {
		t.Fatalf("restart replay scope: %+v", state)
	}
}

// Work that arrives while an earlier wake for the same worker is still
// unacknowledged must name its claim, or the follower cannot signal it.
func TestHostWakeLedgerDeltaNamesTheClaimBehindPendingWork(t *testing.T) {
	ledger, err := openHostWakeLedger(openCursorStore(filepath.Join(t.TempDir(), "cursor.json")), "host")
	if err != nil {
		t.Fatal(err)
	}
	item := client.HostWakeAttentionItem{WorkerID: "one", Kind: "codex", Target: "chat-one", ClaimGeneration: 1, Sequence: 2, EventType: "message.sent"}
	first, err := ledger.accept("c2", []client.HostWakeAttentionItem{item}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	item.Sequence = 3
	second, err := ledger.accept("c3", []client.HostWakeAttentionItem{item}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := second["one"]; got.Claim != first["one"].Claim || got.Messages != 1 || got.Sequence != 3 {
		t.Fatalf("event behind pending work cannot be signaled: %+v", got)
	}
}

func TestHostLedgerRetryAfterNewerClaimDrained(t *testing.T) {
	l, err := openHostWakeLedger(openCursorStore(filepath.Join(t.TempDir(), "state")), "host")
	if err != nil {
		t.Fatal(err)
	}
	var first hostWakeWork
	for i := int64(1); i <= 2; i++ {
		e := client.HostWakeAttentionItem{WorkerID: "one", Kind: "codex", Target: "chat", ClaimGeneration: i, Sequence: i, EventType: "job.ready", JobID: "a"}
		d, err := l.accept("cursor", []client.HostWakeAttentionItem{e}, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		w := d["one"]
		if i == 1 {
			first = w
		}
		if err := l.acknowledge(w.Claim, w.batch()); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.retryJobs(first.Claim, first.batch()); err != nil || len(l.snapshot().Claims) != 0 {
		t.Fatal("superseded claim restored", err)
	}
}
func TestHostMessageAckRetryAndHeldJobSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	store := openCursorStore(path)
	l, err := openHostWakeLedger(store, "host")
	if err != nil {
		t.Fatal(err)
	}
	add := func(seq int64, job string) hostWakeWork {
		e := client.HostWakeAttentionItem{WorkerID: "one", Kind: "codex", Target: "chat", ClaimGeneration: 1, Sequence: seq, EventType: "message.sent"}
		if job != "" {
			e.EventType = "job.ready"
			e.JobID = job
		}
		d, err := l.accept("cursor", []client.HostWakeAttentionItem{e}, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		return d["one"]
	}
	a := add(1, "")
	add(2, "")
	store.loadErr = errors.New("write failure")
	if err := l.acknowledge(a.Claim, a.batch()); err == nil {
		t.Fatal("write succeeded")
	}
	store.loadErr = nil
	if err := l.acknowledge(a.Claim, a.batch()); err != nil {
		t.Fatal(err)
	}
	w := add(3, "held")
	n := &notifier{hostReady: func(context.Context, []string) (bool, error) { return false, errors.New("offline") }}
	ready, held := n.recheckHostBatch(t.Context(), w.batch())
	if !ready.empty() || held.jobs != 1 {
		t.Fatal(ready, held)
	}
	if err := l.acknowledge(w.Claim, ready); err != nil {
		t.Fatal(err)
	}
	reopened, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.snapshot().Claims["one"]; got.Messages != 1 || got.Jobs["held"] != 3 {
		t.Fatal(got)
	}
}

func TestLedgerHoldsUnkeyedReadyEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	l, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.accept("prior", nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = l.accept("later", []client.HostWakeAttentionItem{{Sequence: 1, WorkerID: "worker", EventType: "job.ready"}}, nil, ""); err == nil {
		t.Fatal("accepted missing job ID")
	}
	reopened, err := openHostWakeLedger(openCursorStore(path), "host")
	if err != nil || reopened.snapshot().Cursor != "prior" {
		t.Fatalf("checkpoint advanced: %v", err)
	}
}
