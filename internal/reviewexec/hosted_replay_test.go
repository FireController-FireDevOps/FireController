package reviewexec

import (
	"context"
	"database/sql"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestHostedReplayOnlyReadsCreditForPossibleRecovery(t *testing.T) {
	f, _, target, run, prior := postedHostedFixture(t)
	if n, held := reconciliationObserve(t, f, target, prior, 100); n != 1 || held {
		t.Fatal(n, held)
	}
	// Make any credit lookup fail so this check does not depend on machine speed.
	admissionSQL(t, f, "ALTER TABLE review_round_external_members RENAME TO unavailable_credits")
	noAttempt, noBase := run, run
	noAttempt.NativeAttemptID, noBase.ReviewedBaseSHA = "", ""
	for _, replay := range []reviewprovider.ExternalHostedRun{noAttempt, noBase} {
		if n, held := reconciliationObserve(t, f, target, replay, 100); n != 0 || held {
			t.Fatal("ordinary replay changed the archive", n, held)
		}
	}
	err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, _, _, err := f.e.externalHostedInputs(ctx, tx, target, []reviewprovider.ExternalHostedRun{run}, 100)
		return err
	})
	if err == nil {
		t.Fatal("recovery proceeded without checking existing credit")
	}
}
