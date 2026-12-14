package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/benhook1013/FireController/internal/client"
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
