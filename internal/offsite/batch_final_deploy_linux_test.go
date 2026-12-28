package offsite

import (
	"context"
	"os"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestBatchLateDeployAfterLastDestinationSettlement(t *testing.T) {
	for _, tc := range []struct {
		name         string
		unchanged    bool
		failureIndex int
		cause        error
		wantCode     string
	}{
		{"complete", false, -1, backupphase.ErrCancelledByDeploy, ""},
		{"unchanged", true, -1, backupphase.ErrCancelledByDeploy, ""},
		{"earlier independent failure", false, 0, backupphase.ErrCancelledByDeploy, "offsite_batch_failed"},
		{"last independent failure", false, 2, backupphase.ErrCancelledByDeploy, "offsite_batch_failed"},
		{"ordinary caller cancellation", false, -1, context.Canceled, "offsite_cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, b, configs, providers := batchFixture(t)
			b.PhaseLease = batchTestLeasePath(t)
			if err := os.WriteFile(b.PhaseLease, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := pushBatch(t.Context(), b, configs, providers); err != nil {
				t.Fatal(err)
			}
			id := state(t, configs[0]).LastSuccess.ID
			if !tc.unchanged {
				id = f.bundle(t).ID
			}
			marker := canonicalBatchWorkspaceOwner(b, configs)
			if err := rememberInterruption(marker); err != nil {
				t.Fatal(err)
			}
			if stopped, err := interruptedBatch(marker); err != nil || stopped.IsZero() {
				t.Fatal("fixture did not retain interruption", stopped, err)
			}
			if tc.failureIndex >= 0 {
				providers[tc.failureIndex].(*memoryTransport).corruptDownload = true
			}
			got, err := cancelBatchAtPhase(t, b, configs, providers, "Offsite batch phase outcome", len(configs)-1, tc.cause)
			if tc.wantCode != "" {
				wantCode(t, err, tc.wantCode)
			} else if err != nil {
				t.Fatal(err)
			}
			if got.State == backupphase.CancelledByDeploy || len(got.Destinations) != len(configs) {
				t.Fatalf("settled destinations misreported: %+v, %v", got, err)
			}
			for i, c := range configs {
				saved := state(t, c)
				item := got.Destinations[i]
				if item.Index != i || saved.LastAttempt == nil {
					t.Fatal("missing settled result", item, saved)
				}
				if i == tc.failureIndex {
					if item.Reason == "" || saved.LastAttempt.State != "failed" || item.Reason != saved.LastAttempt.Reason {
						t.Fatal("independent error lost", item, saved)
					}
				} else {
					want := "complete"
					if tc.unchanged {
						want = "unchanged"
					}
					if item.Reason != "" || item.Result.State != want || saved.LastAttempt.State != want || saved.LastSuccess == nil || saved.LastSuccess.ID != id {
						t.Fatal("verified success lost", item, saved)
					}
				}
			}
			if stopped, err := interruptedBatch(marker); err != nil || !stopped.IsZero() {
				t.Fatal("all terminal ledgers did not clear interruption", stopped, err)
			}
		})
	}
}
