package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type temporaryRetirementFixture struct {
	candidate client.TemporaryWorkerCandidate
	retired   []client.TemporaryWorkerCandidate
}

func (f *temporaryRetirementFixture) TemporaryWorkerCandidates(context.Context, string, string) (client.Page[client.TemporaryWorkerCandidate], error) {
	return client.Page[client.TemporaryWorkerCandidate]{Items: []client.TemporaryWorkerCandidate{f.candidate}}, nil
}

func (f *temporaryRetirementFixture) RetireIdleWorkerOnHost(_ context.Context, key string, candidate client.TemporaryWorkerCandidate) (bool, error) {
	if key == "" {
		return false, context.Canceled
	}
	f.retired = append(f.retired, candidate)
	return true, nil
}

func TestAutomaticRetirementRequiresIdleCodexTurn(t *testing.T) {
	for _, test := range []struct {
		status string
		idle   bool
	}{{"inProgress", false}, {"unknown", false}, {"", false}, {"unavailable", false}, {"completed", true}, {"interrupted", true}, {"failed", true}} {
		t.Run(test.status, func(t *testing.T) {
			const thread = "01a0b000-1000-7000-8000-000000000123"
			socket := filepath.Join(t.TempDir(), "missing.sock")
			if test.status != "unavailable" {
				socket, _ = fakeAppServer(t, thread, test.status)
			}
			f := temporaryRetirementFixture{candidate: client.TemporaryWorkerCandidate{WorkerID: "worker_fixture", TemporaryWorkerClaim: client.TemporaryWorkerClaim{Host: "desk", Target: thread, Generation: 5}}}
			if err := checkTemporaryWorkerChats(t.Context(), &f, "desk", func(ctx context.Context, target string) bool {
				return observeCodexChatIdle(ctx, socket, target)
			}); err != nil {
				t.Fatal(err)
			}
			if test.idle && (len(f.retired) != 1 || f.retired[0] != f.candidate) || !test.idle && len(f.retired) != 0 {
				t.Fatalf("status %q: requested %v", test.status, f.retired)
			}
		})
	}
}
