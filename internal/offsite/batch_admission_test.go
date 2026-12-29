package offsite

import (
	"context"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestBatchAdmissionKeepsFirstCancellationCause(t *testing.T) {
	_, _, configs, tr := batchFixture(t)
	shared := &batchPreparation{}
	for _, deployFirst := range []bool{true, false} {
		ctx, cancel := context.WithCancelCause(t.Context())
		if deployFirst {
			cancel(backupphase.ErrCancelledByDeploy)
		}
		// Call the transfer directly with an already spent budget to
		// expire admission deterministically, before saving any attempt.
		c := configs[0]
		c.Timeout = "0s"
		_, err := pushPrepared(ctx, c, tr[0], shared)
		cancel(backupphase.ErrCancelledByDeploy)
		wantCode(t, err, "offsite_cancelled")
		if shared.settled || shared.deployStop != deployFirst {
			t.Fatalf("deploy first %v: settled %v, stopped by deploy %v", deployFirst, shared.settled, shared.deployStop)
		}
	}
}
